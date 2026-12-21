package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
)

// diskFullReason is the recovery phase for a turn whose process died for
// lack of space: the card names the cause and the room left, and a Resume is
// refused while the volume is still too full (see DiskFullRefusalError).
const diskFullReason = "disk_full"

// DiskFullEvidence reads a disk-full death out of the process failure's own
// text: the sanitized error event and stderr tail of a failed exit. Go
// writes "no space left on device" (syscall.ENOSPC's own text), and shell
// tools echo the same sentence from launch scripts, so one matcher covers
// both; "ENOSPC" is the errno name the supervisor and the C libraries spell
// it with. A turn summary or result text never counts: an agent that merely
// talked about a full disk did not die of one. It is exported so the
// supervisor's start-failure classification reuses the same detector instead
// of copying it.
func DiskFullEvidence(texts ...string) bool {
	for _, text := range texts {
		if text == "" {
			continue
		}
		if strings.Contains(strings.ToLower(text), "no space left on device") {
			return true
		}
		if containsWord(text, "ENOSPC") {
			return true
		}
	}
	return false
}

// containsWord reports whether a token appears whole in the text, not as the
// tail of a longer word: a path or an identifier that merely ends in ENOSPC
// is not the errno.
func containsWord(text, word string) bool {
	for at := 0; at+len(word) <= len(text); at++ {
		if !strings.EqualFold(text[at:at+len(word)], word) {
			continue
		}
		before := byte(' ')
		if at > 0 {
			before = text[at-1]
		}
		after := byte(' ')
		if at+len(word) < len(text) {
			after = text[at+len(word)]
		}
		if !isWordByte(before) && !isWordByte(after) {
			return true
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// diskFullExit says whether the turn's process exit carried the disk-full
// mark the classification wrote (see RecordProcessInfo).
func (tx *Tx) diskFullExit(turnID string) (bool, error) {
	var flag sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT json_extract(payload_json,'$.disk_full') FROM event
		WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, turnID).Scan(&flag)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return flag.String == "1", nil
}

// diskUsage reads the free space of the volume holding the store's data,
// through the injectable source a test swaps. An unreadable volume is the
// caller's cue to allow the decision rather than block on a failed reading.
func (s *Store) diskUsage() (freespace.Usage, error) {
	root := dataRootForDB(s.dbPath)
	if s.diskVolume != nil {
		return s.diskVolume(root)
	}
	return freespace.Measure(root)
}

// DiskFullRefusalError refuses a Resume of a disk-full recovery while the
// volume is still too full to run a turn on. It is an ErrInvalidTransition,
// so the routes that map that refusal keep working, and its text names the
// volume, the machine when the reading came from one, the room left and
// where the figures are shown.
type DiskFullRefusalError struct {
	Volume      string
	Label       string
	MachineName string
	FreeBytes   int64
	TotalBytes  int64
	Refusal     freespace.Threshold
}

func diskFullVolumeName(volume, label, machineName string) string {
	shown := diskVolumeDisplay(label, volume)
	if machineName != "" {
		return "the volume " + shown + " on machine " + machineName
	}
	return "the volume " + shown + " holding aimebu's data on the host machine"
}

func (e *DiskFullRefusalError) Error() string {
	refusal := e.Refusal
	if !refusal.Valid() {
		refusal = freespace.DefaultRefusalThreshold()
	}
	over := fmt.Sprintf("%d%% used, at or above the refusal level (%s)", freespace.PercentUsed(freespace.Usage{
		FreeBytes: e.FreeBytes, TotalBytes: e.TotalBytes,
	}), refusal.Describe())
	if refusal.Unit == freespace.UnitGiBFree {
		over = fmt.Sprintf("%s free, at or below the refusal level (%s)", freespace.FormatBytes(e.FreeBytes), refusal.Describe())
	}
	return diskFullVolumeName(e.Volume, e.Label, e.MachineName) + " is still too full to run a turn on: " + over +
		". Free space first (the Health page shows the figures), then Retry"
}

func (e *DiskFullRefusalError) Unwrap() error { return ErrInvalidTransition }

// machineDiskVolumeBest picks the stored reading that speaks for path: the
// volume with the longest matching root, else the machine's data-root volume.
// A machine with one reading and no root match uses it. It reports false
// when the machine has no readings.
func machineDiskVolumeBest(rows []MachineDiskVolume, path string) (MachineDiskVolume, bool) {
	if len(rows) == 0 {
		return MachineDiskVolume{}, false
	}
	var best MachineDiskVolume
	bestLen := -1
	for _, row := range rows {
		matchedPath := diskPathForMatch(path, row.IsHost)
		if matchedPath == "" {
			continue
		}
		for _, root := range row.Roots {
			if root == "" {
				continue
			}
			matchedRoot := diskPathForMatch(root, row.IsHost)
			if matchedRoot == "" || !diskRootMatchesPath(root, matchedPath, row.IsHost) {
				continue
			}
			if len(matchedRoot) > bestLen {
				bestLen = len(matchedRoot)
				best = row
			}
		}
	}
	if bestLen >= 0 {
		return best, true
	}
	for _, row := range rows {
		if row.DataRoot {
			return row, true
		}
	}
	if len(rows) == 1 {
		return rows[0], true
	}
	return MachineDiskVolume{}, false
}

// diskReadingForTurn reads the volume of the turn's agent machine and
// checkout, falling back to the host data volume when that machine has no
// reading. A machine whose reading is stale counts as unknown (no refusal).
func diskReadingForTurn(ctx context.Context, s *Store, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, turnID, machineID, machineName, path string, now time.Time) (freespace.Usage, string, string, bool, error) {
	if machineID != "" {
		rows, err := q.QueryContext(ctx, `SELECT v.volume,v.label,v.free_bytes,v.total_bytes,v.roots_json,v.worktrees_json,v.data_root,v.observed_at,COALESCE(n.notified,0),m.is_host
			FROM machine_disk_volume v JOIN machine m ON m.id=v.machine_id LEFT JOIN machine_disk_notice n ON n.machine_id=v.machine_id AND n.volume=v.volume
			WHERE v.machine_id=?`, machineID)
		if err != nil {
			return freespace.Usage{}, "", machineID, false, err
		}
		var volumes []MachineDiskVolume
		for rows.Next() {
			var item MachineDiskVolume
			var rootsJSON, worktreesJSON string
			var dataRoot, notified int
			if err := rows.Scan(&item.Volume, &item.Label, &item.FreeBytes, &item.TotalBytes, &rootsJSON, &worktreesJSON, &dataRoot, &item.ObservedAt, &notified, &item.IsHost); err != nil {
				rows.Close()
				return freespace.Usage{}, "", machineID, false, err
			}
			_ = json.Unmarshal([]byte(rootsJSON), &item.Roots)
			if item.Label == "" {
				item.Label = freespace.VolumeLabel(item.Volume)
			}
			item.DataRoot = dataRoot != 0
			item.Notice = notified != 0
			item.Stale = item.StaleAt(now)
			item.MachineID = machineID
			item.MachineName = machineName
			volumes = append(volumes, item)
		}
		if err := rows.Close(); err != nil {
			return freespace.Usage{}, "", machineID, false, err
		}
		if err := rows.Err(); err != nil {
			return freespace.Usage{}, "", machineID, false, err
		}
		if len(volumes) > 0 {
			if row, ok := machineDiskVolumeBest(volumes, path); ok {
				return row.Usage(), row.MachineName, row.MachineID, !row.Stale, nil
			}
			// The machine reported volumes, but none speaks for this path or its data root: unknown, never the host's figure.
			return freespace.Usage{}, "", machineID, false, nil
		}
	}
	usage, err := s.diskUsage()
	if err != nil {
		return freespace.Usage{}, "", "", false, nil
	}
	hostID := ""
	_ = q.QueryRowContext(ctx, `SELECT id FROM machine WHERE is_host=1 LIMIT 1`).Scan(&hostID)
	return usage, "", hostID, true, nil
}

// diskFullRefusalTx reads the turn machine's volume (or the host data volume
// when that machine has no reading) and refuses a Resume when it is still too
// full; a volume that cannot be read or whose reading is stale does not
// block the decision.
func diskFullRefusalTx(tx *Tx, turnID string) error {
	settings, err := diskSettingsQuery(tx.ctx, tx.tx)
	if err != nil {
		return nil
	}
	machineID, machineName, path := machineDiskFolderForTurn(tx.ctx, tx.tx, turnID)
	usage, name, readingMachineID, fresh, err := diskReadingForTurn(tx.ctx, tx.store, tx.tx, turnID, machineID, machineName, path, time.Now())
	if err != nil || !fresh {
		return nil
	}
	effective, err := effectiveDiskSettingsQuery(tx.ctx, tx.tx, readingMachineID, usage.Volume, settings)
	if err != nil {
		effective = settings
	}
	if !effective.Refusal.AtOrAbove(usage) {
		return nil
	}
	return &DiskFullRefusalError{Volume: usage.Volume, Label: usage.Label, MachineName: name, FreeBytes: usage.FreeBytes, TotalBytes: usage.TotalBytes,
		Refusal: effective.Refusal}
}

// diskFullQuestion is the recovery card's text for a disk-full death: the
// cause, the sentence the process gave, the room left and where the figures
// are shown. When the turn's machine reported a volume, the card names that
// machine and volume; otherwise it shows the host volume holding aimebu's
// data. A launch that never started is offered Retry alone, like any other
// failure before the turn did anything; a turn that died mid-flight keeps
// Resume.
func diskFullQuestion(usage freespace.Usage, machineName string, settings DiskSettings, startFailure bool, detail string) (string, []string) {
	free := freespace.FormatBytes(usage.FreeBytes)
	where := "the volume holding aimebu's data on the host machine"
	if machineName != "" && usage.Volume != "" {
		where = "the volume " + diskVolumeDisplay(usage.Label, usage.Volume) + " on machine " + machineName
	} else if usage.Volume != "" {
		label := usage.Label
		if label == "" {
			label = freespace.VolumeLabel(usage.Volume)
		}
		if label != "" && label != usage.Volume {
			where = "the volume " + diskVolumeDisplay(label, usage.Volume) + " holding aimebu's data on the host machine"
		} else {
			where += " (" + usage.Volume + ")"
		}
	}
	if usage.Volume == "" {
		free = "an unknown amount of space"
	}
	if detail == "" {
		detail = "the harness gave no detail"
	}
	if startFailure {
		question := fmt.Sprintf("The agent could not start: %s A disk ran out of space. %s is free on %s; the Health page shows the figures. Free space, then Retry.",
			sentenceEnd(detail), free, where)
		return question, []string{"Retry", "Abandon"}
	}
	question := fmt.Sprintf("The agent's turn ended because a disk ran out of space (%s). %s is free on %s; the Health page shows the figures. Free space, then Retry; Resume is refused while that volume stays at or above the refusal level (%s).",
		detail, free, where, settings.Refusal.Describe())
	return question, []string{"Resume", "Retry", "Abandon"}
}

// diskFullDetail is the sentence the card quotes: the recorded evidence of
// the exit, with the leading exit line dropped, trimmed the way a held
// answer's detail is. The summary is never quoted: it is the turn's result
// text too, which an agent that merely talked about a full disk fills with
// the same words (see DiskFullEvidence).
func diskFullDetail(evidence string) string {
	detail := strings.TrimSpace(evidence)
	if rest, ok := strings.CutPrefix(detail, "Process exited with code "); ok {
		if _, after, found := strings.Cut(rest, "."); found {
			detail = strings.TrimSpace(after)
		}
	}
	return recoveryEvidence(detail)
}
