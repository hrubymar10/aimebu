package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// UsageGroup is one line of a breakdown (a role or a model): what its turns spent. A figure nobody reported is nil, never 0.
type UsageGroup struct {
	Key        string   `json:"key"`
	Label      string   `json:"label"`
	Turns      int      `json:"turns"`
	Agents     int      `json:"agents,omitempty"`
	TokensIn   *int64   `json:"tokens_in,omitempty"`
	TokensOut  *int64   `json:"tokens_out,omitempty"`
	CacheRead  *int64   `json:"tokens_cache_read,omitempty"`
	CacheWrite *int64   `json:"tokens_cache_write,omitempty"`
	Cost       *float64 `json:"cost,omitempty"`
	// CostEstimated says at least one priced turn in this group used the price list.
	CostEstimated bool `json:"cost_estimated,omitempty"`
}

// UsageTotals is what a room's or a project's turns spent over a range. It sums usage_record, which holds each turn once, so a turn that wrote
// several messages is counted once; it never adds up the per-message figures. CostCoverage is "known" only if every turn's cost came
// from a harness, "estimated" if every turn has a cost and some use the price list, "partial" if some lack a cost, else "unknown".
type UsageTotals struct {
	Scope                  string       `json:"scope"`
	ScopeID                string       `json:"scope_id"`
	Range                  string       `json:"range"`
	Since                  string       `json:"since,omitempty"`
	Turns                  int          `json:"turns"`
	TurnsWithCost          int          `json:"turns_with_cost"`
	TurnsWithEstimatedCost int          `json:"turns_with_estimated_cost"`
	CostCoverage           string       `json:"cost_coverage"`
	TokensIn               *int64       `json:"tokens_in,omitempty"`
	TokensOut              *int64       `json:"tokens_out,omitempty"`
	CacheRead              *int64       `json:"tokens_cache_read,omitempty"`
	CacheWrite             *int64       `json:"tokens_cache_write,omitempty"`
	Cost                   *float64     `json:"cost,omitempty"`
	Partial                bool         `json:"partial,omitempty"`
	ByRole                 []UsageGroup `json:"by_role"`
	ByModel                []UsageGroup `json:"by_model"`
}

// UsageRecentInput is one recent window's uncached input per model: the figures the provider's per-key limit counts. A model whose rows
// reported no input is absent.
type UsageRecentInput struct {
	Minutes int          `json:"minutes"`
	Models  []UsageGroup `json:"models"`
}

// UsageInstanceTotals is what every project's turns spent over a range, with the same sums and cost coverage as one project's totals,
// plus breakdowns by project, role, model and harness, the agents that cost the most, and the recent uncached input per model.
type UsageInstanceTotals struct {
	Scope                  string             `json:"scope"`
	Range                  string             `json:"range"`
	Since                  string             `json:"since,omitempty"`
	Turns                  int                `json:"turns"`
	TurnsWithCost          int                `json:"turns_with_cost"`
	TurnsWithEstimatedCost int                `json:"turns_with_estimated_cost"`
	CostCoverage           string             `json:"cost_coverage"`
	TokensIn               *int64             `json:"tokens_in,omitempty"`
	TokensOut              *int64             `json:"tokens_out,omitempty"`
	CacheRead              *int64             `json:"tokens_cache_read,omitempty"`
	CacheWrite             *int64             `json:"tokens_cache_write,omitempty"`
	Cost                   *float64           `json:"cost,omitempty"`
	Partial                bool               `json:"partial,omitempty"`
	ByProject              []UsageGroup       `json:"by_project"`
	ByRole                 []UsageGroup       `json:"by_role"`
	ByModel                []UsageGroup       `json:"by_model"`
	ByHarness              []UsageGroup       `json:"by_harness"`
	TopAgents              []UsageGroup       `json:"top_agents"`
	RecentInput            []UsageRecentInput `json:"recent_input"`
}

// UsageRanges are the ranges a client may ask for.
var UsageRanges = map[string]bool{"today": true, "7d": true, "all": true}

// usageBounds returns the half-open time window of a range: today runs from local midnight up to the next local midnight,
// and 7d is the last 168 hours up to now. "all" has no bounds. The caller applies them as created_at>=since and created_at<until.
func usageBounds(rng string, now time.Time) (since, until string) {
	switch rng {
	case "today":
		start, end, _ := localUsageDay(now)
		return start.UTC().Format(timestampLayout), end.UTC().Format(timestampLayout)
	case "7d":
		return now.UTC().Add(-7 * 24 * time.Hour).Format(timestampLayout), now.UTC().Format(timestampLayout)
	}
	return "", ""
}

