package store

import "context"

// ReachQuotaLimit records the first reached edge for a tool and profile. It
// returns false until a below-limit observation clears the marker.
func (s *Store) ReachQuotaLimit(ctx context.Context, tool, profile string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO quota_limit_notice(tool,profile,reached_at) VALUES (?,?,?)`, tool, profile, timestamp())
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed != 0, err
}

// ClearQuotaLimit re-arms a profile after a healthy below-limit observation.
func (s *Store) ClearQuotaLimit(ctx context.Context, tool, profile string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM quota_limit_notice WHERE tool=? AND profile=?`, tool, profile)
	return err
}
