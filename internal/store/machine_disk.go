package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
)

// DiskSnapshotMaxAge bounds how old a machine's reported disk reading may be
// before admission treats the volume as unknown; an unknown reading never
// blocks a spawn or a command.
const DiskSnapshotMaxAge = 15 * time.Minute

// DiskWorktree is one worktree in a disk-watch report: its display name and
// measured size.
type DiskWorktree struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// DiskWatchVolume is one volume in a machine's disk-watch report.
type DiskWatchVolume struct {
	Volume     string         `json:"volume"`
	Device     string         `json:"device,omitempty"`
	Label      string         `json:"label,omitempty"`
	FreeBytes  int64          `json:"free_bytes"`
	TotalBytes int64          `json:"total_bytes"`
	Roots      []string       `json:"roots"`
	DataRoot   bool           `json:"data_root,omitempty"`
	Worktrees  []DiskWorktree `json:"worktrees,omitempty"`
}

// DiskWatchReport is the frame a supervisor sends on its disk-watch cadence:
// the volumes holding the machine's data root and mapped project worktree
// roots, with worktrees only when they were measured.
type DiskWatchReport struct {
	ObservedAt string            `json:"observed_at"`
	Volumes    []DiskWatchVolume `json:"volumes"`
}

// MachineDiskVolume is the stored reading of one volume on one machine.
type MachineDiskVolume struct {
	MachineID   string         `json:"machine_id"`
	MachineName string         `json:"machine_name"`
	IsHost      bool           `json:"-"`
	Volume      string         `json:"volume"`
	Label       string         `json:"label,omitempty"`
	FreeBytes   int64          `json:"free_bytes"`
	TotalBytes  int64          `json:"total_bytes"`
	Roots       []string       `json:"roots"`
	Worktrees   []DiskWorktree `json:"-"`
	DataRoot    bool           `json:"data_root,omitempty"`
	ObservedAt  string         `json:"observed_at"`
	Notice      bool           `json:"notice"`
	Stale       bool           `json:"stale"`
}

func (v MachineDiskVolume) Usage() freespace.Usage {
	return freespace.Usage{Volume: v.Volume, Label: v.Label, FreeBytes: v.FreeBytes, TotalBytes: v.TotalBytes}
}

// StaleAt reports whether the reading is older than DiskSnapshotMaxAge at
// now. An unparseable timestamp counts as stale (unknown).
func (v MachineDiskVolume) StaleAt(now time.Time) bool {
	observed, err := time.Parse(time.RFC3339, v.ObservedAt)
	if err != nil {
		return true
	}
	return now.Sub(observed) > DiskSnapshotMaxAge
}

// PathOnVolume reports whether any root of the volume is the path or an
// ancestor of it. A host volume's paths resolve against the server's
// filesystem; a remote volume's paths belong to that machine and are only
// cleaned, never resolved against the server's filesystem.
func (v MachineDiskVolume) PathOnVolume(path string) bool {
	if path == "" {
		return false
	}
	for _, root := range v.Roots {
		if diskRootMatchesPath(root, path, v.IsHost) {
			return true
		}
	}
	return false
}

