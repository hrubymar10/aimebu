package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/pricing"
)

// UsageInsightsRanges are the ranges the Insights tab may ask for: the days counted back from now.
var UsageInsightsRanges = map[string]int{"7d": 7, "30d": 30, "90d": 90}

// UsageInsightsOptions is one Insights read: the window, the zone the days and hours are counted in, the projects the caller may see, and
// whether the caller may see the instance's own accounts (the owner or a global admin).
type UsageInsightsOptions struct {
	Range      string
	TZ         string
	ProjectIDs []string
	Accounts   bool
	Now        time.Time
}

// UsageInsightsConcurrency is how many agents worked at the same time: the median over the range's slots and the peak, for all agents and
// split between the leaders and the rest.
type UsageInsightsConcurrency struct {
	Typical     int `json:"typical"`
	Peak        int `json:"peak"`
	SlotMinutes int `json:"slot_minutes"`
	Slots       int `json:"slots"`
	ActiveSlots int `json:"active_slots"`
	Leaders     struct {
		Typical int `json:"typical"`
		Peak    int `json:"peak"`
	} `json:"leaders"`
	Workers struct {
		Typical int `json:"typical"`
		Peak    int `json:"peak"`
	} `json:"workers"`
}

// UsageInsightsSwitches counts the account switches and the stops on a provider limit. Manual is nil when nothing durable records a manual
// switch; a manual choice is only known as the latest one, never as a history.
type UsageInsightsSwitches struct {
	Automatic  int  `json:"automatic"`
	Manual     *int `json:"manual"`
	LimitStops int  `json:"limit_stops"`
}

// UsageInsightsQuotaPeak is one account's highest weekly usage percentage in the range.
type UsageInsightsQuotaPeak struct {
	Tool     string  `json:"tool"`
	Account  string  `json:"account"`
	Percent  float64 `json:"percent"`
	Observed string  `json:"observed"`
}

// UsageInsightsKPI is the tile row of the Insights tab.
type UsageInsightsKPI struct {
	Cost          *float64                   `json:"cost"`
	Tokens        *int64                     `json:"tokens"`
	CacheRead     *int64                     `json:"tokens_cache_read"`
	CacheWrite    *int64                     `json:"tokens_cache_write"`
	AgentSeconds  *float64                   `json:"agent_seconds"`
	CostCoverage  string                     `json:"cost_coverage"`
	Turns         int                        `json:"turns"`
	Responses     int                        `json:"responses"`
	AgentsAtOnce  UsageInsightsConcurrency   `json:"agents_at_once"`
	Switches      UsageInsightsSwitches      `json:"switches"`
	PeakWeekly    []UsageInsightsQuotaPeak   `json:"peak_weekly_quota"`
	Sessions      UsageInsightsSessionCounts `json:"sessions"`
	Partial       bool                       `json:"partial"`
	AccountsSeen  *int                       `json:"accounts_seen"`
	ProjectsCount int                        `json:"projects"`
}

// UsageInsightsSessionCounts is how many sessions of each metered role started in the range.
type UsageInsightsSessionCounts struct {
	Worker   int `json:"worker"`
	Reviewer int `json:"reviewer"`
}

// UsageInsightsDayModel is one day of one model: what its responses spent. A token count nobody reported is null, never 0.
type UsageInsightsDayModel struct {
	Day          string   `json:"day"`
	Model        string   `json:"model"`
	Responses    int      `json:"responses"`
	Turns        int      `json:"turns"`
	Tokens       *int64   `json:"tokens"`
	TokensIn     *int64   `json:"tokens_in"`
	TokensOut    *int64   `json:"tokens_out"`
	CacheRead    *int64   `json:"tokens_cache_read"`
	CacheWrite   *int64   `json:"tokens_cache_write"`
	Cost         *float64 `json:"cost"`
	AgentSeconds *float64 `json:"agent_seconds"`
}

// UsageInsightsModel is one model's line in the model table.
type UsageInsightsModel struct {
	Model         string   `json:"model"`
	Turns         int      `json:"turns"`
	Responses     int      `json:"responses"`
	Tokens        *int64   `json:"tokens"`
	TokensIn      *int64   `json:"tokens_in"`
	TokensOut     *int64   `json:"tokens_out"`
	CacheRead     *int64   `json:"tokens_cache_read"`
	CacheWrite    *int64   `json:"tokens_cache_write"`
	Cost          *float64 `json:"cost"`
	CostEstimated bool     `json:"cost_estimated"`
	CacheReadPart *float64 `json:"cache_read_share"`
	AgentSeconds  *float64 `json:"agent_seconds"`
}

// UsageInsightsHour is one hour of the day in the caller's zone, summed over the range.
type UsageInsightsHour struct {
	Hour         int      `json:"hour"`
	Tokens       *int64   `json:"tokens"`
	CacheRead    *int64   `json:"tokens_cache_read"`
	CacheWrite   *int64   `json:"tokens_cache_write"`
	Cost         *float64 `json:"cost"`
	Responses    int      `json:"responses"`
	Turns        int      `json:"turns"`
	AgentSeconds *float64 `json:"agent_seconds"`
}

// UsageInsightsShare is a slice of the range's cost and its share of the whole.
type UsageInsightsShare struct {
	Tokens       *int64   `json:"tokens"`
	CacheRead    *int64   `json:"tokens_cache_read"`
	CacheWrite   *int64   `json:"tokens_cache_write"`
	Cost         *float64 `json:"cost"`
	Responses    int      `json:"responses"`
	Turns        int      `json:"turns"`
	AgentSeconds *float64 `json:"agent_seconds"`
	Share        *float64 `json:"share"`
}

// UsageInsightsTimeOfDay is section 3: the cost per hour and the weekend, evening-and-night and working-hours splits.
type UsageInsightsTimeOfDay struct {
	Hours                 []UsageInsightsHour `json:"hours"`
	Weekends              UsageInsightsShare  `json:"weekends"`
	WeekdayEveningsNights UsageInsightsShare  `json:"weekday_evenings_nights"`
	WeekdayWorking        UsageInsightsShare  `json:"weekday_working"`
}

// UsageInsightsSwitchDay is one day's switches and limit stops, in the caller's zone.
type UsageInsightsSwitchDay struct {
	Day        string `json:"day"`
	Automatic  int    `json:"automatic"`
	Manual     *int   `json:"manual"`
	LimitStops int    `json:"limit_stops"`
}

// UsageInsightsGroup is one labelled line of a breakdown: a project, a room, a model.
type UsageInsightsGroup struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	ProjectID    string   `json:"project_id,omitempty"`
	Turns        int      `json:"turns"`
	Responses    int      `json:"responses"`
	Tokens       *int64   `json:"tokens"`
	CacheRead    *int64   `json:"tokens_cache_read"`
	CacheWrite   *int64   `json:"tokens_cache_write"`
	Cost         *float64 `json:"cost"`
	AgentSeconds *float64 `json:"agent_seconds"`
}

// UsageInsightsRole is one role's cost and its share of the range's cost.
type UsageInsightsRole struct {
	Role         string   `json:"role"`
	Responses    int      `json:"responses"`
	Turns        int      `json:"turns"`
	Tokens       *int64   `json:"tokens"`
	CacheRead    *int64   `json:"tokens_cache_read"`
	CacheWrite   *int64   `json:"tokens_cache_write"`
	Sessions     int      `json:"sessions"`
	Cost         *float64 `json:"cost"`
	AgentSeconds *float64 `json:"agent_seconds"`
	Share        *float64 `json:"share"`
}

// UsageInsightsSessionGroup is how many sessions one role ran on one harness.
type UsageInsightsSessionGroup struct {
	Role     string `json:"role"`
	Harness  string `json:"harness"`
	Sessions int    `json:"sessions"`
}

// UsageInsightsWorkRow is one row of the role-by-harness table: the leader sessions, the workers of that harness, and the cost of the
// role's work in it. Workers is nil on a row that is not the leader's, because only leaders hold workers.
type UsageInsightsWorkRow struct {
	Role         string   `json:"role"`
	Harness      string   `json:"harness"`
	Sessions     int      `json:"sessions"`
	Agents       int      `json:"agents"`
	Workers      *int     `json:"workers"`
	Turns        int      `json:"turns"`
	Tokens       *int64   `json:"tokens"`
	CacheRead    *int64   `json:"tokens_cache_read"`
	CacheWrite   *int64   `json:"tokens_cache_write"`
	Cost         *float64 `json:"cost"`
	AgentSeconds *float64 `json:"agent_seconds"`
}

// UsageInsightsWork is section 5: the cost by project and room, by role, the sessions by role and harness, and the work table.
type UsageInsightsWork struct {
	ByProject             []UsageInsightsGroup        `json:"by_project"`
	TopRooms              []UsageInsightsGroup        `json:"top_rooms"`
	ByRole                []UsageInsightsRole         `json:"by_role"`
	SessionsByRoleHarness []UsageInsightsSessionGroup `json:"sessions_by_role_harness"`
	Table                 []UsageInsightsWorkRow      `json:"table"`

	// roleCosts is the cost of each role in each harness as the one usage pass folded it; the session pass reads it for the work table.
	// roleSums, roleTurns and roleSeconds are the same fold's tokens, turn count and agent seconds for the row.
	roleCosts   map[string]sql.NullFloat64
	roleSums    map[string]*insightsSums
	roleTurns   map[string]int
	roleSeconds map[string]*float64
}