// usageScopeColumn is the usage_record column a scope is read by; both are indexed with the time.
func usageScopeColumn(scope string) (string, error) {
	switch scope {
	case "room":
		return "room_id", nil
	case "project":
		return "project_id", nil
	}
	return "", fmt.Errorf("unknown usage scope %q", scope)
}

type usageSums struct {
	in, out, read, write sql.NullInt64
	cost                 sql.NullFloat64
}

func (u usageSums) groupFields(g *UsageGroup) {
	if u.in.Valid {
		g.TokensIn = &u.in.Int64
	}
	if u.out.Valid {
		g.TokensOut = &u.out.Int64
	}
	if u.read.Valid {
		g.CacheRead = &u.read.Int64
	}
	if u.write.Valid {
		g.CacheWrite = &u.write.Int64
	}
	if u.cost.Valid {
		g.Cost = &u.cost.Float64
	}
}

// usageCoverage says how much of a range's cost is known: "known" when every turn's cost came from a harness, "estimated" when every turn
// has a cost and some use the price list, "partial" when some lack a cost, else "unknown".
func usageCoverage(turns, withCost, withEstimated int) string {
	switch {
	case turns == 0, withCost == 0:
		return "unknown"
	case withCost == turns:
		if withEstimated > 0 {
			return "estimated"
		}
		return "known"
	}
	return "partial"
}

// usageGroupOrder puts the most expensive group first; a group with no cost sorts by its tokens, then by name, so the order is stable.
// The trailing `2` is the label column.
const usageGroupOrder = ` ORDER BY COALESCE(SUM(u.cost_est),0) DESC, COALESCE(SUM(u.tokens_in),0)+COALESCE(SUM(u.tokens_cache_read),0)+COALESCE(SUM(u.tokens_cache_write),0)+COALESCE(SUM(u.tokens_out),0) DESC, 2`

// usageGroups reads one breakdown: key, label and turns first, then the agent count when withAgents, then the sums and the estimated flag.
func (s *Store) usageGroups(ctx context.Context, sqlText string, args []any, withAgents bool) ([]UsageGroup, error) {
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []UsageGroup{}
	for rows.Next() {
		var g UsageGroup
		var sums usageSums
		var estimated int
		fields := []any{&g.Key, &g.Label, &g.Turns}
		if withAgents {
			fields = append(fields, &g.Agents)
		}
		fields = append(fields, &sums.in, &sums.out, &sums.read, &sums.write, &sums.cost, &estimated)
		if err := rows.Scan(fields...); err != nil {
			return nil, err
		}
		sums.groupFields(&g)
		g.CostEstimated = estimated == 1
		list = append(list, g)
	}
	return list, rows.Err()
}

