package store

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/freespace"
)

// diskFullReason is the recovery phase for a turn whose process died for
// lack of space: the card names the cause and the room left, and a Resume is
// refused while the volume is still too full (see DiskFullRefusalError).
const diskFullReason = "disk_full"

// diskFullEvidence reads a disk-full death out of the process failure's own
// text: the sanitized error event and stderr tail of a failed exit. Go
// writes "no space left on device" (syscall.ENOSPC's own text), and shell
// tools echo the same sentence from launch scripts, so one matcher covers
// both; "ENOSPC" is the errno name the supervisor and the C libraries spell
// it with. A turn summary or result text never counts: an agent that merely
// talked about a full disk did not die of one.
func diskFullEvidence(texts ...string) bool {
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
	return freespace.Statfs(root)
}

// DiskFullRefusalError refuses a Resume of a disk-full recovery while the
// volume is still too full to run a turn on. It is an ErrInvalidTransition,
// so the routes that map that refusal keep working, and its text names the
// volume, the room left and where the figures are shown.
type DiskFullRefusalError struct {
	Volume     string
	FreeBytes  int64
	TotalBytes int64
}

func (e *DiskFullRefusalError) Error() string {
	over := fmt.Sprintf("%s free, below the %s refusal level", freespace.FormatBytes(e.FreeBytes),
		freespace.FormatBytes(freespace.RefusalFreeBytes))
	if e.FreeBytes > freespace.RefusalFreeBytes {
		over = fmt.Sprintf("%d%% used, at or above the %d%% refusal level", freespace.PercentUsed(freespace.Usage{
			FreeBytes: e.FreeBytes, TotalBytes: e.TotalBytes,
		}), freespace.RefusalUsedPercent)
	}
	return "the volume holding aimebu's data on the host machine (" + e.Volume + ") is still too full to run a turn on: " + over +
		". Free space first (the Health page shows the figures), then Retry"
}

func (e *DiskFullRefusalError) Unwrap() error { return ErrInvalidTransition }

// diskFullRefusal reads the volume once and refuses a Resume when it is
// still too full; a volume that cannot be read does not block the decision.
func diskFullRefusal(s *Store) error {
	usage, err := s.diskUsage()
	if err != nil {
		return nil
	}
	if !freespace.AboveRefusal(usage) {
		return nil
	}
	return &DiskFullRefusalError{Volume: usage.Volume, FreeBytes: usage.FreeBytes, TotalBytes: usage.TotalBytes}
}

// diskFullQuestion is the recovery card's text for a disk-full death: the
// cause, the sentence the process gave, the room left and where the figures
// are shown. The figures are the host's: the server reads the volume holding
// its own data, and a remote machine's volumes come with the disk watchdog. A
// launch that never started is offered Retry alone, like any other failure
// before the turn did anything; a turn that died mid-flight keeps Resume.
func diskFullQuestion(usage freespace.Usage, startFailure bool, detail string) (string, []string) {
	volume := usage.Volume
	free := freespace.FormatBytes(usage.FreeBytes)
	if usage.Volume == "" {
		volume = "the volume holding aimebu's data on the host machine"
		free = "an unknown amount of space"
	}
	if detail == "" {
		detail = "the harness gave no detail"
	}
	if startFailure {
		question := fmt.Sprintf("The agent could not start: %s A disk ran out of space. %s is free on %s, the volume holding aimebu's data on the host machine (a remote machine's volumes come with the disk watchdog); the Health page shows the figures. Free space, then Retry.",
			sentenceEnd(detail), free, volume)
		return question, []string{"Retry", "Abandon"}
	}
	question := fmt.Sprintf("The agent's turn ended because a disk ran out of space (%s). %s is free on %s, the volume holding aimebu's data on the host machine (a remote machine's volumes come with the disk watchdog); the Health page shows the figures. Free space, then Retry; Resume is refused while that volume stays at or above the refusal level (%d%% used or %s free).",
		detail, free, volume, freespace.RefusalUsedPercent, freespace.FormatBytes(freespace.RefusalFreeBytes))
	return question, []string{"Resume", "Retry", "Abandon"}
}

// diskFullDetail is the sentence the card quotes: the recorded evidence of
// the exit, with the leading exit line dropped, trimmed the way a held
// answer's detail is. The summary is never quoted: it is the turn's result
// text too, which an agent that merely talked about a full disk fills with
// the same words (see diskFullEvidence).
func diskFullDetail(evidence string) string {
	detail := strings.TrimSpace(evidence)
	if rest, ok := strings.CutPrefix(detail, "Process exited with code "); ok {
		if _, after, found := strings.Cut(rest, "."); found {
			detail = strings.TrimSpace(after)
		}
	}
	return recoveryEvidence(detail)
}