// UsageInsightsQuotaWindow is one five-hour window of one account: the highest session usage seen in it, and the account's weekly reading
// at that time.
type UsageInsightsQuotaWindow struct {
	Tool          string   `json:"tool"`
	Account       string   `json:"account"`
	Start         string   `json:"start"`
	End           string   `json:"end"`
	SessionPeak   *float64 `json:"session_peak"`
	WeeklyPeak    *float64 `json:"weekly_peak"`
	OverNinetyPct bool     `json:"over_ninety_percent"`
}

// UsageInsightsQuota is section 6: the five-hour windows per account, the weekly peaks and how many windows reached 90%.
type UsageInsightsQuota struct {
	Available          bool                       `json:"available"`
	Samples            int                        `json:"samples"`
	Windows            []UsageInsightsQuotaWindow `json:"windows"`
	WeeklyPeak         []UsageInsightsQuotaPeak   `json:"weekly_peak"`
	WindowsAtOrAbove90 int                        `json:"windows_at_or_above_90_percent"`
}

// UsageInsightsCodexRow is one Codex model's line. Accounts is nil: a usage record names no login.
type UsageInsightsCodexRow struct {
	Model     string   `json:"model"`
	Sessions  int      `json:"sessions"`
	Responses int      `json:"responses"`
	TokensIn  *int64   `json:"tokens_in"`
	CacheRead *int64   `json:"tokens_cache_read"`
	TokensOut *int64   `json:"tokens_out"`
	Cost      *float64 `json:"cost"`
	Accounts  []string `json:"accounts"`
}

// UsageInsightsPiRow is one pi or opencode model's line: where it runs, how much it answered, and how much of it was not measured.
type UsageInsightsPiRow struct {
	Harness                 string   `json:"harness"`
	Model                   string   `json:"model"`
	Provider                string   `json:"provider"`
	Sessions                int      `json:"sessions"`
	Responses               int      `json:"responses"`
	Tokens                  *int64   `json:"tokens"`
	ShareTurnsWithoutTokens *float64 `json:"share_turns_without_tokens"`
}

// UsageInsightsHarness is section 7: the per-harness tables.
type UsageInsightsHarness struct {
	Codex      []UsageInsightsCodexRow `json:"codex"`
	PiOpencode []UsageInsightsPiRow    `json:"pi_opencode"`
}

// UsageInsightsGap is one thing the data cannot answer, with the count that was found where there is one. A nil Count is a hole in the
// model itself, not a number of rows.
type UsageInsightsGap struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count *int64 `json:"count"`
}

// UsageInsights is the whole Insights tab of one range in one document.
type UsageInsights struct {
	Range         string                   `json:"range"`
	TZ            string                   `json:"tz"`
	Since         string                   `json:"since"`
	Until         string                   `json:"until"`
	FirstRecord   string                   `json:"first_record"`
	KPI           UsageInsightsKPI         `json:"kpi"`
	DailyByModel  []UsageInsightsDayModel  `json:"daily_by_model"`
	ByModel       []UsageInsightsModel     `json:"by_model"`
	TimeOfDay     UsageInsightsTimeOfDay   `json:"time_of_day"`
	SwitchesByDay []UsageInsightsSwitchDay `json:"switches_by_day"`
	CostByAccount []UsageInsightsGroup     `json:"cost_by_account"`
	ByWork        UsageInsightsWork        `json:"by_work"`
	Quota         UsageInsightsQuota       `json:"quota"`
	ByHarness     UsageInsightsHarness     `json:"by_harness"`
	Gaps          []UsageInsightsGap       `json:"gaps"`
}

// insightsFilter is the usage_record predicate every aggregate shares: the window, and only the projects the caller may see.
type insightsFilter struct {
	where string
	args  []any
}

func insightsPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// usageInsightsFilter builds the predicate over alias-dot-columns, so a query that joins usage_record can still reuse it.
func usageInsightsFilter(prefix string, since, until time.Time, projects []string) insightsFilter {
	f := insightsFilter{where: prefix + ".created_at>=? AND " + prefix + ".created_at<?", args: []any{since.UTC().Format(timestampLayout), until.UTC().Format(timestampLayout)}}
	if len(projects) == 0 {
		return insightsFilter{where: f.where + " AND 0=1", args: f.args}
	}
	f.where += " AND " + prefix + ".project_id IN (" + insightsPlaceholders(len(projects)) + ")"
	for _, id := range projects {
		f.args = append(f.args, id)
	}
	return f
}

// insightsFirstRecord reads the time of the earliest usage record in the projects the caller may see, whatever range
// the read asks for: it is the data's own start, the "Data since" hint beside the range buttons. The same project
// scoping as every other aggregate carries (the caller's projects; a caller with none sees nothing), and the empty
// string when there is no record to name.
func (s *Store) insightsFirstRecord(ctx context.Context, projects []string) (string, error) {
	if len(projects) == 0 {
		return "", nil
	}
	args := make([]any, 0, len(projects))
	for _, id := range projects {
		args = append(args, id)
	}
	var earliest *string
	err := s.readDB.QueryRowContext(ctx, "SELECT MIN(created_at) FROM usage_record WHERE project_id IN ("+insightsPlaceholders(len(projects))+")", args...).Scan(&earliest)
	if err != nil {
		return "", err
	}
	if earliest == nil || *earliest == "" {
		return "", nil
	}
	if _, err := time.Parse(timestampLayout, *earliest); err != nil {
		return "", nil
	}
	return *earliest, nil
}

// insightsBucket is how usage rows are grouped before Go turns them into the caller's days and hours: by UTC hour when every offset in the
// window is a whole number of hours and every change of offset falls on a whole hour, otherwise by UTC minute, which is exact for any zone.
type insightsBucket struct{ hour bool }

func (b insightsBucket) width() string {
	if b.hour {
		return "13"
	}
	return "16"
}

func (b insightsBucket) expr(column string) string {
	return "substr(" + column + ",1," + b.width() + ")"
}

// insightsBucketFor decides the coarsest grouping that is still exact for loc over the window.
func insightsBucketFor(since, until time.Time, loc *time.Location) insightsBucket {
	step := 15 * time.Minute
	start := since.Truncate(step)
	_, previous := start.In(loc).Zone()
	previousSet := false
	for at := start; !at.After(until); at = at.Add(step) {
		_, offset := at.In(loc).Zone()
		if offset%3600 != 0 {
			return insightsBucket{}
		}
		if previousSet && offset != previous {
			if at.Minute() != 0 || at.Second() != 0 {
				return insightsBucket{}
			}
		}
		previous, previousSet = offset, true
	}
	return insightsBucket{hour: true}
}

// insightsBucketTime parses a bucket key ("2006-01-02T15" or "2006-01-02T15:04") into its UTC start.
func insightsBucketTime(key string) (time.Time, bool) {
	if len(key) != 13 && len(key) != 16 {
		return time.Time{}, false
	}
	number := func(from, to int) (int, bool) {
		value, err := strconv.Atoi(key[from:to])
		return value, err == nil
	}
	year, ok1 := number(0, 4)
	month, ok2 := number(5, 7)
	day, ok3 := number(8, 10)
	hour, ok4 := number(11, 13)
	minute := 0
	ok5 := true
	if len(key) == 16 {
		minute, ok5 = number(14, 16)
	}
	if !(ok1 && ok2 && ok3 && ok4 && ok5) {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, hour, minute, 0, 0, time.UTC), true
}

// insightsSums accumulates additive figures; a token count stays unknown until a non-null one arrives.
type insightsSums struct {
	responses     int
	tokensIn      *int64
	tokensOut     *int64
	cacheRead     *int64
	cacheWrite    *int64
	cost          *float64
	costKnown     bool
	costEstimated bool
}

func (s *insightsSums) add(in, out, read, write sql.NullInt64, cost sql.NullFloat64, estimated bool, responses int) {
	s.responses += responses
	addInt := func(target **int64, value sql.NullInt64) {
		if !value.Valid {
			return
		}
		if *target == nil {
			value := value.Int64
			*target = &value
			return
		}
		**target += value.Int64
	}
	addInt(&s.tokensIn, in)
	addInt(&s.tokensOut, out)
	addInt(&s.cacheRead, read)
	addInt(&s.cacheWrite, write)
	if cost.Valid {
		value := cost.Float64
		if s.cost == nil {
			s.cost = &value
		} else {
			*s.cost += value
		}
		s.costKnown = true
		if estimated {
			s.costEstimated = true
		}
	}
}

// mergeFrom adds another set of sums into this one; the flags follow the same rules as add.
func (s *insightsSums) mergeFrom(other *insightsSums) {
	s.responses += other.responses
	addInt := func(target **int64, value *int64) {
		if value == nil {
			return
		}
		if *target == nil {
			held := *value
			*target = &held
			return
		}
		**target += *value
	}
	addInt(&s.tokensIn, other.tokensIn)
	addInt(&s.tokensOut, other.tokensOut)
	addInt(&s.cacheRead, other.cacheRead)
	addInt(&s.cacheWrite, other.cacheWrite)
	if other.cost != nil {
		value := *other.cost
		if s.cost == nil {
			s.cost = &value
		} else {
			*s.cost += value
		}
		s.costKnown = true
		if other.costEstimated {
			s.costEstimated = true
		}
	}
}

