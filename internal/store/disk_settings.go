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
// them.
func (s *Store) SetDiskSettings(ctx context.Context, d DiskSettings) error {
	if !ValidDiskSettings(d) {
		return fmt.Errorf("%w: thresholds use percent_used (whole number 1-%d) or gib_free (positive number up to %d GiB), and a same-unit refusal threshold must be strictly stricter than the notice threshold",
			ErrInvalidDiskSettings, freespace.MaxPercentUsed, freespace.MaxGiBFree)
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
		return nil
	})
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
