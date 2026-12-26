package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// CompactionSettingRow is one saved layer. The global row supplies the cap;
// every other row supplies either a percentage or an absolute token count.
type CompactionSettingRow struct {
	Scope     string `json:"scope"`
	Key       string `json:"key"`
	Percent   int    `json:"percent,omitempty"`
	Tokens    int64  `json:"tokens,omitempty"`
	CapTokens int64  `json:"cap_tokens,omitempty"`
}

func validCompactionSetting(v CompactionSettingRow) bool {
	if v.Scope == "global" {
		return v.Key == "" && v.Percent >= 1 && v.Percent <= 100 && v.Tokens == 0 && v.CapTokens > 0
	}
	if v.Scope != "model" && v.Scope != "role" && v.Scope != "agent" || strings.TrimSpace(v.Key) != v.Key || v.Key == "" || len(v.Key) > 256 || v.CapTokens != 0 {
		return false
	}
	return (v.Percent >= 1 && v.Percent <= 100 && v.Tokens == 0) || (v.Percent == 0 && v.Tokens > 0)
}

func (s *Store) ListCompactionSettings(ctx context.Context) ([]CompactionSettingRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT scope,key,COALESCE(percent,0),COALESCE(tokens,0),COALESCE(cap_tokens,0) FROM compaction_setting ORDER BY scope,key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CompactionSettingRow
	for rows.Next() {
		var v CompactionSettingRow
		if err := rows.Scan(&v.Scope, &v.Key, &v.Percent, &v.Tokens, &v.CapTokens); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SetCompactionSetting saves or removes a layer. The global default is always
// present so the existing 80 percent and 730000 ceiling remain in force.
func (s *Store) SetCompactionSetting(ctx context.Context, v CompactionSettingRow, remove bool) error {
	if v.Scope == "global" && remove || !remove && !validCompactionSetting(v) || remove && (v.Scope != "model" && v.Scope != "role" && v.Scope != "agent" || v.Key == "") {
		return fmt.Errorf("%w: compaction setting", ErrInvalidTransition)
	}
	if remove {
		_, err := s.db.ExecContext(ctx, `DELETE FROM compaction_setting WHERE scope=? AND key=?`, v.Scope, v.Key)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO compaction_setting(scope,key,percent,tokens,cap_tokens) VALUES (?,?,?,?,?)
		ON CONFLICT(scope,key) DO UPDATE SET percent=excluded.percent,tokens=excluded.tokens,cap_tokens=excluded.cap_tokens`,
		v.Scope, v.Key, nullablePositive(int64(v.Percent)), nullablePositive(v.Tokens), nullablePositive(v.CapTokens))
	return err
}

func nullablePositive(n int64) any {
	if n > 0 {
		return n
	}
	return nil
}

// ResolvedCompactionSetting selects the most specific layer without using a
// machine's model window. The supervisor resolves the number of tokens.
func (s *Store) ResolvedCompactionSetting(ctx context.Context, agentID string) (*adapter.CompactionSetting, error) {
	var roleID, model, provider string
	if err := s.db.QueryRowContext(ctx, `SELECT role_id,model,provider FROM agent WHERE id=?`, agentID).Scan(&roleID, &model, &provider); err != nil {
		return nil, err
	}
	var global CompactionSettingRow
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(percent,0),COALESCE(cap_tokens,0) FROM compaction_setting WHERE scope='global' AND key=''`).Scan(&global.Percent, &global.CapTokens); err != nil {
		return nil, err
	}
	selected := CompactionSettingRow{Scope: "global", Percent: global.Percent}
	bare := model
	if _, tail, ok := strings.Cut(model, "/"); ok {
		bare = tail
	}
	keys := []struct{ scope, key string }{{"model", bare}}
	if strings.Contains(model, "/") && model != bare {
		keys = append(keys, struct{ scope, key string }{"model", model})
	}
	if provider != "" && bare != "" {
		exact := provider + "/" + bare
		if exact != model {
			keys = append(keys, struct{ scope, key string }{"model", exact})
		}
	}
	keys = append(keys, struct{ scope, key string }{"role", roleID}, struct{ scope, key string }{"agent", agentID})
	for _, key := range keys {
		var row CompactionSettingRow
		err := s.db.QueryRowContext(ctx, `SELECT COALESCE(percent,0),COALESCE(tokens,0) FROM compaction_setting WHERE scope=? AND key=?`, key.scope, key.key).Scan(&row.Percent, &row.Tokens)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			selected = CompactionSettingRow{Scope: key.scope, Percent: row.Percent, Tokens: row.Tokens}
		}
	}
	return &adapter.CompactionSetting{Percent: selected.Percent, Tokens: selected.Tokens, CapTokens: global.CapTokens, Source: selected.Scope}, nil
}