func diskPathForMatch(path string, resolve bool) string {
	if resolve {
		return freespace.CanonicalPath(path)
	}
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

func diskRootMatchesPath(root, path string, resolve bool) bool {
	if root == "" || path == "" {
		return false
	}
	matchedRoot := diskPathForMatch(root, resolve)
	matchedPath := diskPathForMatch(path, resolve)
	if matchedRoot == "" || matchedPath == "" {
		return false
	}
	if matchedRoot == string(filepath.Separator) {
		return matchedPath == matchedRoot
	}
	return matchedPath == matchedRoot || strings.HasPrefix(matchedPath, matchedRoot+string(filepath.Separator))
}

// RecordMachineDiskReport replaces one machine's stored volume readings with
// the report and, for every volume that has just crossed the notice level,
// posts one notice in each affected project's home room and one owner event.
// The notice state is persisted: a volume already notified does not announce
// again until a report shows it below the notice level.
func (s *Store) RecordMachineDiskReport(ctx context.Context, machineID string, report DiskWatchReport) error {
	if err := s.checkTxReentry(ctx); err != nil {
		return err
	}
	observedAt := strings.TrimSpace(report.ObservedAt)
	if observedAt == "" {
		observedAt = timestamp()
	}
	if _, err := time.Parse(time.RFC3339, observedAt); err != nil {
		return fmt.Errorf("disk watch report observed_at: %w", err)
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var machineName string
		var isHost bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT name,is_host FROM machine WHERE id=?`, machineID).Scan(&machineName, &isHost); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrForbidden
			}
			return err
		}
		settings, err := diskSettingsQuery(tx.ctx, tx.tx)
		if err != nil {
			return err
		}
		folders, err := machineProjectFoldersTx(tx, machineID, isHost)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, volume := range mergeDiskWatchVolumes(report.Volumes, isHost) {
			seen[volume.Volume] = true
			roots := cleanDiskRoots(volume.Roots)
			worktrees := sortedWorktrees(volume.Worktrees)
			rootsJSON, err := json.Marshal(roots)
			if err != nil {
				return err
			}
			worktreesJSON, err := json.Marshal(worktrees)
			if err != nil {
				return err
			}
			dataRoot := 0
			if volume.DataRoot {
				dataRoot = 1
			}
			device := strings.TrimSpace(volume.Device)
			label := strings.TrimSpace(volume.Label)
			if label == "" {
				label = freespace.VolumeLabel(volume.Volume)
			}
			if _, err := tx.Exec(`INSERT INTO machine_disk_volume(machine_id,volume,label,free_bytes,total_bytes,roots_json,worktrees_json,data_root,observed_at)
				VALUES (?,?,?,?,?,?,?,?,?)
				ON CONFLICT(machine_id,volume) DO UPDATE SET label=excluded.label,free_bytes=excluded.free_bytes,total_bytes=excluded.total_bytes,
					roots_json=excluded.roots_json,worktrees_json=excluded.worktrees_json,data_root=excluded.data_root,observed_at=excluded.observed_at`,
				machineID, volume.Volume, label, volume.FreeBytes, volume.TotalBytes, string(rootsJSON), string(worktreesJSON), dataRoot, observedAt); err != nil {
				return err
			}
			usage := freespace.Usage{Volume: volume.Volume, Device: device, Label: label, FreeBytes: volume.FreeBytes, TotalBytes: volume.TotalBytes}
			effective, err := effectiveDiskSettingsQuery(tx.ctx, tx.tx, machineID, volume.Volume, settings)
			if err != nil {
				return err
			}
			above := effective.Notice.AtOrAbove(usage)
			var notified int
			err = tx.tx.QueryRowContext(tx.ctx, `SELECT notified FROM machine_disk_notice WHERE machine_id=? AND volume=?`, machineID, volume.Volume).Scan(&notified)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if !above {
				if notified != 0 {
					if _, err := tx.Exec(`UPDATE machine_disk_notice SET notified=0 WHERE machine_id=? AND volume=?`, machineID, volume.Volume); err != nil {
						return err
					}
					if err := tx.resolveSystemAlertsByRequester(diskSpaceLowRequester(machineID, volume.Volume), "below the notice level"); err != nil {
						return err
					}
				}
				continue
			}
			if notified != 0 {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO machine_disk_notice(machine_id,volume,notified) VALUES (?,?,1)
				ON CONFLICT(machine_id,volume) DO UPDATE SET notified=1`, machineID, volume.Volume); err != nil {
				return err
			}
			body := diskNoticeText(machineName, usage, label, effective, worktrees)
			affected := []string{}
			for _, folder := range folders {
				if !rootsTouchFolder(roots, folder.Folder) {
					continue
				}
				affected = append(affected, folder.ProjectID)
				var roomID string
				err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' ORDER BY created_at,id LIMIT 1`, folder.ProjectID).Scan(&roomID)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				var lifecycle string
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, roomID).Scan(&lifecycle); err != nil {
					return err
				}
				if lifecycle != "open" {
					continue
				}
				if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body}); err != nil {
					return err
				}
				if _, _, err := tx.createSystemAlert(folder.ProjectID, roomID, SystemAlertDiskSpaceLow, diskSpaceLowRequester(machineID, volume.Volume), body); err != nil {
					return err
				}
			}
			payload, err := json.Marshal(map[string]any{
				"machine_id":   machineID,
				"machine_name": machineName,
				"volume":       volume.Volume,
				"device":       device,
				"label":        label,
				"free_bytes":   volume.FreeBytes,
				"total_bytes":  volume.TotalBytes,
				"used_percent": freespace.PercentUsed(usage),
				"notice":       effective.Notice,
				"worktrees":    worktrees,
				"projects":     affected,
			})
			if err != nil {
				return err
			}
			if _, err := tx.AppendEvent(Event{Kind: "disk_space_low", PayloadJSON: string(payload)}); err != nil {
				return err
			}
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT volume FROM machine_disk_volume WHERE machine_id=?`, machineID)
		if err != nil {
			return err
		}
		old := []string{}
		for rows.Next() {
			var volume string
			if err := rows.Scan(&volume); err != nil {
				rows.Close()
				return err
			}
			if !seen[volume] {
				old = append(old, volume)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, volume := range old {
			if _, err := tx.Exec(`DELETE FROM machine_disk_volume WHERE machine_id=? AND volume=?`, machineID, volume); err != nil {
				return err
			}
			if err := tx.resolveSystemAlertsByRequester(diskSpaceLowRequester(machineID, volume), "volume no longer reported"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM machine_disk_notice WHERE machine_id=? AND volume NOT IN (SELECT volume FROM machine_disk_volume WHERE machine_id=?)`, machineID, machineID); err != nil {
			return err
		}
		return nil
	})
}