// UsageTotalsFor sums a room's or a project's usage over a range ("today", "7d" or "all").
func (s *Store) UsageTotalsFor(ctx context.Context, scope, scopeID, rng string) (UsageTotals, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return UsageTotals{}, err
	}
	column, err := usageScopeColumn(scope)
	if err != nil {
		return UsageTotals{}, err
	}
	if !UsageRanges[rng] {
		return UsageTotals{}, fmt.Errorf("unknown usage range %q", rng)
	}
	since, until := usageBounds(rng, time.Now())
	out := UsageTotals{Scope: scope, ScopeID: scopeID, Range: rng, Since: since, ByRole: []UsageGroup{}, ByModel: []UsageGroup{}}
	where, args := `u.`+column+`=?`, []any{scopeID}
	if since != "" {
		where += ` AND u.created_at>=?`
		args = append(args, since)
	}
	if until != "" {
		where += ` AND u.created_at<?`
		args = append(args, until)
	}
	var total usageSums
	var partial int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT u.turn_id),SUM(u.tokens_in),SUM(u.tokens_out),SUM(u.tokens_cache_read),SUM(u.tokens_cache_write),SUM(u.cost_est),COALESCE(MAX(u.partial),0)
		FROM usage_record u WHERE `+where, args...).Scan(&out.Turns, &total.in, &total.out, &total.read, &total.write, &total.cost, &partial); err != nil {
		return UsageTotals{}, err
	}
	var group UsageGroup
	total.groupFields(&group)
	out.TokensIn, out.TokensOut, out.CacheRead, out.CacheWrite, out.Cost, out.Partial = group.TokensIn, group.TokensOut, group.CacheRead, group.CacheWrite, group.Cost, partial == 1
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT u.turn_id) FROM usage_record u WHERE `+where+` AND u.cost_est IS NOT NULL`, args...).Scan(&out.TurnsWithCost); err != nil {
		return UsageTotals{}, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT u.turn_id) FROM usage_record u WHERE `+where+` AND u.cost_est IS NOT NULL AND u.source='estimated'`, args...).Scan(&out.TurnsWithEstimatedCost); err != nil {
		return UsageTotals{}, err
	}
	out.CostCoverage = usageCoverage(out.Turns, out.TurnsWithCost, out.TurnsWithEstimatedCost)
	if out.ByRole, err = s.usageGroups(ctx, `SELECT COALESCE(NULLIF(r.role_key,''),'no role'),COALESCE(NULLIF(r.role_key,''),'no role'),COUNT(DISTINCT u.turn_id),COUNT(DISTINCT u.agent_id),SUM(u.tokens_in),SUM(u.tokens_out),SUM(u.tokens_cache_read),SUM(u.tokens_cache_write),SUM(u.cost_est),MAX(CASE WHEN u.cost_est IS NOT NULL AND u.source='estimated' THEN 1 ELSE 0 END)
		FROM usage_record u LEFT JOIN agent a ON a.id=u.agent_id LEFT JOIN role r ON r.id=a.role_id WHERE `+where+` GROUP BY COALESCE(NULLIF(r.role_key,''),'no role')`+usageGroupOrder, args, true); err != nil {
		return UsageTotals{}, err
	}
	if out.ByModel, err = s.usageGroups(ctx, `SELECT COALESCE(u.model,''),COALESCE(NULLIF(u.model,''),'unknown'),COUNT(DISTINCT u.turn_id),SUM(u.tokens_in),SUM(u.tokens_out),SUM(u.tokens_cache_read),SUM(u.tokens_cache_write),SUM(u.cost_est),MAX(CASE WHEN u.cost_est IS NOT NULL AND u.source='estimated' THEN 1 ELSE 0 END)
		FROM usage_record u WHERE `+where+` GROUP BY COALESCE(u.model,'')`+usageGroupOrder, args, false); err != nil {
		return UsageTotals{}, err
	}
	return out, nil
}

// usageInstanceSums reads the totals' turns and sums over the given where clause ("" or " WHERE …").
func (s *Store) usageInstanceSums(ctx context.Context, where string, args []any) (turns, withCost, withEstimated, partial int, sums usageSums, err error) {
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT u.turn_id),SUM(u.tokens_in),SUM(u.tokens_out),SUM(u.tokens_cache_read),SUM(u.tokens_cache_write),SUM(u.cost_est),COALESCE(MAX(u.partial),0)
		FROM usage_record u`+where, args...).Scan(&turns, &sums.in, &sums.out, &sums.read, &sums.write, &sums.cost, &partial); err != nil {
		return
	}
	and := ` WHERE u.cost_est IS NOT NULL`
	if where != "" {
		and = where + ` AND u.cost_est IS NOT NULL`
	}
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT u.turn_id) FROM usage_record u`+and, args...).Scan(&withCost); err != nil {
		return
	}
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT u.turn_id) FROM usage_record u`+and+` AND u.source='estimated'`, args...).Scan(&withEstimated)
	return
}

