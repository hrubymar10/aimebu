package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/hrubymar10/aimebu/v2/internal/freespace"
)

// DiskSettings are the global disk-space thresholds: at or above the notice
// threshold the owner and the affected projects are told once; at or above
// the refusal threshold new spawns and run_command jobs on the volume's
// machine are refused. Each threshold uses one unit, percent_used or
// gib_free.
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

func diskThresholdQuery(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, unitKey, valueKey string, fallback freespace.Threshold) (freespace.Threshold, error) {
	unit, hasUnit, err := diskSettingText(ctx, q, unitKey)
	if err != nil {
		return freespace.Threshold{}, err
	}
	valueText, hasValue, err := diskSettingText(ctx, q, valueKey)
	if err != nil {
		return freespace.Threshold{}, err
	}
	if !hasUnit || !hasValue {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(valueText, 64)
	if err != nil {
		return fallback, nil
	}
	t := freespace.Threshold{Unit: unit, Value: value}
	if !t.Valid() {
		return fallback, nil
	}
	return t, nil
}

// DiskSettings reads the global disk thresholds, falling back to the default
// for a missing or corrupt threshold, and to the defaults for both when the
// stored pair is invalid.
func (s *Store) DiskSettings(ctx context.Context) (DiskSettings, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return DiskSettings{}, err
	}
	return diskSettingsQuery(ctx, s.db)
}

func diskSettingsQuery(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (DiskSettings, error) {
	d := DefaultDiskSettings()
	var err error
	if d.Notice, err = diskThresholdQuery(ctx, q, DiskNoticeUnitKey, DiskNoticeValueKey, d.Notice); err != nil {
		return DiskSettings{}, err
	}
	if d.Refusal, err = diskThresholdQuery(ctx, q, DiskRefusalUnitKey, DiskRefusalValueKey, d.Refusal); err != nil {
		return DiskSettings{}, err
	}
	if !ValidDiskSettings(d) {
		return DefaultDiskSettings(), nil
	}
	return d, nil
}

// SetDiskSettings saves both thresholds in one transaction after validating
// them. Existing per-volume overrides are left untouched.
func (s *Store) SetDiskSettings(ctx context.Context, d DiskSettings) error {
	return s.SetDiskSettingsWithOverrides(ctx, d, nil, false)
}

// SetDiskSettingsWithOverrides saves the global default pair and, when
// replaceOverrides is true, replaces every per-volume override in the same
// transaction. Any invalid threshold pair, unknown machine or duplicate
// override rejects the whole save.
func (s *Store) SetDiskSettingsWithOverrides(ctx context.Context, d DiskSettings, overrides []DiskOverride, replaceOverrides bool) error {
	if !ValidDiskSettings(d) {
		return fmt.Errorf("%w: thresholds use percent_used (whole number 1-%d) or gib_free (positive number up to %d GiB), and a same-unit refusal threshold must be strictly stricter than the notice threshold",
			ErrInvalidDiskSettings, freespace.MaxPercentUsed, freespace.MaxGiBFree)
	}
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
		values := []struct {
			key   string
			value string
		}{
			{DiskNoticeUnitKey, d.Notice.Unit},
			{DiskNoticeValueKey, d.Notice.ValueString()},
			{DiskRefusalUnitKey, d.Refusal.Unit},
			{DiskRefusalValueKey, d.Refusal.ValueString()},
		}
		for _, item := range values {
			if _, err := tx.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)
				ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, item.key, item.value, timestamp()); err != nil {
				return err
			}
		}
		if !replaceOverrides {
			return nil
		}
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