type machineProjectFolder struct {
	ProjectID string
	Folder    string
}

func machineProjectFoldersTx(tx *Tx, machineID string, isHost bool) ([]machineProjectFolder, error) {
	var rows *sql.Rows
	var err error
	if isHost {
		rows, err = tx.tx.QueryContext(tx.ctx, `SELECT p.id,p.folder FROM project p WHERE p.system=0 AND p.archived_at IS NULL AND p.folder<>'' ORDER BY p.id`)
	} else {
		rows, err = tx.tx.QueryContext(tx.ctx, `SELECT p.id,f.folder FROM project p JOIN project_machine_folder f ON f.project_id=p.id AND f.machine_id=?
			WHERE p.system=0 AND p.archived_at IS NULL AND f.folder<>'' ORDER BY p.id`, machineID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []machineProjectFolder{}
	for rows.Next() {
		var item machineProjectFolder
		if err := rows.Scan(&item.ProjectID, &item.Folder); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// mergeDiskWatchVolumes folds one machine's reported volumes into one entry
// per volume. The host reports the filesystem the server itself sits on, so
// its volume keys are canonicalised here; a remote machine's paths are
// passed through cleaned but unresolved, because a symlink in them names a
// directory on that machine and resolving them against the local
// filesystem would merge or rename them wrongly.
func mergeDiskWatchVolumes(in []DiskWatchVolume, canonicalize bool) []DiskWatchVolume {
	out := []DiskWatchVolume{}
	index := map[string]int{}
	for _, volume := range in {
		key := volume.Volume
		if canonicalize {
			key = freespace.CanonicalVolume(key)
		} else {
			key = filepath.Clean(key)
		}
		if key == "" || key == "." {
			continue
		}
		volume.Volume = key
		if i, ok := index[key]; ok {
			existing := &out[i]
			existing.FreeBytes, existing.TotalBytes = volume.FreeBytes, volume.TotalBytes
			if existing.Device == "" {
				existing.Device = volume.Device
			}
			if existing.Label == "" {
				existing.Label = volume.Label
			}
			existing.Roots = append(existing.Roots, volume.Roots...)
			existing.Worktrees = append(existing.Worktrees, volume.Worktrees...)
			existing.DataRoot = existing.DataRoot || volume.DataRoot
			continue
		}
		index[key] = len(out)
		out = append(out, volume)
	}
	return out
}

func cleanDiskRoots(roots []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		root = filepath.Clean(root)
		if !seen[root] {
			seen[root] = true
			out = append(out, root)
		}
	}
	return out
}

func sortedWorktrees(worktrees []DiskWorktree) []DiskWorktree {
	out := append([]DiskWorktree(nil), worktrees...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > 10 {
		out = out[:10]
	}
	if out == nil {
		out = []DiskWorktree{}
	}
	return out
}

func rootsTouchFolder(roots []string, folder string) bool {
	canonicalFolder := freespace.CanonicalPath(folder)
	if canonicalFolder == "" {
		return false
	}
	for _, root := range roots {
		canonicalRoot := freespace.CanonicalPath(root)
		if canonicalRoot == "" {
			continue
		}
		if canonicalRoot == canonicalFolder {
			return true
		}
		if canonicalRoot == string(filepath.Separator) || canonicalFolder == string(filepath.Separator) {
			continue
		}
		if strings.HasPrefix(canonicalRoot, canonicalFolder+string(filepath.Separator)) ||
			strings.HasPrefix(canonicalFolder, canonicalRoot+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func diskVolumeDisplay(label, volume string) string {
	if label == "" {
		label = freespace.VolumeLabel(volume)
	}
	if label == "" || label == volume {
		return volume
	}
	if volume == "" {
		return label
	}
	return label + " (" + volume + ")"
}

func diskNoticeText(machineName string, usage freespace.Usage, label string, settings DiskSettings, worktrees []DiskWorktree) string {
	used := freespace.PercentUsed(usage)
	text := fmt.Sprintf("Disk space is low on %s: volume %s has %s free of %s (%d%% used), at or above the notice level (%s).",
		machineName, diskVolumeDisplay(label, usage.Volume), freespace.FormatBytes(usage.FreeBytes), freespace.FormatBytes(usage.TotalBytes),
		used, settings.Notice.Describe())
	if len(worktrees) > 0 {
		parts := make([]string, 0, len(worktrees))
		for _, item := range worktrees {
			parts = append(parts, fmt.Sprintf("%s (%s)", item.Name, freespace.FormatBytes(item.Bytes)))
		}
		text += " Largest worktrees: " + strings.Join(parts, ", ") + "."
	}
	text += " Free space from the Health page."
	return text
}

// MachineDiskVolumes reads one machine's stored volume readings, newest report
// first as stored, with staleness computed against now.
func (s *Store) MachineDiskVolumes(ctx context.Context, machineID string, now time.Time) ([]MachineDiskVolume, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT v.machine_id,m.name,m.is_host,v.volume,v.label,v.free_bytes,v.total_bytes,v.roots_json,v.worktrees_json,
		v.data_root,v.observed_at,COALESCE(n.notified,0)
		FROM machine_disk_volume v JOIN machine m ON m.id=v.machine_id
		LEFT JOIN machine_disk_notice n ON n.machine_id=v.machine_id AND n.volume=v.volume
		WHERE v.machine_id=? ORDER BY m.name,v.volume`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMachineDiskVolumes(rows, now)
}

// AllMachineDiskVolumes reads every machine's stored volume readings.
func (s *Store) AllMachineDiskVolumes(ctx context.Context, now time.Time) ([]MachineDiskVolume, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT v.machine_id,m.name,m.is_host,v.volume,v.label,v.free_bytes,v.total_bytes,v.roots_json,v.worktrees_json,
		v.data_root,v.observed_at,COALESCE(n.notified,0)
		FROM machine_disk_volume v JOIN machine m ON m.id=v.machine_id
		LEFT JOIN machine_disk_notice n ON n.machine_id=v.machine_id AND n.volume=v.volume
		ORDER BY m.name,v.volume`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMachineDiskVolumes(rows, now)
}

func scanMachineDiskVolumes(rows *sql.Rows, now time.Time) ([]MachineDiskVolume, error) {
	out := []MachineDiskVolume{}
	for rows.Next() {
		var item MachineDiskVolume
		var rootsJSON, worktreesJSON string
		var dataRoot, notified int
		if err := rows.Scan(&item.MachineID, &item.MachineName, &item.IsHost, &item.Volume, &item.Label, &item.FreeBytes, &item.TotalBytes,
			&rootsJSON, &worktreesJSON, &dataRoot, &item.ObservedAt, &notified); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(rootsJSON), &item.Roots); err != nil {
			item.Roots = []string{}
		}
		if err := json.Unmarshal([]byte(worktreesJSON), &item.Worktrees); err != nil {
			item.Worktrees = []DiskWorktree{}
		}
		if item.Roots == nil {
			item.Roots = []string{}
		}
		if item.Label == "" {
			item.Label = freespace.VolumeLabel(item.Volume)
		}
		item.DataRoot = dataRoot != 0
		item.Notice = notified != 0
		item.Stale = item.StaleAt(now)
		out = append(out, item)
	}
	return out, rows.Err()
}

// MachineDiskFolderForTurn resolves the machine and checkout path of a turn's
// agent, or empty strings when either is not known.
func machineDiskFolderForTurn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, turnID string) (machineID, machineName, path string) {
	var mid, mname, checkout sql.NullString
	err := q.QueryRowContext(ctx, `SELECT a.machine_id,m.name,c.canonical_path
		FROM turn t JOIN agent a ON a.id=t.agent_id
		LEFT JOIN machine m ON m.id=a.machine_id
		LEFT JOIN checkout c ON c.id=a.checkout_id
		WHERE t.id=?`, turnID).Scan(&mid, &mname, &checkout)
	if err != nil {
		return "", "", ""
	}
	return mid.String, mname.String, checkout.String
}

// MachineDiskWatchRoots lists the deduplicated non-system project folders mapped on a machine: the projects' own folders for the
// host, the machine's mapped folders for another machine. Host paths are resolved through the server's filesystem; remote paths are
// only cleaned, never resolved through the server's symlinks. Archived projects and projects without a folder on the machine are left out.
func (s *Store) MachineDiskWatchRoots(ctx context.Context, machineID string) ([]string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	var isHost bool
	if err := s.db.QueryRowContext(ctx, `SELECT is_host FROM machine WHERE id=?`, machineID).Scan(&isHost); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	var rows *sql.Rows
	var err error
	if isHost {
		rows, err = s.db.QueryContext(ctx, `SELECT folder FROM project WHERE system=0 AND archived_at IS NULL AND folder<>'' ORDER BY id`)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT f.folder FROM project p JOIN project_machine_folder f ON f.project_id=p.id AND f.machine_id=?
			WHERE p.system=0 AND p.archived_at IS NULL AND f.folder<>'' ORDER BY p.id`, machineID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	out := []string{}
	canonicalRoots := []string{}
	for rows.Next() {
		var folder string
		if err := rows.Scan(&folder); err != nil {
			return nil, err
		}
		folder = filepath.Clean(folder)
		if !seen[folder] {
			seen[folder] = true
			out = append(out, folder)
			canonicalRoots = append(canonicalRoots, diskPathForMatch(folder, isHost))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	worktrees, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.canonical_path FROM room_worktree_instance c
		JOIN room r ON r.id=c.room_id JOIN project p ON p.id=r.project_id
		WHERE c.machine_id=? AND c.canonical_path<>'' AND c.state IN ('ready','preserved') AND p.system=0 AND p.archived_at IS NULL
		ORDER BY c.canonical_path`, machineID)
	if err != nil {
		return nil, err
	}
	defer worktrees.Close()
	for worktrees.Next() {
		var path string
		if err := worktrees.Scan(&path); err != nil {
			return nil, err
		}
		root := diskPathForMatch(strings.TrimSpace(path), isHost)
		if root == "" || seen[root] {
			continue
		}
		inside := false
		for _, ancestor := range canonicalRoots {
			if ancestor == "" {
				continue
			}
			if ancestor == string(filepath.Separator) || root == ancestor || strings.HasPrefix(root, ancestor+string(filepath.Separator)) {
				inside = true
				break
			}
		}
		if inside {
			continue
		}
		seen[root] = true
		out = append(out, root)
	}
	return out, worktrees.Err()
}
