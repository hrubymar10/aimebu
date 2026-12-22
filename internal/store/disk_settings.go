package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/hrubymar10/aimebu/v2/internal/freespace"
)

// DiskSettings are the disk-space thresholds: at or above the notice
// threshold the owner and the affected projects are told once; at or above
// the refusal threshold new spawns and run_command jobs on the volume's
// machine are refused. Each threshold uses one unit, percent_used or
// gib_free. The global pair is the fixed built-in defaults: it is no longer
// stored or editable, and a volume is tuned only with its own override.
type DiskSettings struct {
	Notice  freespace.Threshold `json:"notice"`
	Refusal freespace.Threshold `json:"refusal"`
}

// DiskOverride is a per-volume pair of thresholds replacing the global
// defaults for one machine's volume. Both thresholds are always stored
// together; no row means the volume inherits the global defaults.
type DiskOverride struct {
	MachineID string              `json:"machine_id"`
	Volume    string              `json:"volume"`
	Notice    freespace.Threshold `json:"notice"`
	Refusal   freespace.Threshold `json:"refusal"`
}

const (
	DiskNoticeUnitKey   = "disk.notice_unit"
	DiskNoticeValueKey  = "disk.notice_value"
	DiskRefusalUnitKey  = "disk.refusal_unit"
	DiskRefusalValueKey = "disk.refusal_value"

	legacyDiskNoticeUsedPercentKey  = "disk.notice_used_percent"
	legacyDiskNoticeFreeBytesKey    = "disk.notice_free_bytes"
	legacyDiskRefusalUsedPercentKey = "disk.refusal_used_percent"
	legacyDiskRefusalFreeBytesKey   = "disk.refusal_free_bytes"

	legacyMinDiskUsedPercent = 1
	legacyMaxDiskUsedPercent = 100
	legacyMinDiskFreeBytes   = int64(1) << 20
	legacyMaxDiskFreeBytes   = int64(1) << 50
)

// DefaultDiskSettings are the thresholds a fresh install and a missing or
// corrupt stored threshold use: notice at 85% used, refuse at 3 GiB free.
func DefaultDiskSettings() DiskSettings {
	return DiskSettings{
		Notice:  freespace.DefaultNoticeThreshold(),
		Refusal: freespace.DefaultRefusalThreshold(),
	}
}

// ErrInvalidDiskSettings is returned for a threshold outside its range or
// for a refusal threshold that is not strictly stricter than the notice
// threshold of the same unit.
var ErrInvalidDiskSettings = errors.New("invalid disk settings")

// diskThresholdsAreDefault reports whether a threshold pair is exactly the
// built-in defaults, which nothing needs to be stored for.
func diskThresholdsAreDefault(d DiskSettings) bool {
	return d.Notice == freespace.DefaultNoticeThreshold() && d.Refusal == freespace.DefaultRefusalThreshold()
}

func validDiskThresholdPair(notice, refusal freespace.Threshold) bool {
	if !notice.Valid() || !refusal.Valid() {
		return false
	}
	if notice.Unit != refusal.Unit {
		return true
	}
	if notice.Unit == freespace.UnitPercentUsed {
		return refusal.Value > notice.Value
	}
	return refusal.Value < notice.Value
}

// ValidDiskSettings reports whether both thresholds are valid and a
// same-unit refusal threshold is strictly stricter than the notice threshold.
func ValidDiskSettings(d DiskSettings) bool {
	return validDiskThresholdPair(d.Notice, d.Refusal)
}