// tokens is the reported input plus output: null while neither side reported anything, else the sum with an unreported side as 0, so a
// turn that reported a real zero is a real zero and no turn at all is null.
func (s *insightsSums) tokens() *int64 {
	if s.tokensIn == nil && s.tokensOut == nil {
		return nil
	}
	total := int64(0)
	if s.tokensIn != nil {
		total += *s.tokensIn
	}
	if s.tokensOut != nil {
		total += *s.tokensOut
	}
	return &total
}

// insightsSeconds sums the durations of the turns in a group's set: nil while no turn of the set has a known duration, so a group whose
// turns all ran without an end stays null instead of claiming zero agent time.
func insightsSeconds(turns map[string]bool, seconds map[string]float64) *float64 {
	var total float64
	known := false
	for id := range turns {
		if value, ok := seconds[id]; ok {
			total += value
			known = true
		}
	}
	if !known {
		return nil
	}
	return &total
}

func usageInsightsCoverage(turns, withCost, withEstimated int) string {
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

// usageInsightsMedian is the lower middle of a sorted copy: the typical value, never an average of two middles (that would be a figure no
// slot ever had).
func usageInsightsMedian(values []int) int {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int(nil), values...)
	sort.Ints(sorted)
	return sorted[(len(sorted)-1)/2]
}

func usageInsightsShare(cost *float64, total *float64) *float64 {
	if cost == nil || total == nil || *total == 0 {
		return nil
	}
	value := *cost / *total
	return &value
}

