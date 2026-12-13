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
// disjoint categories Estimate takes (fresh input, cache reads, cache writes),
// so the estimate is the one a turn on that model gets today.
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
	rows, err := s.readDB.QueryContext(ctx, `SELECT id,model,tokens_in,tokens_out,tokens_cache_read,tokens_cache_write
		FROM usage_record
		WHERE cost_est IS NULL AND model IN (`+marks+`) AND tokens_in IS NOT NULL AND tokens_out IS NOT NULL
		ORDER BY created_at,id LIMIT ?`, args...)
	if err != nil {
		return 0, err
	}
	type fill struct {
		id   string
		cost float64
	}
	var fills []fill
	for rows.Next() {
		var id, model string
		var input, output, cacheRead, cacheWrite sql.NullInt64
		if err := rows.Scan(&id, &model, &input, &output, &cacheRead, &cacheWrite); err != nil {
			rows.Close()
			return 0, err
		}
		cost := pricing.Estimate(model, nullInt(&input), nullInt(&output), nullInt(&cacheRead), nullInt(&cacheWrite))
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
