package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/pricing"
)

// BackfillUsageCosts fills the cost of up to batch historical usage rows whose
// stored cost is empty, whose model the price list now prices, and whose fresh
// input and output counts were measured. The counts stored are already the
// disjoint categories EstimateAtBaseRate takes (fresh input, cache reads, cache
// writes). A Codex report carries a harness session's running totals, where
// whether one request crossed the model's long-prompt threshold is unknown, so
// the row is priced at the base rate like the live path. A row of a
// cumulative cost chain — a session whose native-session chain holds a
// cost_total (the chain previousTotalSQL follows) — is excluded in the query:
// the chain's reports are charged as differences from the remembered total, so
// the row's spend is already inside a later difference, and filling it would
// count that spend twice or break the chain's next baseline. Such rows stay
// unknown; a plain chain, where no row ever remembered a total, still fills.
//
// It never overwrites a cost: the update repeats the cost_est IS NULL guard in
// its WHERE clause. The rows are read on the read pool and written in one
// short transaction, so a caller can give it small batches with a pause
// between them and never hold the write lock. It answers the number of rows it
// filled; zero means the pass is done.
func (s *Store) BackfillUsageCosts(ctx context.Context, batch int) (int, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, err
	}
	if batch < 1 {
		batch = 100
	}
	models := pricing.Models()
	if len(models) == 0 {
		return 0, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(models)), ",")
	args := make([]any, 0, len(models)+1)
	for _, model := range models {
		args = append(args, model)
	}
	args = append(args, batch)
	// The cumulative cost chains are excluded in the query itself, so the limit lands on fillable rows: a block of skipped
	// rows cannot eat a batch and starve the plain rows behind it, and a batch of only skipped rows cannot end the pass early.
	// A chain is the session itself plus every session sharing its native_session_id (the linkage previousTotalSQL follows,
	// in both directions), and it is cumulative when any member ever remembered a cost_total; the skip is decided per batch,
	// so a report that lands mid-pass still lifts the chain out of the next batch.
	rows, err := s.readDB.QueryContext(ctx, `WITH priced AS (
		SELECT DISTINCT COALESCE(t2.session_id,u2.session_id) AS sid
		FROM usage_record u2 LEFT JOIN turn t2 ON t2.id=u2.turn_id
		WHERE u2.cost_total IS NOT NULL
	), cumulative AS (
		SELECT s2.id AS sid FROM session s1 JOIN session s2 ON s2.id=s1.id WHERE s1.id IN (SELECT sid FROM priced)
		UNION
		SELECT s2.id AS sid FROM session s1 JOIN session s2 ON s2.native_session_id=s1.native_session_id
		WHERE s1.id IN (SELECT sid FROM priced) AND s1.native_session_id IS NOT NULL
	)
	SELECT u.id,u.model,u.tokens_in,u.tokens_out,u.tokens_cache_read,u.tokens_cache_write,COALESCE(t.session_id,u.session_id)
	FROM usage_record u LEFT JOIN turn t ON t.id=u.turn_id
	WHERE u.cost_est IS NULL AND u.model IN (`+marks+`) AND u.tokens_in IS NOT NULL AND u.tokens_out IS NOT NULL
		AND COALESCE(t.session_id,u.session_id) NOT IN (SELECT sid FROM cumulative)
	ORDER BY u.created_at,u.id LIMIT ?`, args...)
	if err != nil {
		return 0, err
	}
	type fill struct {
		id   string
		cost float64
	}
	var fills []fill
	for rows.Next() {
		var id, model, session string
		var input, output, cacheRead, cacheWrite sql.NullInt64
		if err := rows.Scan(&id, &model, &input, &output, &cacheRead, &cacheWrite, &session); err != nil {
			rows.Close()
			return 0, err
		}
		cost := pricing.EstimateAtBaseRate(model, nullInt(&input), nullInt(&output), nullInt(&cacheRead), nullInt(&cacheWrite))
		if cost != nil {
			fills = append(fills, fill{id: id, cost: *cost})
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(fills) == 0 {
		return 0, nil
	}
	filled := 0
	err = s.Tx(ctx, func(tx *Tx) error {
		for _, item := range fills {
			result, err := tx.Exec(`UPDATE usage_record SET cost_est=?, source='estimated' WHERE id=? AND cost_est IS NULL`, item.cost, item.id)
			if err != nil {
				return err
			}
			if affected, _ := result.RowsAffected(); affected == 1 {
				filled++
			}
		}
		return nil
	})
	return filled, err
}

// nullInt is a measured count, or nil when the harness never reported it.
func nullInt(value *sql.NullInt64) *int64 {
	if value == nil || !value.Valid {
		return nil
	}
	copied := value.Int64
	return &copied
}