// UsageInsights answers the Insights tab: what the caller's projects spent over the range, by day, model, hour, project, room, role and
// harness, with the switches and limit stops in the window, the instance's quota readings when the caller may see them, and the gaps the
// data leaves. Every section comes from one pass over usage_record, one over turn, one over session and one over event, so the answer costs
// the tables' rows once and nothing is read twice.
func (s *Store) UsageInsights(ctx context.Context, opts UsageInsightsOptions) (UsageInsights, error) {
	days, ok := UsageInsightsRanges[opts.Range]
	if !ok {
		return UsageInsights{}, fmt.Errorf("unknown usage insights range %q", opts.Range)
	}
	loc := time.UTC
	if opts.TZ != "" {
		loaded, err := time.LoadLocation(opts.TZ)
		if err != nil {
			return UsageInsights{}, fmt.Errorf("unknown time zone %q", opts.TZ)
		}
		loc = loaded
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	until := now.UTC()
	since := until.AddDate(0, 0, -days)
	projects := append([]string(nil), opts.ProjectIDs...)
	sort.Strings(projects)

	out := UsageInsights{
		Range: opts.Range, TZ: loc.String(),
		Since: since.Format(timestampLayout), Until: until.Format(timestampLayout),
		DailyByModel: []UsageInsightsDayModel{}, ByModel: []UsageInsightsModel{},
		SwitchesByDay: []UsageInsightsSwitchDay{}, CostByAccount: []UsageInsightsGroup{},
		Gaps: []UsageInsightsGap{},
	}
	out.KPI.PeakWeekly = []UsageInsightsQuotaPeak{}
	out.ByWork = UsageInsightsWork{ByProject: []UsageInsightsGroup{}, TopRooms: []UsageInsightsGroup{},
		ByRole: []UsageInsightsRole{}, SessionsByRoleHarness: []UsageInsightsSessionGroup{}, Table: []UsageInsightsWorkRow{}}
	out.Quota = UsageInsightsQuota{Available: opts.Accounts, Windows: []UsageInsightsQuotaWindow{}, WeeklyPeak: []UsageInsightsQuotaPeak{}}
	out.ByHarness = UsageInsightsHarness{Codex: []UsageInsightsCodexRow{}, PiOpencode: []UsageInsightsPiRow{}}
	for hour := 0; hour < 24; hour++ {
		out.TimeOfDay.Hours = append(out.TimeOfDay.Hours, UsageInsightsHour{Hour: hour})
	}
	out.KPI.Switches.Manual = nil
	if !opts.Accounts {
		out.Gaps = append(out.Gaps, UsageInsightsGap{Key: "accounts_restricted", Label: "account and quota figures are shown only to the owner and the global admins"})
	}

	filter := usageInsightsFilter("u", since, until, projects)
	first, err := s.insightsFirstRecord(ctx, projects)
	if err != nil {
		return UsageInsights{}, err
	}
	out.FirstRecord = first
	bucket := insightsBucketFor(since, until, loc)
	seconds, err := s.insightsTurnSeconds(ctx, projects, since, until)
	if err != nil {
		return UsageInsights{}, err
	}
	if err := s.insightsUsagePass(ctx, loc, bucket, filter, seconds, &out); err != nil {
		return UsageInsights{}, err
	}
	if err := s.insightsSessionPass(ctx, filter, projects, &out); err != nil {
		return UsageInsights{}, err
	}
	if err := s.insightsConcurrency(ctx, projects, since, until, &out.KPI.AgentsAtOnce); err != nil {
		return UsageInsights{}, err
	}
	if err := s.insightsSwitches(ctx, loc, projects, since, until, &out); err != nil {
		return UsageInsights{}, err
	}
	if opts.Accounts {
		if err := s.insightsQuota(ctx, since, until, &out); err != nil {
			return UsageInsights{}, err
		}
	}
	// The structural gaps name what no column carries, and the quota gap says how thin the journal's evidence is.
	out.Gaps = append(out.Gaps,
		UsageInsightsGap{Key: "responses_without_account", Label: "a usage record names no account (login), so cost per account cannot be computed", Count: nil},
		UsageInsightsGap{Key: "manual_switches_unrecorded", Label: "a manual account switch leaves no durable record; only the latest manual choice is known", Count: nil},
	)
	if out.Quota.Available {
		samples := int64(out.Quota.Samples)
		out.Gaps = append(out.Gaps, UsageInsightsGap{Key: "quota_readings_sparse", Label: "quota percentages come from switch decisions only, which keep the last 50 per tool, so a quiet week has no reading", Count: &samples})
	}
	return out, nil
}

// insightsFold is what one pass over usage_record collects: every section that reads only usage rows and the agents, rooms and roles they
// name, keyed by the finest group the query returns. The keys a section needs are folded straight into it, so a second read of the range is
// never needed for a table, a series or a count.
type insightsFold struct {
	daily           map[string]*insightsDayFold
	hours           [24]insightsSliceFold
	weekend         insightsSliceFold
	evenings        insightsSliceFold
	working         insightsSliceFold
	total           insightsSums
	models          map[string]*insightsModelFold
	projects        map[string]*insightsWorkFold
	rooms           map[string]*insightsWorkFold
	roles           map[string]*insightsRoleFold
	costs           map[string]*insightsSums
	roleTurns       map[string]map[string]bool
	agents          map[string]*insightsAgentFold
	projectTurns    map[string]map[string]bool
	roomTurns       map[string]map[string]bool
	codex           map[string]map[string]*insightsHarnessFold
	pi              map[string]*insightsHarnessFold
	turns           map[string]bool
	turnsWithCost   map[string]bool
	turnsEstimated  map[string]bool
	turnsNoTokens   map[string]bool
	modelsSeen      map[string]bool
	responsesNoCost int64
	responsesNoUse  int64
	partial         bool
}

// insightsDayFold is one day-and-model cell of the daily series: its sums and the turns whose usage fell in it.
type insightsDayFold struct {
	sums  insightsSums
	turns map[string]bool
}

// insightsSliceFold is one bucket group of the time-of-day split (an hour, the weekend, the evenings and nights, the working hours): its
// sums and the turns whose usage fell in it.
type insightsSliceFold struct {
	sums  insightsSums
	turns map[string]bool
}

// insightsModelFold is one model's line of the model table: its sums, the turns that touched it, and whether any of its cost was estimated.
type insightsModelFold struct {
	sums      insightsSums
	turns     map[string]bool
	estimated bool
}

// insightsWorkFold is one project's or room's line of the work breakdown.
type insightsWorkFold struct {
	label     string
	projectID string
	turns     int
	sums      insightsSums
}

// insightsRoleFold is one role's share of the range.
type insightsRoleFold struct {
	sums  insightsSums
	turns map[string]bool
}

// insightsHarnessFold is one row of a per-harness table: its sums and the sessions and turns behind them, counted once each however many
// group rows they appear in.
type insightsHarnessFold struct {
	sums          insightsSums
	sessions      map[string]bool
	turns         map[string]bool
	turnsNoTokens map[string]bool
}

func newInsightsHarnessFold() *insightsHarnessFold {
	return &insightsHarnessFold{sessions: map[string]bool{}, turns: map[string]bool{}, turnsNoTokens: map[string]bool{}}
}

func addNullableInt(target *sql.NullFloat64, value sql.NullFloat64) {
	if value.Valid {
		target.Float64 += value.Float64
		target.Valid = true
	}
}

// insightsAgentFold is one agent's raw share of the range, before the agent's role, tool and provider are looked up: the role and
// harness tables key on those attributes, so the groups fold per agent first and merge into them once the lookup answers.
type insightsAgentFold struct {
	sums    insightsSums
	turns   map[string]bool
	harness map[string]*insightsHarnessFold
}

// insightsAgentAttrs are the attributes the agent lookup answers for one agent id.
type insightsAgentAttrs struct {
	role     string
	tool     string
	provider string
}

// insightsMissingAgent is what a usage row of an agent id that no longer exists folds as: the defaults the join used to give it.
var insightsMissingAgent = insightsAgentAttrs{role: "no role", tool: "unknown", provider: ""}

// insightsDeletedProject and insightsDeletedRoom label a usage row whose project or room row is gone, so such a group never carries an
// empty label.
const (
	insightsDeletedProject = "deleted project"
	insightsDeletedRoom    = "deleted room"
)

// insightsLookupChunk is how many ids one lookup query carries, well under SQLite's variable limit.
const insightsLookupChunk = 400

// insightsChunked runs one lookup in chunks of at most insightsLookupChunk ids.
func insightsChunked[T any](ids []T, run func(chunk []T) error) error {
	for start := 0; start < len(ids); start += insightsLookupChunk {
		end := start + insightsLookupChunk
		if end > len(ids) {
			end = len(ids)
		}
		if err := run(ids[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// insightsLookupText reads a two-column(id, label) lookup for the ids, in chunks under SQLite's variable limit.
func (s *Store) insightsLookupText(ctx context.Context, query string, ids []string) (map[string]string, error) {
	labels := map[string]string{}
	err := insightsChunked(ids, func(chunk []string) error {
		args := make([]any, len(chunk))
		for index, id := range chunk {
			args[index] = id
		}
		rows, err := s.readDB.QueryContext(ctx, query+insightsPlaceholders(len(chunk))+`)`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, label string
			if err := rows.Scan(&id, &label); err != nil {
				return err
			}
			labels[id] = label
		}
		return rows.Err()
	})
	return labels, err
}

// insightsTurnSeconds reads the turns that overlap the window once and times each closed one: its wall-clock duration as seconds, keyed
// by turn id, for every group the usage pass folds. A turn without an end adds nothing (an open turn is never a duration), and a closed
// turn that started before the window is timed across its whole span when it ended inside it.
func (s *Store) insightsTurnSeconds(ctx context.Context, projects []string, since, until time.Time) (map[string]float64, error) {
	seconds := map[string]float64{}
	if len(projects) == 0 {
		return seconds, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT t.id,t.started_at,t.ended_at FROM turn t JOIN agent a ON a.id=t.agent_id
		WHERE a.project_id IN (`+insightsPlaceholders(len(projects))+`) AND t.started_at IS NOT NULL AND t.started_at<? AND t.ended_at IS NOT NULL AND t.ended_at>?`,
		append(insightsProjectArgs(projects), until.UTC().Format(timestampLayout), since.UTC().Format(timestampLayout))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, started, ended string
		if err := rows.Scan(&id, &started, &ended); err != nil {
			return nil, err
		}
		begin, err := time.Parse(timestampLayout, started)
		if err != nil {
			continue
		}
		finish, err := time.Parse(timestampLayout, ended)
		if err != nil || finish.Before(begin) {
			continue
		}
		seconds[id] = finish.Sub(begin).Seconds()
	}
	return seconds, rows.Err()
}

// insightsUsagePass reads usage_record once, grouped by the hour (or minute) in the caller's zone and by the raw ids the sections split
// on, and folds those groups into the KPI tiles, the daily-by-model series, the model table, the time of day split, the by-work
// breakdown, the per-harness tables and the gaps. No join runs per usage row: the few distinct agent, project and room ids of the
// window, and the turns whose session falls back to the turn's own session id, are looked up once after the scan. A turn, a response
// and a cost belong to exactly one agent, one room and one project, so the groups add up across buckets; the turn and session counts
// are kept as sets, because one turn can span two buckets.
func (s *Store) insightsUsagePass(ctx context.Context, loc *time.Location, bucket insightsBucket, filter insightsFilter, seconds map[string]float64, out *UsageInsights) error {
	fold := insightsFold{
		daily: map[string]*insightsDayFold{}, models: map[string]*insightsModelFold{},
		projects: map[string]*insightsWorkFold{}, rooms: map[string]*insightsWorkFold{}, roles: map[string]*insightsRoleFold{},
		costs: map[string]*insightsSums{}, roleTurns: map[string]map[string]bool{}, agents: map[string]*insightsAgentFold{}, codex: map[string]map[string]*insightsHarnessFold{},
		projectTurns: map[string]map[string]bool{}, roomTurns: map[string]map[string]bool{},
		pi: map[string]*insightsHarnessFold{}, turns: map[string]bool{}, turnsWithCost: map[string]bool{},
		turnsEstimated: map[string]bool{}, turnsNoTokens: map[string]bool{}, modelsSeen: map[string]bool{},
	}
	for hour := range fold.hours {
		fold.hours[hour].turns = map[string]bool{}
	}
	fold.weekend.turns = map[string]bool{}
	fold.evenings.turns = map[string]bool{}
	fold.working.turns = map[string]bool{}
	type sessionFallback struct{ agent, model, turnID string }
	var fallbacks []sessionFallback
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+bucket.expr("u.created_at")+`,
		COALESCE(u.model,''),COALESCE(u.project_id,''),COALESCE(u.room_id,''),COALESCE(u.agent_id,''),COALESCE(u.turn_id,''),COALESCE(u.session_id,''),
		COUNT(*),SUM(u.tokens_in),SUM(u.tokens_out),SUM(u.tokens_cache_read),SUM(u.tokens_cache_write),SUM(u.cost_est),
		MAX(CASE WHEN u.cost_est IS NOT NULL AND u.source='estimated' THEN 1 ELSE 0 END),MAX(COALESCE(u.partial,0)),
		COALESCE(SUM(CASE WHEN u.tokens_in IS NULL AND u.tokens_out IS NULL AND u.tokens_cache_read IS NULL AND u.tokens_cache_write IS NULL THEN 1 ELSE 0 END),0),
		COUNT(DISTINCT CASE WHEN u.tokens_in IS NULL AND u.tokens_out IS NULL AND u.tokens_cache_read IS NULL AND u.tokens_cache_write IS NULL THEN u.turn_id END),
		COALESCE(SUM(CASE WHEN u.cost_est IS NULL THEN 1 ELSE 0 END),0)
		FROM usage_record u
		WHERE `+filter.where+`
		GROUP BY 1,2,3,4,5,6,7`, filter.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, model, project, room, agent, turnID, session string
		var responses int
		var in, outInt, read, write sql.NullInt64
		var cost sql.NullFloat64
		var estimated, partial int
		var noTokens, turnsNoTokens, noCost int64
		if err := rows.Scan(&key, &model, &project, &room, &agent, &turnID, &session,
			&responses, &in, &outInt, &read, &write, &cost, &estimated, &partial, &noTokens, &turnsNoTokens, &noCost); err != nil {
			return err
		}
		at, ok := insightsBucketTime(key)
		if !ok {
			continue
		}
		local := at.In(loc)
		day := local.Format("2006-01-02")
		hour := local.Hour()
		weekday := local.Weekday()
		estimatedCost := estimated == 1
		if partial == 1 {
			fold.partial = true
		}
		fold.total.add(in, outInt, read, write, cost, estimatedCost, responses)
		dailyKey := day + "\x00" + model
		if fold.daily[dailyKey] == nil {
			fold.daily[dailyKey] = &insightsDayFold{turns: map[string]bool{}}
		}
		fold.daily[dailyKey].sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		if turnID != "" {
			fold.daily[dailyKey].turns[turnID] = true
		}
		fold.hours[hour].sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		if turnID != "" {
			fold.hours[hour].turns[turnID] = true
		}
		switch {
		case weekday == time.Saturday || weekday == time.Sunday:
			fold.weekend.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		case hour >= 19 || hour < 7:
			fold.evenings.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		default:
			fold.working.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		}
		if turnID != "" {
			switch {
			case weekday == time.Saturday || weekday == time.Sunday:
				fold.weekend.turns[turnID] = true
			case hour >= 19 || hour < 7:
				fold.evenings.turns[turnID] = true
			default:
				fold.working.turns[turnID] = true
			}
		}

		if turnID != "" {
			fold.turns[turnID] = true
			if cost.Valid {
				fold.turnsWithCost[turnID] = true
			}
			if estimatedCost {
				fold.turnsEstimated[turnID] = true
			}
			if turnsNoTokens > 0 {
				fold.turnsNoTokens[turnID] = true
			}
		}
		fold.responsesNoUse += noTokens
		fold.responsesNoCost += noCost
		fold.modelsSeen[model] = true

		modelEntry := fold.models[model]
		if modelEntry == nil {
			modelEntry = &insightsModelFold{turns: map[string]bool{}}
			fold.models[model] = modelEntry
		}
		modelEntry.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		if turnID != "" {
			modelEntry.turns[turnID] = true
		}
		if estimatedCost {
			modelEntry.estimated = true
		}

		entry := fold.projects[project]
		if entry == nil {
			entry = &insightsWorkFold{}
			fold.projects[project] = entry
		}
		entry.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		if turnID != "" {
			if fold.projectTurns[project] == nil {
				fold.projectTurns[project] = map[string]bool{}
			}
			fold.projectTurns[project][turnID] = true
		}
		roomEntry := fold.rooms[room]
		if roomEntry == nil {
			roomEntry = &insightsWorkFold{projectID: project}
			fold.rooms[room] = roomEntry
		}
		roomEntry.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		if turnID != "" {
			if fold.roomTurns[room] == nil {
				fold.roomTurns[room] = map[string]bool{}
			}
			fold.roomTurns[room][turnID] = true
		}

		// The agent's share stays raw until the lookup says which role, tool and provider it belongs to.
		agentEntry := fold.agents[agent]
		if agentEntry == nil {
			agentEntry = &insightsAgentFold{turns: map[string]bool{}, harness: map[string]*insightsHarnessFold{}}
			fold.agents[agent] = agentEntry
		}
		agentEntry.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		if turnID != "" {
			agentEntry.turns[turnID] = true
		}
		harness := agentEntry.harness[model]
		if harness == nil {
			harness = newInsightsHarnessFold()
			agentEntry.harness[model] = harness
		}
		harness.sums.add(in, outInt, read, write, cost, estimatedCost, responses)
		if session != "" {
			harness.sessions[session] = true
		} else if turnID != "" {
			fallbacks = append(fallbacks, sessionFallback{agent: agent, model: model, turnID: turnID})
		}
		if turnID != "" {
			harness.turns[turnID] = true
			if turnsNoTokens > 0 {
				harness.turnsNoTokens[turnID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	// Agent attributes, one lookup for the distinct agents of the window.
	var agentIDs []string
	for id := range fold.agents {
		if id != "" {
			agentIDs = append(agentIDs, id)
		}
	}
	sort.Strings(agentIDs)
	agentAttrs := map[string]insightsAgentAttrs{}
	err = insightsChunked(agentIDs, func(chunk []string) error {
		args := make([]any, len(chunk))
		for index, id := range chunk {
			args[index] = id
		}
		found, err := s.readDB.QueryContext(ctx, `SELECT a.id,COALESCE(NULLIF(r.role_key,''),'no role'),COALESCE(NULLIF(a.tool,''),'unknown'),COALESCE(NULLIF(a.provider,''),'')
			FROM agent a LEFT JOIN role r ON r.id=a.role_id WHERE a.id IN (`+insightsPlaceholders(len(chunk))+`)`, args...)
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var id string
			var attrs insightsAgentAttrs
			if err := found.Scan(&id, &attrs.role, &attrs.tool, &attrs.provider); err != nil {
				return err
			}
			agentAttrs[id] = attrs
		}
		return found.Err()
	})
	if err != nil {
		return err
	}

	// Project and room labels, one lookup each for the distinct ids of the window.
	var projectIDs []string
	for id := range fold.projects {
		if id != "" {
			projectIDs = append(projectIDs, id)
		}
	}
	sort.Strings(projectIDs)
	projectLabels, err := s.insightsLookupText(ctx, `SELECT id,COALESCE(NULLIF(name,''),'unknown') FROM project WHERE id IN (`, projectIDs)
	if err != nil {
		return err
	}
	for id, entry := range fold.projects {
		switch {
		case id == "":
			entry.label = "unknown"
		case projectLabels[id] == "":
			entry.label = insightsDeletedProject
		default:
			entry.label = projectLabels[id]
		}
	}
	var roomIDs []string
	for id := range fold.rooms {
		if id != "" {
			roomIDs = append(roomIDs, id)
		}
	}
	sort.Strings(roomIDs)
	roomLabels, err := s.insightsLookupText(ctx, `SELECT id,COALESCE(NULLIF(title,''),'unknown') FROM room WHERE id IN (`, roomIDs)
	if err != nil {
		return err
	}
	for id, entry := range fold.rooms {
		switch {
		case id == "":
			entry.label = "unknown"
		case roomLabels[id] == "":
			entry.label = insightsDeletedRoom
		default:
			entry.label = roomLabels[id]
		}
	}

	// The sessions that fall back to the turn are looked up per turn, once.
	turnSessions := map[string]string{}
	if len(fallbacks) > 0 {
		seen := map[string]bool{}
		var turnIDs []string
		for _, item := range fallbacks {
			if !seen[item.turnID] {
				seen[item.turnID] = true
				turnIDs = append(turnIDs, item.turnID)
			}
		}
		sort.Strings(turnIDs)
		turnSessions, err = s.insightsLookupText(ctx, `SELECT id,COALESCE(session_id,'') FROM turn WHERE id IN (`, turnIDs)
		if err != nil {
			return err
		}
	}

	// Merge each agent's raw share into the role, cost and harness tables its attributes name.
	for id, raw := range fold.agents {
		attrs, known := agentAttrs[id]
		if !known {
			attrs = insightsMissingAgent
		}
		roleEntry := fold.roles[attrs.role]
		if roleEntry == nil {
			roleEntry = &insightsRoleFold{turns: map[string]bool{}}
			fold.roles[attrs.role] = roleEntry
		}
		roleEntry.sums.mergeFrom(&raw.sums)
		for turn := range raw.turns {
			roleEntry.turns[turn] = true
		}
		costKey := attrs.role + "\x00" + attrs.tool
		roleSums := fold.costs[costKey]
		if roleSums == nil {
			roleSums = &insightsSums{}
			fold.costs[costKey] = roleSums
		}
		roleSums.mergeFrom(&raw.sums)
		if fold.roleTurns[costKey] == nil {
			fold.roleTurns[costKey] = map[string]bool{}
		}
		for turn := range raw.turns {
			fold.roleTurns[costKey][turn] = true
		}
		for model, harness := range raw.harness {
			switch attrs.tool {
			case "codex":
				byProvider := fold.codex[model]
				if byProvider == nil {
					byProvider = map[string]*insightsHarnessFold{}
					fold.codex[model] = byProvider
				}
				target := byProvider[attrs.provider]
				if target == nil {
					target = newInsightsHarnessFold()
					byProvider[attrs.provider] = target
				}
				target.sums.mergeFrom(&harness.sums)
				for session := range harness.sessions {
					target.sessions[session] = true
				}
			case "pi", "opencode":
				key := attrs.tool + "\x00" + model + "\x00" + attrs.provider
				target := fold.pi[key]
				if target == nil {
					target = newInsightsHarnessFold()
					fold.pi[key] = target
				}
				target.sums.mergeFrom(&harness.sums)
				for session := range harness.sessions {
					target.sessions[session] = true
				}
				for turn := range harness.turns {
					target.turns[turn] = true
				}
				for turn := range harness.turnsNoTokens {
					target.turnsNoTokens[turn] = true
				}
			}
		}
	}
	for _, item := range fallbacks {
		session := turnSessions[item.turnID]
		if session == "" {
			continue
		}
		attrs, known := agentAttrs[item.agent]
		if !known {
			attrs = insightsMissingAgent
		}
		switch attrs.tool {
		case "codex":
			if target := fold.codex[item.model][attrs.provider]; target != nil {
				target.sessions[session] = true
			}
		case "pi", "opencode":
			if target := fold.pi[attrs.tool+"\x00"+item.model+"\x00"+attrs.provider]; target != nil {
				target.sessions[session] = true
			}
		}
	}

	// The KPI tiles.
	out.KPI.Responses = fold.total.responses
	out.KPI.Cost = fold.total.cost
	out.KPI.Tokens = fold.total.tokens()
	out.KPI.CacheRead = fold.total.cacheRead
	out.KPI.CacheWrite = fold.total.cacheWrite
	out.KPI.AgentSeconds = insightsSeconds(fold.turns, seconds)
	out.KPI.Turns = len(fold.turns)
	out.KPI.CostCoverage = usageInsightsCoverage(out.KPI.Turns, len(fold.turnsWithCost), len(fold.turnsEstimated))
	out.KPI.Partial = fold.partial
	projectsWithUsage := 0
	for id := range fold.projects {
		if id != "" {
			projectsWithUsage++
		}
	}
	out.KPI.ProjectsCount = projectsWithUsage

	// The daily-by-model series and the time of day split.
	days := make([]string, 0, len(fold.daily))
	for key := range fold.daily {
		days = append(days, key)
	}
	sort.Strings(days)
	for _, key := range days {
		parts := strings.SplitN(key, "\x00", 2)
		cell := fold.daily[key]
		out.DailyByModel = append(out.DailyByModel, UsageInsightsDayModel{Day: parts[0], Model: parts[1], Responses: cell.sums.responses,
			Turns: len(cell.turns), Tokens: cell.sums.tokens(), TokensIn: cell.sums.tokensIn, TokensOut: cell.sums.tokensOut,
			CacheRead: cell.sums.cacheRead, CacheWrite: cell.sums.cacheWrite, Cost: cell.sums.cost,
			AgentSeconds: insightsSeconds(cell.turns, seconds)})
	}
	for hour := 0; hour < 24; hour++ {
		cell := fold.hours[hour]
		out.TimeOfDay.Hours[hour].Cost = cell.sums.cost
		out.TimeOfDay.Hours[hour].Responses = cell.sums.responses
		out.TimeOfDay.Hours[hour].Tokens = cell.sums.tokens()
		out.TimeOfDay.Hours[hour].CacheRead = cell.sums.cacheRead
		out.TimeOfDay.Hours[hour].CacheWrite = cell.sums.cacheWrite
		out.TimeOfDay.Hours[hour].Turns = len(cell.turns)
		out.TimeOfDay.Hours[hour].AgentSeconds = insightsSeconds(cell.turns, seconds)
	}
	split := func(cell insightsSliceFold, share *float64) UsageInsightsShare {
		return UsageInsightsShare{Cost: cell.sums.cost, Responses: cell.sums.responses, Tokens: cell.sums.tokens(),
			CacheRead: cell.sums.cacheRead, CacheWrite: cell.sums.cacheWrite, Turns: len(cell.turns),
			AgentSeconds: insightsSeconds(cell.turns, seconds), Share: share}
	}
	out.TimeOfDay.Weekends = split(fold.weekend, usageInsightsShare(fold.weekend.sums.cost, fold.total.cost))
	out.TimeOfDay.WeekdayEveningsNights = split(fold.evenings, usageInsightsShare(fold.evenings.sums.cost, fold.total.cost))
	out.TimeOfDay.WeekdayWorking = split(fold.working, usageInsightsShare(fold.working.sums.cost, fold.total.cost))

	// The model table.
	for model, entry := range fold.models {
		row := UsageInsightsModel{Model: model, Turns: len(entry.turns), Responses: entry.sums.responses, Tokens: entry.sums.tokens(),
			TokensIn: entry.sums.tokensIn, TokensOut: entry.sums.tokensOut, CacheRead: entry.sums.cacheRead, CacheWrite: entry.sums.cacheWrite,
			Cost: entry.sums.cost, CostEstimated: entry.estimated, AgentSeconds: insightsSeconds(entry.turns, seconds)}
		if entry.sums.cacheRead != nil && entry.sums.tokensIn != nil && *entry.sums.cacheRead+*entry.sums.tokensIn > 0 {
			share := float64(*entry.sums.cacheRead) / float64(*entry.sums.cacheRead+*entry.sums.tokensIn)
			row.CacheReadPart = &share
		}
		out.ByModel = append(out.ByModel, row)
	}
	costValue := func(cost *float64) float64 {
		if cost == nil {
			return math.Inf(-1)
		}
		return *cost
	}
	sort.Slice(out.ByModel, func(i, j int) bool {
		left, right := out.ByModel[i], out.ByModel[j]
		if costValue(left.Cost) != costValue(right.Cost) {
			return costValue(left.Cost) > costValue(right.Cost)
		}
		if left.Responses != right.Responses {
			return left.Responses > right.Responses
		}
		return left.Model < right.Model
	})

	// The work breakdown: by project, by room, and by role with its share of the range's cost.
	group := func(id, label, projectID string, entry *insightsWorkFold, turns map[string]bool) UsageInsightsGroup {
		value := UsageInsightsGroup{ID: id, Label: label, ProjectID: projectID, Turns: entry.turns, Responses: entry.sums.responses,
			Tokens: entry.sums.tokens(), CacheRead: entry.sums.cacheRead, CacheWrite: entry.sums.cacheWrite,
			Cost: entry.sums.cost, AgentSeconds: insightsSeconds(turns, seconds)}
		return value
	}
	groupCost := func(value *UsageInsightsGroup) float64 {
		if value.Cost == nil {
			return 0
		}
		return *value.Cost
	}
	out.ByWork.roleCosts = map[string]sql.NullFloat64{}
	out.ByWork.roleSums = fold.costs
	out.ByWork.roleTurns = map[string]int{}
	out.ByWork.roleSeconds = map[string]*float64{}
	for key, sums := range fold.costs {
		if sums.cost != nil {
			out.ByWork.roleCosts[key] = sql.NullFloat64{Float64: *sums.cost, Valid: true}
		}
		out.ByWork.roleTurns[key] = len(fold.roleTurns[key])
		out.ByWork.roleSeconds[key] = insightsSeconds(fold.roleTurns[key], seconds)
	}
	for id, entry := range fold.projects {
		entry.turns = len(fold.projectTurns[id])
		out.ByWork.ByProject = append(out.ByWork.ByProject, group(id, entry.label, "", entry, fold.projectTurns[id]))
	}
	sort.Slice(out.ByWork.ByProject, func(i, j int) bool {
		if groupCost(&out.ByWork.ByProject[i]) != groupCost(&out.ByWork.ByProject[j]) {
			return groupCost(&out.ByWork.ByProject[i]) > groupCost(&out.ByWork.ByProject[j])
		}
		if out.ByWork.ByProject[i].Responses != out.ByWork.ByProject[j].Responses {
			return out.ByWork.ByProject[i].Responses > out.ByWork.ByProject[j].Responses
		}
		return out.ByWork.ByProject[i].Label < out.ByWork.ByProject[j].Label
	})
	for id, entry := range fold.rooms {
		entry.turns = len(fold.roomTurns[id])
		out.ByWork.TopRooms = append(out.ByWork.TopRooms, group(id, entry.label, entry.projectID, entry, fold.roomTurns[id]))
	}
	sort.Slice(out.ByWork.TopRooms, func(i, j int) bool {
		if groupCost(&out.ByWork.TopRooms[i]) != groupCost(&out.ByWork.TopRooms[j]) {
			return groupCost(&out.ByWork.TopRooms[i]) > groupCost(&out.ByWork.TopRooms[j])
		}
		if out.ByWork.TopRooms[i].Responses != out.ByWork.TopRooms[j].Responses {
			return out.ByWork.TopRooms[i].Responses > out.ByWork.TopRooms[j].Responses
		}
		return out.ByWork.TopRooms[i].Label < out.ByWork.TopRooms[j].Label
	})
	if len(out.ByWork.TopRooms) > 10 {
		out.ByWork.TopRooms = out.ByWork.TopRooms[:10]
	}
	for role, entry := range fold.roles {
		row := UsageInsightsRole{Role: role, Responses: entry.sums.responses, Turns: len(entry.turns), Tokens: entry.sums.tokens(),
			CacheRead: entry.sums.cacheRead, CacheWrite: entry.sums.cacheWrite, AgentSeconds: insightsSeconds(entry.turns, seconds)}
		if entry.sums.cost != nil {
			cost := *entry.sums.cost
			row.Cost = &cost
		}
		row.Share = usageInsightsShare(row.Cost, fold.total.cost)
		out.ByWork.ByRole = append(out.ByWork.ByRole, row)
	}
	sort.Slice(out.ByWork.ByRole, func(i, j int) bool {
		left, right := out.ByWork.ByRole[i], out.ByWork.ByRole[j]
		if (left.Cost == nil) != (right.Cost == nil) {
			return right.Cost == nil
		}
		if left.Cost != nil && *left.Cost != *right.Cost {
			return *left.Cost > *right.Cost
		}
		if left.Responses != right.Responses {
			return left.Responses > right.Responses
		}
		return left.Role < right.Role
	})

	// The per-harness tables. The codex table folds the codex rows by model, the pi and opencode table keeps the provider.
	for model, byProvider := range fold.codex {
		row := UsageInsightsCodexRow{Model: model}
		var cost sql.NullFloat64
		for _, harness := range byProvider {
			row.Sessions += len(harness.sessions)
			row.Responses += harness.sums.responses
			if harness.sums.cost != nil {
				addNullableInt(&cost, sql.NullFloat64{Float64: *harness.sums.cost, Valid: true})
			}
			if harness.sums.tokensIn != nil {
				value := *harness.sums.tokensIn
				if row.TokensIn == nil {
					row.TokensIn = &value
				} else {
					*row.TokensIn += value
				}
			}
			if harness.sums.cacheRead != nil {
				value := *harness.sums.cacheRead
				if row.CacheRead == nil {
					row.CacheRead = &value
				} else {
					*row.CacheRead += value
				}
			}
			if harness.sums.tokensOut != nil {
				value := *harness.sums.tokensOut
				if row.TokensOut == nil {
					row.TokensOut = &value
				} else {
					*row.TokensOut += value
				}
			}
		}
		if cost.Valid {
			value := cost.Float64
			row.Cost = &value
		}
		out.ByHarness.Codex = append(out.ByHarness.Codex, row)
	}
	sort.Slice(out.ByHarness.Codex, func(i, j int) bool {
		left, right := out.ByHarness.Codex[i], out.ByHarness.Codex[j]
		leftCost, rightCost := costValue(left.Cost), costValue(right.Cost)
		if leftCost != rightCost {
			return leftCost > rightCost
		}
		if left.Sessions != right.Sessions {
			return left.Sessions > right.Sessions
		}
		return left.Model < right.Model
	})
	piKeys := make([]string, 0, len(fold.pi))
	for key := range fold.pi {
		piKeys = append(piKeys, key)
	}
	sort.Strings(piKeys)
	for _, key := range piKeys {
		parts := strings.SplitN(key, "\x00", 3)
		harness := fold.pi[key]
		row := UsageInsightsPiRow{Harness: parts[0], Model: parts[1], Provider: parts[2],
			Sessions: len(harness.sessions), Responses: harness.sums.responses}
		if harness.sums.tokensIn != nil || harness.sums.tokensOut != nil || harness.sums.cacheRead != nil || harness.sums.cacheWrite != nil {
			total := int64(0)
			for _, value := range []*int64{harness.sums.tokensIn, harness.sums.tokensOut, harness.sums.cacheRead, harness.sums.cacheWrite} {
				if value != nil {
					total += *value
				}
			}
			row.Tokens = &total
		}
		if len(harness.turns) > 0 {
			share := float64(len(harness.turnsNoTokens)) / float64(len(harness.turns))
			row.ShareTurnsWithoutTokens = &share
		}
		out.ByHarness.PiOpencode = append(out.ByHarness.PiOpencode, row)
	}
	sort.Slice(out.ByHarness.PiOpencode, func(i, j int) bool {
		left, right := out.ByHarness.PiOpencode[i], out.ByHarness.PiOpencode[j]
		if left.Responses != right.Responses {
			return left.Responses > right.Responses
		}
		if left.Harness != right.Harness {
			return left.Harness < right.Harness
		}
		return left.Model < right.Model
	})

	// The gaps: what the range could not say. The counters ride the same pass.
	// Count distinct turns: one turn can land in several bucket, model or
	// session groups, and each group reports it again.
	if turnsNoToken := int64(len(fold.turnsNoTokens)); turnsNoToken > 0 {
		count := turnsNoToken
		out.Gaps = append(out.Gaps, UsageInsightsGap{Key: "turns_without_tokens", Label: "turns that reported no token counts", Count: &count})
	}
	if fold.responsesNoUse > 0 {
		count := fold.responsesNoUse
		out.Gaps = append(out.Gaps, UsageInsightsGap{Key: "responses_without_tokens", Label: "responses that reported no token counts", Count: &count})
	}
	if fold.responsesNoCost > 0 {
		count := fold.responsesNoCost
		out.Gaps = append(out.Gaps, UsageInsightsGap{Key: "responses_without_cost", Label: "responses whose cost is unknown", Count: &count})
	}
	unpriced := int64(0)
	zero := int64(0)
	for model := range fold.modelsSeen {
		if model == "" || pricing.Estimate(model, &zero, &zero, nil, nil) == nil {
			unpriced++
		}
	}
	if unpriced > 0 {
		count := unpriced
		out.Gaps = append(out.Gaps, UsageInsightsGap{Key: "models_without_price", Label: "models without a price in the price list", Count: &count})
	}
	return nil
}

// insightsSessionPass reads the sessions that started in the window once: the sessions by role and harness and the work table are its
// rows, the worker and reviewer counts are its sums, and the workers a leader row reports come from the agents of the caller's projects.
func (s *Store) insightsSessionPass(ctx context.Context, filter insightsFilter, projects []string, out *UsageInsights) error {
	if len(projects) == 0 {
		return nil
	}
	args := append([]any{filter.args[0], filter.args[1]}, insightsProjectArgs(projects)...)
	type roleHarness struct{ role, harness string }
	type sessionGroup struct{ sessions, agents int }
	groups := map[roleHarness]*sessionGroup{}
	order := []roleHarness{}
	rows, err := s.readDB.QueryContext(ctx, `SELECT COALESCE(NULLIF(r.role_key,''),'no role'),COALESCE(NULLIF(a.tool,''),'unknown'),COUNT(*),COUNT(DISTINCT a.id)
		FROM session s JOIN agent a ON a.id=s.agent_id LEFT JOIN role r ON r.id=a.role_id
		WHERE s.started_at>=? AND s.started_at<? AND a.project_id IN (`+insightsPlaceholders(len(projects))+`)
		GROUP BY 1,2 ORDER BY 1,3 DESC, 2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key roleHarness
		var entry sessionGroup
		if err := rows.Scan(&key.role, &key.harness, &entry.sessions, &entry.agents); err != nil {
			return err
		}
		groups[key] = &entry
		order = append(order, key)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	workers := map[string]int{}
	workerRows, err := s.readDB.QueryContext(ctx, `SELECT COALESCE(NULLIF(a.tool,''),'unknown'),COUNT(*) FROM agent a LEFT JOIN role r ON r.id=a.role_id
		WHERE a.project_id IN (`+insightsPlaceholders(len(projects))+`) AND COALESCE(NULLIF(r.role_key,''),'')='worker' GROUP BY 1`, insightsProjectArgs(projects)...)
	if err != nil {
		return err
	}
	for workerRows.Next() {
		var harness string
		var count int
		if err := workerRows.Scan(&harness, &count); err != nil {
			workerRows.Close()
			return err
		}
		workers[harness] = count
	}
	if err := workerRows.Err(); err != nil {
		workerRows.Close()
		return err
	}
	workerRows.Close()
	for _, key := range order {
		entry := groups[key]
		out.ByWork.SessionsByRoleHarness = append(out.ByWork.SessionsByRoleHarness, UsageInsightsSessionGroup{Role: key.role, Harness: key.harness, Sessions: entry.sessions})
		row := UsageInsightsWorkRow{Role: key.role, Harness: key.harness, Sessions: entry.sessions, Agents: entry.agents}
		foldKey := key.role + "\x00" + key.harness
		if cost, ok := out.ByWork.roleCosts[foldKey]; ok && cost.Valid {
			value := cost.Float64
			row.Cost = &value
		}
		if sums := out.ByWork.roleSums[foldKey]; sums != nil {
			row.Tokens = sums.tokens()
			row.CacheRead = sums.cacheRead
			row.CacheWrite = sums.cacheWrite
		}
		row.Turns = out.ByWork.roleTurns[foldKey]
		row.AgentSeconds = out.ByWork.roleSeconds[foldKey]
		if key.role == "leader" {
			count := workers[key.harness]
			row.Workers = &count
		}
		out.ByWork.Table = append(out.ByWork.Table, row)
	}
	roleSessions := map[string]int{}
	for _, group := range out.ByWork.SessionsByRoleHarness {
		roleSessions[group.Role] += group.Sessions
		switch group.Role {
		case "worker":
			out.KPI.Sessions.Worker += group.Sessions
		case "reviewer":
			out.KPI.Sessions.Reviewer += group.Sessions
		}
	}
	for i := range out.ByWork.ByRole {
		out.ByWork.ByRole[i].Sessions = roleSessions[out.ByWork.ByRole[i].Role]
	}
	return nil
}

func insightsProjectArgs(projects []string) []any {
	args := make([]any, 0, len(projects))
	for _, id := range projects {
		args = append(args, id)
	}
	return args
}

// insightsConcurrency counts, for each ten-minute slot of the window, how many distinct agents had a turn running in it, and reports the
// median and the peak of those slot counts, split between the leaders and the rest.
func (s *Store) insightsConcurrency(ctx context.Context, projects []string, since, until time.Time, out *UsageInsightsConcurrency) error {
	const slot = 10 * time.Minute
	out.SlotMinutes = int(slot / time.Minute)
	out.Slots = int(until.Sub(since) / slot)
	if out.Slots <= 0 {
		return nil
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT t.id,t.agent_id,t.started_at,t.ended_at,COALESCE(NULLIF(r.role_key,''),'no role')
		FROM turn t JOIN agent a ON a.id=t.agent_id LEFT JOIN role r ON r.id=a.role_id
		WHERE a.project_id IN (`+insightsPlaceholders(len(projects))+`) AND t.started_at IS NOT NULL AND t.started_at<? AND COALESCE(t.ended_at,?)>?`,
		append(insightsProjectArgs(projects), until.UTC().Format(timestampLayout), until.UTC().Format(timestampLayout), since.UTC().Format(timestampLayout))...)
	if err != nil {
		return err
	}
	// Closed again after the scan loop so the open-turn lookup can use the connection; the defer covers the early returns.
	defer rows.Close()
	type turnRun struct {
		id, agentID, role string
		start, end        time.Time
		open              bool
	}
	var runs []turnRun
	for rows.Next() {
		var run turnRun
		var started string
		var ended sql.NullString
		if err := rows.Scan(&run.id, &run.agentID, &started, &ended, &run.role); err != nil {
			return err
		}
		start, err := time.Parse(timestampLayout, started)
		if err != nil {
			continue
		}
		run.start = start
		run.end = until
		if ended.Valid && ended.String != "" {
			if parsed, err := time.Parse(timestampLayout, ended.String); err == nil {
				run.end = parsed
			}
		} else {
			run.open = true
		}
		if run.end.Before(run.start) {
			run.end = run.start
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	// An open turn (ended_at NULL, an orphaned or still-running one) is capped at its last usage record, the latest evidence it was
	// alive, instead of running to the end of the range; a turn that never reported a usage record ends at the end of the slot
	// containing its start, so a turn that never closed cannot inflate the median and the peak across the whole window.
	openEnds := map[string]time.Time{}
	openIDs := make([]string, 0, len(runs))
	for _, run := range runs {
		if run.open {
			openIDs = append(openIDs, run.id)
		}
	}
	sort.Strings(openIDs)
	err = insightsChunked(openIDs, func(chunk []string) error {
		args := make([]any, len(chunk))
		for index, id := range chunk {
			args[index] = id
		}
		found, err := s.readDB.QueryContext(ctx, `SELECT turn_id,MAX(created_at) FROM usage_record WHERE turn_id IN (`+insightsPlaceholders(len(chunk))+`) GROUP BY turn_id`, args...)
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var id, created string
			if err := found.Scan(&id, &created); err != nil {
				return err
			}
			if at, err := time.Parse(timestampLayout, created); err == nil {
				openEnds[id] = at
			}
		}
		return found.Err()
	})
	if err != nil {
		return err
	}

	type slotAgents struct{ all, leaders map[string]bool }
	slots := make([]slotAgents, out.Slots)
	for i := range slots {
		slots[i] = slotAgents{all: map[string]bool{}, leaders: map[string]bool{}}
	}
	for _, run := range runs {
		end := run.end
		if run.open {
			if at, ok := openEnds[run.id]; ok && at.After(run.start) {
				end = at
			} else if run.start.Before(since) {
				// No usage record and it began before the range: nothing places it inside the range.
				continue
			} else {
				// No usage record: the turn ends at the end of the slot containing its start, relative to the range, so an unaligned
				// start still counts in exactly one slot; a start before the range ends before slot 0 and counts nowhere.
				startSlot := int(run.start.Sub(since) / slot)
				end = since.Add(time.Duration(startSlot+1) * slot)
			}
		}
		first := int(run.start.Sub(since) / slot)
		last := int((end.Add(-time.Nanosecond)).Sub(since) / slot)
		if first < 0 {
			first = 0
		}
		if last >= out.Slots {
			last = out.Slots - 1
		}
		for index := first; index <= last && index < out.Slots; index++ {
			if index < 0 {
				continue
			}
			slots[index].all[run.agentID] = true
			if run.role == "leader" {
				slots[index].leaders[run.agentID] = true
			}
		}
	}
	// Only the slots somebody worked in say what "typical" is; a range that is mostly idle would otherwise report zero.
	alls := make([]int, 0, len(slots))
	leaders := make([]int, 0, len(slots))
	workers := make([]int, 0, len(slots))
	for _, slot := range slots {
		if len(slot.all) == 0 {
			continue
		}
		out.ActiveSlots++
		alls = append(alls, len(slot.all))
		leaders = append(leaders, len(slot.leaders))
		workers = append(workers, len(slot.all)-len(slot.leaders))
	}
	out.Typical = usageInsightsMedian(alls)
	out.Leaders.Typical = usageInsightsMedian(leaders)
	out.Workers.Typical = usageInsightsMedian(workers)
	for _, value := range alls {
		if value > out.Peak {
			out.Peak = value
		}
	}
	for _, value := range leaders {
		if value > out.Leaders.Peak {
			out.Leaders.Peak = value
		}
	}
	for _, value := range workers {
		if value > out.Workers.Peak {
			out.Workers.Peak = value
		}
	}
	return nil
}

// insightsSwitches counts the automatic switches (the quota switcher's own events, which name no project) and the limit stops (the provider
// limit events of the caller's projects) per day in the caller's zone. A manual switch leaves no durable record: Manual stays nil.
func (s *Store) insightsSwitches(ctx context.Context, loc *time.Location, projects []string, since, until time.Time, out *UsageInsights) error {
	byDay := map[string]*UsageInsightsSwitchDay{}
	day := func(at time.Time) *UsageInsightsSwitchDay {
		key := at.In(loc).Format("2006-01-02")
		if byDay[key] == nil {
			byDay[key] = &UsageInsightsSwitchDay{Day: key}
		}
		return byDay[key]
	}
	if out.Quota.Available {
		rows, err := s.readDB.QueryContext(ctx, `SELECT e.created_at FROM event e WHERE e.kind='quota_switch' AND e.created_at>=? AND e.created_at<?`, since.UTC().Format(timestampLayout), until.UTC().Format(timestampLayout))
		if err != nil {
			return err
		}
		for rows.Next() {
			var created string
			if err := rows.Scan(&created); err != nil {
				rows.Close()
				return err
			}
			if at, err := time.Parse(timestampLayout, created); err == nil {
				day(at).Automatic++
				out.KPI.Switches.Automatic++
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.created_at FROM event e WHERE e.kind='provider_limit_detected' AND e.created_at>=? AND e.created_at<?
		AND e.project_id IN (`+insightsPlaceholders(len(projects))+`)`,
		append([]any{since.UTC().Format(timestampLayout), until.UTC().Format(timestampLayout)}, insightsProjectArgs(projects)...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var created string
		if err := rows.Scan(&created); err != nil {
			return err
		}
		if at, err := time.Parse(timestampLayout, created); err == nil {
			day(at).LimitStops++
			out.KPI.Switches.LimitStops++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	days := make([]string, 0, len(byDay))
	for key := range byDay {
		days = append(days, key)
	}
	sort.Strings(days)
	for _, key := range days {
		out.SwitchesByDay = append(out.SwitchesByDay, *byDay[key])
	}
	return nil
}

// insightsQuota reads the quota switcher's decision journal: every recorded change carries each account's session and weekly usage, which is
// the only durable record of a quota reading. The five-hour windows are fixed windows of the epoch, the shape providers report.
func (s *Store) insightsQuota(ctx context.Context, since, until time.Time, out *UsageInsights) error {
	rows, err := s.readDB.QueryContext(ctx, `SELECT tool,at,decision_json FROM quota_switcher_decision ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type accountKey struct{ tool, account string }
	type windowKey struct {
		accountKey
		start time.Time
	}
	type reading struct {
		session, weekly *float64
		// weeklyAt is when the weekly peak was sampled, not when the range ended.
		weeklyAt time.Time
	}
	windows := map[windowKey]*reading{}
	weekly := map[accountKey]*reading{}
	for rows.Next() {
		var tool, at, document string
		if err := rows.Scan(&tool, &at, &document); err != nil {
			return err
		}
		var decision struct {
			At       time.Time `json:"at"`
			Tool     string    `json:"tool"`
			Action   string    `json:"action"`
			Profiles map[string]struct {
				Status  string   `json:"status"`
				Session *float64 `json:"session"`
				Weekly  *float64 `json:"weekly"`
			} `json:"profiles"`
		}
		if json.Unmarshal([]byte(document), &decision) != nil {
			continue
		}
		sampledAt := decision.At
		if sampledAt.IsZero() {
			parsed, err := time.Parse(time.RFC3339Nano, at)
			if err != nil {
				continue
			}
			sampledAt = parsed
		}
		if sampledAt.Before(since) || !sampledAt.Before(until) {
			continue
		}
		if decision.Tool != "" {
			tool = decision.Tool
		}
		seen := 0
		for account, view := range decision.Profiles {
			if view.Session == nil && view.Weekly == nil {
				continue
			}
			seen++
			key := accountKey{tool, account}
			// Windows sit on the Unix epoch, not on Go's zero time (a 3 h offset).
			start := time.Unix(sampledAt.Unix()-sampledAt.Unix()%int64(5*time.Hour/time.Second), 0).UTC()
			wk := windowKey{key, start}
			if windows[wk] == nil {
				windows[wk] = &reading{}
			}
			if view.Session != nil {
				windows[wk].session = usageMax(windows[wk].session, *view.Session)
			}
			if view.Weekly != nil {
				windows[wk].weekly = usageMax(windows[wk].weekly, *view.Weekly)
				if weekly[key] == nil {
					weekly[key] = &reading{}
				}
				if weekly[key].weekly == nil || *view.Weekly > *weekly[key].weekly {
					weekly[key].weekly = view.Weekly
					weekly[key].weeklyAt = sampledAt
				}
			}
		}
		if seen > 0 {
			out.Quota.Samples++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	keys := make([]windowKey, 0, len(windows))
	for key := range windows {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if !keys[i].start.Equal(keys[j].start) {
			return keys[i].start.Before(keys[j].start)
		}
		if keys[i].tool != keys[j].tool {
			return keys[i].tool < keys[j].tool
		}
		return keys[i].account < keys[j].account
	})
	for _, key := range keys {
		value := windows[key]
		window := UsageInsightsQuotaWindow{Tool: key.tool, Account: key.account,
			Start: key.start.UTC().Format(timestampLayout), End: key.start.Add(5 * time.Hour).UTC().Format(timestampLayout),
			SessionPeak: value.session, WeeklyPeak: value.weekly}
		if value.session != nil && *value.session >= 90 {
			window.OverNinetyPct = true
			out.Quota.WindowsAtOrAbove90++
		}
		out.Quota.Windows = append(out.Quota.Windows, window)
	}
	accountKeys := make([]accountKey, 0, len(weekly))
	for key := range weekly {
		accountKeys = append(accountKeys, key)
	}
	sort.Slice(accountKeys, func(i, j int) bool {
		if accountKeys[i].tool != accountKeys[j].tool {
			return accountKeys[i].tool < accountKeys[j].tool
		}
		return accountKeys[i].account < accountKeys[j].account
	})
	seen := 0
	for _, key := range accountKeys {
		value := weekly[key].weekly
		if value == nil {
			continue
		}
		peak := UsageInsightsQuotaPeak{Tool: key.tool, Account: key.account, Percent: *value, Observed: weekly[key].weeklyAt.UTC().Format(timestampLayout)}
		out.Quota.WeeklyPeak = append(out.Quota.WeeklyPeak, peak)
		out.KPI.PeakWeekly = append(out.KPI.PeakWeekly, peak)
		seen++
	}
	out.KPI.AccountsSeen = &seen
	return nil
}

// usageMax returns the higher of a stored peak and a new reading.
func usageMax(peak *float64, value float64) *float64 {
	if peak != nil && *peak >= value {
		return peak
	}
	return &value
}