// UsageInstanceTotals sums every project's usage over a range ("today", "7d" or "all") the way UsageTotalsFor sums one project's, with the
// same sums, cost coverage and partial flag. The breakdowns read the current role and harness of each agent, and the top agents are the
// twenty that cost the most (a tie sorts by tokens, then by label). The recent windows hold the uncached input per model of the last 15 and
// 60 minutes; a model whose rows reported no input is absent.
func (s *Store) UsageInstanceTotals(ctx context.Context, rng string) (UsageInstanceTotals, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return UsageInstanceTotals{}, err
	}
	if !UsageRanges[rng] {
		return UsageInstanceTotals{}, fmt.Errorf("unknown usage range %q", rng)
	}
	since, until := usageBounds(rng, time.Now())
	out := UsageInstanceTotals{Scope: "instance", Range: rng, Since: since,
		ByProject: []UsageGroup{}, ByRole: []UsageGroup{}, ByModel: []UsageGroup{}, ByHarness: []UsageGroup{}, TopAgents: []UsageGroup{}, RecentInput: []UsageRecentInput{}}
	where, args := ``, []any{}
	if since != "" {
		where, args = ` WHERE u.created_at>=?`, []any{since}
	}
	if until != "" {
		where += ` AND u.created_at<?`
		args = append(args, until)
	}
	turns, withCost, withEstimated, partial, sums, err := s.usageInstanceSums(ctx, where, args)
	if err != nil {
		return UsageInstanceTotals{}, err
	}
	var total UsageGroup
	sums.groupFields(&total)
	out.Turns, out.TurnsWithCost, out.TurnsWithEstimatedCost = turns, withCost, withEstimated
	out.TokensIn, out.TokensOut, out.CacheRead, out.CacheWrite, out.Cost, out.Partial = total.TokensIn, total.TokensOut, total.CacheRead, total.CacheWrite, total.Cost, partial == 1
	out.CostCoverage = usageCoverage(turns, withCost, withEstimated)
	const sumFields = `SUM(u.tokens_in),SUM(u.tokens_out),SUM(u.tokens_cache_read),SUM(u.tokens_cache_write),SUM(u.cost_est),MAX(CASE WHEN u.cost_est IS NOT NULL AND u.source='estimated' THEN 1 ELSE 0 END)`
	if out.ByProject, err = s.usageGroups(ctx, `SELECT u.project_id,COALESCE(NULLIF(p.name,''),'unknown'),COUNT(DISTINCT u.turn_id),`+sumFields+`
		FROM usage_record u LEFT JOIN project p ON p.id=u.project_id`+where+` GROUP BY u.project_id`+usageGroupOrder, args, false); err != nil {
		return UsageInstanceTotals{}, err
	}
	if out.ByRole, err = s.usageGroups(ctx, `SELECT COALESCE(NULLIF(r.role_key,''),'no role'),COALESCE(NULLIF(r.role_key,''),'no role'),COUNT(DISTINCT u.turn_id),COUNT(DISTINCT u.agent_id),`+sumFields+`
		FROM usage_record u LEFT JOIN agent a ON a.id=u.agent_id LEFT JOIN role r ON r.id=a.role_id`+where+` GROUP BY COALESCE(NULLIF(r.role_key,''),'no role')`+usageGroupOrder, args, true); err != nil {
		return UsageInstanceTotals{}, err
	}
	if out.ByModel, err = s.usageGroups(ctx, `SELECT COALESCE(u.model,''),COALESCE(NULLIF(u.model,''),'unknown'),COUNT(DISTINCT u.turn_id),`+sumFields+`
		FROM usage_record u`+where+` GROUP BY COALESCE(u.model,'')`+usageGroupOrder, args, false); err != nil {
		return UsageInstanceTotals{}, err
	}
	if out.ByHarness, err = s.usageGroups(ctx, `SELECT COALESCE(a.tool,''),COALESCE(NULLIF(a.tool,''),'unknown'),COUNT(DISTINCT u.turn_id),`+sumFields+`
		FROM usage_record u LEFT JOIN agent a ON a.id=u.agent_id`+where+` GROUP BY COALESCE(a.tool,'')`+usageGroupOrder, args, false); err != nil {
		return UsageInstanceTotals{}, err
	}
	if out.TopAgents, err = s.usageGroups(ctx, `SELECT u.agent_id,COALESCE(NULLIF(a.slug,''),'unknown')||'@'||COALESCE(NULLIF(p.name,''),'unknown'),COUNT(DISTINCT u.turn_id),`+sumFields+`
		FROM usage_record u LEFT JOIN agent a ON a.id=u.agent_id LEFT JOIN project p ON p.id=u.project_id`+where+` GROUP BY u.agent_id`+usageGroupOrder+` LIMIT 20`, args, false); err != nil {
		return UsageInstanceTotals{}, err
	}
	for _, minutes := range []int{15, 60} {
		since := time.Now().UTC().Add(-time.Duration(minutes) * time.Minute).Format(timestampLayout)
		models, err := s.usageGroups(ctx, `SELECT COALESCE(u.model,''),COALESCE(NULLIF(u.model,''),'unknown'),COUNT(DISTINCT u.turn_id),SUM(u.tokens_in),NULL,NULL,NULL,NULL,0
			FROM usage_record u WHERE u.created_at>=? GROUP BY COALESCE(u.model,'') HAVING SUM(u.tokens_in) IS NOT NULL ORDER BY SUM(u.tokens_in) DESC, 2`, []any{since}, false)
		if err != nil {
			return UsageInstanceTotals{}, err
		}
		out.RecentInput = append(out.RecentInput, UsageRecentInput{Minutes: minutes, Models: models})
	}
	return out, nil
}