func diskSettingText(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, key string) (string, bool, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM global_setting WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// DiskSettings returns the disk thresholds that apply where no override
// does: the fixed built-in defaults. The global pair is no longer stored or
// editable (migration 225 turned a customized stored pair into per-volume
// overrides and deleted the keys), so there is nothing to read.
func (s *Store) DiskSettings(context.Context) (DiskSettings, error) {
	return DefaultDiskSettings(), nil
}

func diskSettingsQuery(context.Context, interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (DiskSettings, error) {
	return DefaultDiskSettings(), nil
}

// SetDiskOverrides replaces every per-volume override in one transaction
// after validating them. The global defaults are fixed and stay untouched;
// any invalid threshold pair, unknown machine or duplicate override rejects
// the whole save.
func (s *Store) SetDiskOverrides(ctx context.Context, overrides []DiskOverride) error {
	canonicalized := make([]DiskOverride, 0, len(overrides))
	seen := map[string]bool{}
	for _, item := range overrides {
		if item.MachineID == "" {
			return fmt.Errorf("%w: an override needs a machine_id", ErrInvalidDiskSettings)
		}
		item.Volume = freespace.CanonicalVolume(item.Volume)
		if item.Volume == "" {
			return fmt.Errorf("%w: an override needs a volume", ErrInvalidDiskSettings)
		}
		if !validDiskThresholdPair(item.Notice, item.Refusal) {
			return fmt.Errorf("%w: override for %s on %s must be a valid notice and refusal pair, and a same-unit refusal threshold must be strictly stricter than the notice threshold",
				ErrInvalidDiskSettings, item.Volume, item.MachineID)
		}
		key := item.MachineID + "\x00" + item.Volume
		if seen[key] {
			return fmt.Errorf("%w: duplicate override for %s on %s", ErrInvalidDiskSettings, item.Volume, item.MachineID)
		}
		seen[key] = true
		canonicalized = append(canonicalized, item)
	}
	if err := s.checkTxReentry(ctx); err != nil {
		return err
	}
	return s.Tx(ctx, func(tx *Tx) error {
		if _, err := tx.Exec(`DELETE FROM machine_disk_threshold`); err != nil {
			return err
		}
		for _, item := range canonicalized {
			var exists int
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT 1 FROM machine WHERE id=?`, item.MachineID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: unknown machine %s", ErrInvalidDiskSettings, item.MachineID)
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO machine_disk_threshold(machine_id,volume,notice_unit,notice_value,refusal_unit,refusal_value,updated_at)
				VALUES (?,?,?,?,?,?,?)`, item.MachineID, item.Volume, item.Notice.Unit, item.Notice.ValueString(), item.Refusal.Unit, item.Refusal.ValueString(), timestamp()); err != nil {
				return err
			}
		}
		return nil
	})
}

// DiskOverrides returns every stored per-volume override ordered by machine
// and canonical volume.
func (s *Store) DiskOverrides(ctx context.Context) ([]DiskOverride, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT machine_id,volume,notice_unit,notice_value,refusal_unit,refusal_value
		FROM machine_disk_threshold ORDER BY machine_id,volume`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DiskOverride{}
	for rows.Next() {
		var item DiskOverride
		var noticeUnit, noticeValue, refusalUnit, refusalValue string
		if err := rows.Scan(&item.MachineID, &item.Volume, &noticeUnit, &noticeValue, &refusalUnit, &refusalValue); err != nil {
			return nil, err
		}
		item.Notice = thresholdFromStrings(noticeUnit, noticeValue)
		item.Refusal = thresholdFromStrings(refusalUnit, refusalValue)
		out = append(out, item)
	}
	return out, rows.Err()
}

func thresholdFromStrings(unit, value string) freespace.Threshold {
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return freespace.Threshold{}
	}
	return freespace.Threshold{Unit: unit, Value: parsed}
}

// effectiveDiskSettingsQuery resolves the thresholds for one machine volume:
// its override when one is stored and valid, otherwise the global pair.
func effectiveDiskSettingsQuery(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, machineID, volume string, global DiskSettings) (DiskSettings, error) {
	if machineID == "" || volume == "" {
		return global, nil
	}
	var noticeUnit, noticeValue, refusalUnit, refusalValue string
	err := q.QueryRowContext(ctx, `SELECT notice_unit,notice_value,refusal_unit,refusal_value
		FROM machine_disk_threshold WHERE machine_id=? AND volume=?`, machineID, freespace.CanonicalVolume(volume)).
		Scan(&noticeUnit, &noticeValue, &refusalUnit, &refusalValue)
	if errors.Is(err, sql.ErrNoRows) {
		return global, nil
	}
	if err != nil {
		return global, err
	}
	override := DiskSettings{Notice: thresholdFromStrings(noticeUnit, noticeValue), Refusal: thresholdFromStrings(refusalUnit, refusalValue)}
	if !ValidDiskSettings(override) {
		return global, nil
	}
	return override, nil
}

// EffectiveDiskSettings returns the pair that applies to one machine volume:
// its stored override, or the global default pair.
func (s *Store) EffectiveDiskSettings(ctx context.Context, machineID, volume string) (DiskSettings, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return DiskSettings{}, err
	}
	global, err := diskSettingsQuery(ctx, s.db)
	if err != nil {
		return DiskSettings{}, err
	}
	return effectiveDiskSettingsQuery(ctx, s.db, machineID, volume, global)
}

func legacyDiskInt(ctx context.Context, tx *sql.Tx, key string, min, max int) (int, bool) {
	raw, ok, err := diskSettingText(ctx, tx, key)
	if err != nil || !ok {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		return 0, false
	}
	return n, true
}

func legacyDiskBytes(ctx context.Context, tx *sql.Tx, key string, min, max int64) (int64, bool) {
	raw, ok, err := diskSettingText(ctx, tx, key)
	if err != nil || !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < min || n > max {
		return 0, false
	}
	return n, true
}

// migrateDiskThresholds moves the four old scalar disk keys to one threshold
// per notice and refusal. The priority follows the unit each new default
// uses: a customized notice percentage wins, else a customized notice free
// floor; a customized refusal free floor wins, else a customized refusal
// percentage. When the mapped pair is not valid, both thresholds fall back to
// the defaults. The old keys are deleted.
func migrateDiskThresholds(ctx context.Context, tx *sql.Tx) error {
	var legacyRows int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM global_setting WHERE key IN (?,?,?,?)`,
		legacyDiskNoticeUsedPercentKey, legacyDiskNoticeFreeBytesKey,
		legacyDiskRefusalUsedPercentKey, legacyDiskRefusalFreeBytesKey).Scan(&legacyRows); err != nil {
		return err
	}
	if legacyRows == 0 {
		return nil
	}
	notice := freespace.DefaultNoticeThreshold()
	if n, ok := legacyDiskInt(ctx, tx, legacyDiskNoticeUsedPercentKey, legacyMinDiskUsedPercent, legacyMaxDiskUsedPercent); ok && n != int(freespace.DefaultNoticeThreshold().Value) {
		notice = freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: float64(n)}
	} else if b, ok := legacyDiskBytes(ctx, tx, legacyDiskNoticeFreeBytesKey, legacyMinDiskFreeBytes, legacyMaxDiskFreeBytes); ok && b != int64(10)<<30 {
		notice = freespace.Threshold{Unit: freespace.UnitGiBFree, Value: float64(b) / float64(freespace.GiB)}
	}
	refusal := freespace.DefaultRefusalThreshold()
	if b, ok := legacyDiskBytes(ctx, tx, legacyDiskRefusalFreeBytesKey, legacyMinDiskFreeBytes, legacyMaxDiskFreeBytes); ok && b != int64(3)<<30 {
		refusal = freespace.Threshold{Unit: freespace.UnitGiBFree, Value: float64(b) / float64(freespace.GiB)}
	} else if n, ok := legacyDiskInt(ctx, tx, legacyDiskRefusalUsedPercentKey, legacyMinDiskUsedPercent, legacyMaxDiskUsedPercent); ok && n != 95 {
		refusal = freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: float64(n)}
	}
	if !validDiskThresholdPair(notice, refusal) {
		notice = freespace.DefaultNoticeThreshold()
		refusal = freespace.DefaultRefusalThreshold()
	}
	for _, key := range []string{
		legacyDiskNoticeUsedPercentKey,
		legacyDiskNoticeFreeBytesKey,
		legacyDiskRefusalUsedPercentKey,
		legacyDiskRefusalFreeBytesKey,
	} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM global_setting WHERE key=?`, key); err != nil {
			return err
		}
	}
	for _, item := range []struct {
		key   string
		value string
	}{
		{DiskNoticeUnitKey, notice.Unit},
		{DiskNoticeValueKey, notice.ValueString()},
		{DiskRefusalUnitKey, refusal.Unit},
		{DiskRefusalValueKey, refusal.ValueString()},
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, item.key, item.value, timestamp()); err != nil {
			return err
		}
	}
	return nil
}

// storedDiskThreshold reads one threshold from its unit and value keys,
// falling back to fallback when either key is missing or its value does not
// parse or validate. It mirrors what diskSettingsQuery did while the global
// pair was stored: a corrupt or half-written threshold never reaches the
// migration as a customized level.
func storedDiskThreshold(ctx context.Context, tx *sql.Tx, unitKey, valueKey string, fallback freespace.Threshold) (freespace.Threshold, bool, error) {
	unit, hasUnit, err := diskSettingText(ctx, tx, unitKey)
	if err != nil {
		return freespace.Threshold{}, false, err
	}
	valueText, hasValue, err := diskSettingText(ctx, tx, valueKey)
	if err != nil {
		return freespace.Threshold{}, false, err
	}
	if !hasUnit || !hasValue {
		return fallback, false, nil
	}
	value, err := strconv.ParseFloat(valueText, 64)
	if err != nil {
		return fallback, false, nil
	}
	t := freespace.Threshold{Unit: unit, Value: value}
	if !t.Valid() {
		return fallback, false, nil
	}
	return t, true, nil
}

// migrateFixedDiskDefaults stops the global disk thresholds from being
// configurable. The stored global pair (the disk.notice_*/disk.refusal_* keys
// migration 203 wrote, or the four legacy scalar keys it mapped) is either
// exactly the built-in defaults, in which case there is nothing to keep, or a
// customized pair, which keeps its meaning by becoming an override on every
// machine volume the server has a reading for that has no override yet. The
// keys are deleted either way, and a pair that is invalid (which the reads
// already treated as the defaults) is dropped, not carried into overrides.
func migrateFixedDiskDefaults(ctx context.Context, tx *sql.Tx) error {
	notice, noticeStored, err := storedDiskThreshold(ctx, tx, DiskNoticeUnitKey, DiskNoticeValueKey, freespace.DefaultNoticeThreshold())
	if err != nil {
		return err
	}
	refusal, refusalStored, err := storedDiskThreshold(ctx, tx, DiskRefusalUnitKey, DiskRefusalValueKey, freespace.DefaultRefusalThreshold())
	if err != nil {
		return err
	}
	// Legacy keys are gone once 203 has run, but a database that reaches this
	// migration with them still keeps its customized levels: map them the way
	// 203 did before deciding anything.
	legacyNoticeCustomized, legacyRefusalCustomized := false, false
	if !noticeStored {
		if n, ok := legacyDiskInt(ctx, tx, legacyDiskNoticeUsedPercentKey, legacyMinDiskUsedPercent, legacyMaxDiskUsedPercent); ok && n != int(freespace.DefaultNoticeThreshold().Value) {
			notice = freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: float64(n)}
			legacyNoticeCustomized = true
		} else if b, ok := legacyDiskBytes(ctx, tx, legacyDiskNoticeFreeBytesKey, legacyMinDiskFreeBytes, legacyMaxDiskFreeBytes); ok && b != int64(10)<<30 {
			notice = freespace.Threshold{Unit: freespace.UnitGiBFree, Value: float64(b) / float64(freespace.GiB)}
			legacyNoticeCustomized = true
		}
	}
	if !refusalStored {
		if b, ok := legacyDiskBytes(ctx, tx, legacyDiskRefusalFreeBytesKey, legacyMinDiskFreeBytes, legacyMaxDiskFreeBytes); ok && b != int64(3)<<30 {
			refusal = freespace.Threshold{Unit: freespace.UnitGiBFree, Value: float64(b) / float64(freespace.GiB)}
			legacyRefusalCustomized = true
		} else if n, ok := legacyDiskInt(ctx, tx, legacyDiskRefusalUsedPercentKey, legacyMinDiskUsedPercent, legacyMaxDiskUsedPercent); ok && n != 95 {
			refusal = freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: float64(n)}
			legacyRefusalCustomized = true
		}
	}
	// A half-written pair (one threshold stored, the other absent) reads as the
	// defaults, so it must not become overrides either: carry a pair only when
	// both sides actually come from storage, the keys or the legacy scalars.
	customized := !diskThresholdsAreDefault(DiskSettings{Notice: notice, Refusal: refusal}) && validDiskThresholdPair(notice, refusal) &&
		(noticeStored || legacyNoticeCustomized) && (refusalStored || legacyRefusalCustomized)
	for _, key := range []string{
		DiskNoticeUnitKey, DiskNoticeValueKey, DiskRefusalUnitKey, DiskRefusalValueKey,
		legacyDiskNoticeUsedPercentKey, legacyDiskNoticeFreeBytesKey,
		legacyDiskRefusalUsedPercentKey, legacyDiskRefusalFreeBytesKey,
	} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM global_setting WHERE key=?`, key); err != nil {
			return err
		}
	}
	if !customized {
		return nil
	}
	// Every volume the server has a reading for and no override for yet: the
	// volume rows are what the server persists about known volumes, so the
	// customized pair keeps applying exactly where it applied before.
	_, err = tx.ExecContext(ctx, `INSERT INTO machine_disk_threshold(machine_id,volume,notice_unit,notice_value,refusal_unit,refusal_value,updated_at)
		SELECT v.machine_id, v.volume, ?, ?, ?, ?, ?
		FROM machine_disk_volume v
		WHERE NOT EXISTS (SELECT 1 FROM machine_disk_threshold t WHERE t.machine_id=v.machine_id AND t.volume=v.volume)`,
		notice.Unit, notice.ValueString(), refusal.Unit, refusal.ValueString(), timestamp())
	return err
}
