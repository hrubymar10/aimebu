package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// DiskSettings are the global disk-space levels: at or above the notice
// levels the owner and the affected projects are told once; at or above the
// refusal levels new spawns and run_command jobs on the volume's machine are
// refused. A volume reaches a level on its used share alone or on its free
// bytes alone.
type DiskSettings struct {
	NoticeUsedPercent  int   `json:"notice_used_percent"`
	NoticeFreeBytes    int64 `json:"notice_free_bytes"`
	RefusalUsedPercent int   `json:"refusal_used_percent"`
	RefusalFreeBytes   int64 `json:"refusal_free_bytes"`
}

const (
	DiskNoticeUsedPercentKey  = "disk.notice_used_percent"
	DiskNoticeFreeBytesKey    = "disk.notice_free_bytes"
	DiskRefusalUsedPercentKey = "disk.refusal_used_percent"
	DiskRefusalFreeBytesKey   = "disk.refusal_free_bytes"

	MinDiskUsedPercent = 1
	MaxDiskUsedPercent = 100
	MinDiskFreeBytes   = int64(1) << 20
	MaxDiskFreeBytes   = int64(1) << 50
)

// DefaultDiskSettings are the levels a fresh install and a missing or corrupt
// stored value use: notice at 85% used or 10 GiB free, refuse at 95% used or
// 3 GiB free.
func DefaultDiskSettings() DiskSettings {
	return DiskSettings{
		NoticeUsedPercent:  85,
		NoticeFreeBytes:    int64(10) << 30,
		RefusalUsedPercent: 95,
		RefusalFreeBytes:   int64(3) << 30,
	}
}

// ErrInvalidDiskSettings is returned for a level outside its range or for
// notice levels stricter than (or refusal levels looser than) the other pair.
var ErrInvalidDiskSettings = errors.New("invalid disk settings")

// ValidDiskSettings reports whether the levels are in range and the refusal
// level is not looser than the notice level.
func ValidDiskSettings(d DiskSettings) bool {
	if d.NoticeUsedPercent < MinDiskUsedPercent || d.NoticeUsedPercent > MaxDiskUsedPercent ||
		d.RefusalUsedPercent < MinDiskUsedPercent || d.RefusalUsedPercent > MaxDiskUsedPercent {
		return false
	}
	if d.NoticeFreeBytes < MinDiskFreeBytes || d.NoticeFreeBytes > MaxDiskFreeBytes ||
		d.RefusalFreeBytes < MinDiskFreeBytes || d.RefusalFreeBytes > MaxDiskFreeBytes {
		return false
	}
	if d.NoticeUsedPercent > d.RefusalUsedPercent {
		return false
	}
	if d.NoticeFreeBytes < d.RefusalFreeBytes {
		return false
	}
	return true
}

func diskSettingInt(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, key string, fallback int) (int, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM global_setting WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < MinDiskUsedPercent || n > MaxDiskUsedPercent {
		return fallback, nil
	}
	return n, nil
}

func diskSettingBytes(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, key string, fallback int64) (int64, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM global_setting WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < MinDiskFreeBytes || n > MaxDiskFreeBytes {
		return fallback, nil
	}
	return n, nil
}

// DiskSettings reads the global disk levels, falling back to the default for
// a missing or corrupt value.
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
	if d.NoticeUsedPercent, err = diskSettingInt(ctx, q, DiskNoticeUsedPercentKey, d.NoticeUsedPercent); err != nil {
		return DiskSettings{}, err
	}
	if d.NoticeFreeBytes, err = diskSettingBytes(ctx, q, DiskNoticeFreeBytesKey, d.NoticeFreeBytes); err != nil {
		return DiskSettings{}, err
	}
	if d.RefusalUsedPercent, err = diskSettingInt(ctx, q, DiskRefusalUsedPercentKey, d.RefusalUsedPercent); err != nil {
		return DiskSettings{}, err
	}
	if d.RefusalFreeBytes, err = diskSettingBytes(ctx, q, DiskRefusalFreeBytesKey, d.RefusalFreeBytes); err != nil {
		return DiskSettings{}, err
	}
	if !ValidDiskSettings(d) {
		return DefaultDiskSettings(), nil
	}
	return d, nil
}

// SetDiskSettings saves all four levels in one transaction after validating
// them.
func (s *Store) SetDiskSettings(ctx context.Context, d DiskSettings) error {
	if !ValidDiskSettings(d) {
		return fmt.Errorf("%w: used percentages must be between %d and %d, free bytes between %d and %d, and the notice level no stricter than the refusal level",
			ErrInvalidDiskSettings, MinDiskUsedPercent, MaxDiskUsedPercent, MinDiskFreeBytes, MaxDiskFreeBytes)
	}
	if err := s.checkTxReentry(ctx); err != nil {
		return err
	}
	return s.Tx(ctx, func(tx *Tx) error {
		values := []struct {
			key   string
			value string
		}{
			{DiskNoticeUsedPercentKey, strconv.Itoa(d.NoticeUsedPercent)},
			{DiskNoticeFreeBytesKey, strconv.FormatUint(uint64(d.NoticeFreeBytes), 10)},
			{DiskRefusalUsedPercentKey, strconv.Itoa(d.RefusalUsedPercent)},
			{DiskRefusalFreeBytesKey, strconv.FormatUint(uint64(d.RefusalFreeBytes), 10)},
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
