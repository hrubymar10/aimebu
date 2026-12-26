package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/pricing"
)

// AgentUsage holds the latest measured context for the current process
// generation and the sum of reported costs over the agent's lifetime.
type AgentUsage struct {
	TokensIn         *int64   `json:"tokens_in,omitempty"`
	TokensCacheRead  *int64   `json:"tokens_cache_read,omitempty"`
	TokensCacheWrite *int64   `json:"tokens_cache_write,omitempty"`
	TokensOut        *int64   `json:"tokens_out,omitempty"`
	ContextUsed      *int64   `json:"context_used,omitempty"`
	ContextWindow    *int64   `json:"context_window,omitempty"`
	CostSoFar        *float64 `json:"cost_so_far,omitempty"`
	CostEstimated    bool     `json:"cost_estimated,omitempty"`
	// CompactionThreshold is what the memory bar divides the context in use by, with CompactionThresholdSource naming where it
	// came from: "compaction_threshold" (the harness's own configuration named the size it compacts at, carried on the latest
	// usage report), a layered setting the supervisor applied ("setting_global", "setting_model", "setting_role" or
	// "setting_agent"), "learned" (the pre-compaction context of the agent's last automatic compaction), or "model_window"
	// (the model's context window, which is not when a compaction happens). The server may mark an older supervisor's
	// report "needs_newer_supervisor" on the card, without changing the stored record. An empty source names no denominator
	// at all.
	CompactionThreshold       *int64 `json:"compaction_threshold,omitempty"`
	CompactionThresholdSource string `json:"compaction_threshold_source,omitempty"`
	// compactionConfigured is the threshold the latest usage record carries, before the fallbacks are applied, and
	// configuredSource is the source the supervisor reported with it (empty for older supervisors: "compaction_threshold").
	compactionConfigured *int64
	configuredSource     string
	// The effort snapshot of the turn the record belongs to, as the dispatch recorded it while the turn was pending (effort.go). The
	// source is never empty: turns from before the effort wiring record `unknown`. A non-null level is what the supervisor asked the
	// harness for, never proof of what the provider used.
	EffortRequested     *string `json:"effort_requested,omitempty"`
	EffortEffective     *string `json:"effort_effective,omitempty"`
	EffortSource        string  `json:"effort_source"`
	EffortProviderValue *string `json:"effort_provider_value,omitempty"`
}

// latestUsageSQL reads the newest record (by timestamp, the later insert on a tie) of the agent's current process generation. A partial record
// (a turn that ended with no report) carries no context, so it is skipped: the card shows the last complete report. The generation comes from a subquery, not a join, so the
// agent+time index also gives the order and no sort is needed (the agent's history can be long).
const latestUsageSQL = `SELECT u.tokens_in,u.tokens_out,u.tokens_cache_read,u.tokens_cache_write,u.context_used,u.context_window,u.compaction_threshold,u.compaction_threshold_source,
	t.effort_requested,t.effort_effective,t.effort_source,t.effort_provider_value
	FROM usage_record u JOIN turn t ON t.id=u.turn_id
	WHERE u.agent_id=? AND u.partial=0 AND t.generation=(SELECT generation FROM agent WHERE id=?) ORDER BY u.created_at DESC,u.rowid DESC LIMIT 1`

// baseModelSlug strips the long-context suffix a harness report may append to a model name (Claude Code reports a
// long-context variant as "<model>[1m]") so a report of the long-context variant still matches the base model's window
// wherever the store matches a report's window to a model by name. Pricing is not normalized: it prices exact model
// names, so a long-context report keeps its own row and its own price.
func baseModelSlug(model string) string {
	return strings.TrimSuffix(model, "[1m]")
}

// switchWindowBlocksKeep decides the window half of a kept switch: the agent's latest complete report says how much
// context the session carries, and the newest window any report of this agent naming the target model observed (a
// long-context report name matches its base model) says how much the new model holds. A model no report has ever named
// has no known window, and an unknown window keeps the session; a session at or over 90% of a known window takes the
// fresh path instead.
func (tx *Tx) switchWindowBlocksKeep(agentID, model string) (bool, error) {
	var used sql.NullInt64
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT u.context_used FROM usage_record u JOIN turn t ON t.id=u.turn_id
		WHERE u.agent_id=? AND u.partial=0 AND u.context_used IS NOT NULL AND t.generation=(SELECT generation FROM agent WHERE id=?)
		ORDER BY u.created_at DESC,u.rowid DESC LIMIT 1`, agentID, agentID).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT model,context_window FROM usage_record
		WHERE agent_id=? AND partial=0 AND context_window IS NOT NULL ORDER BY created_at DESC,rowid DESC LIMIT 200`, agentID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	target := baseModelSlug(model)
	for rows.Next() {
		var reported sql.NullString
		var window int64
		if err := rows.Scan(&reported, &window); err != nil {
			return false, err
		}
		if reported.Valid && baseModelSlug(reported.String) == target {
			return used.Valid && used.Int64*10 >= window*9, nil
		}
	}
	return false, rows.Err()
}

// latestUsageJoin is latestUsageSQL as a join for a query that lists agents under the alias a: the newest complete record of the
// agent's current process generation, with its context and, when the harness's configuration named one on that report, the
// compaction threshold. The agent card (AgentRoomStates) and the list_agents tool both read the record through this one
// definition, so a card and the tool cannot disagree about the context an agent is in. A row with no complete report leaves
// the usage columns NULL.
const latestUsageJoin = `LEFT JOIN usage_record u ON u.rowid=(SELECT u2.rowid FROM usage_record u2 JOIN turn ut ON ut.id=u2.turn_id
	WHERE u2.agent_id=a.id AND u2.partial=0 AND ut.generation=a.generation ORDER BY u2.created_at DESC,u2.rowid DESC LIMIT 1)`

// agentCostSQL is the agent's cost over its lifetime.
const agentCostSQL = `SELECT SUM(cost_est) FROM usage_record WHERE agent_id=?`

// compactionTrigger names how a compaction event was started: a manual request from the person's card ("manual-" source id), a
// forced pre-start compaction (a compact_session turn's "turn:compact" frame, or the Pi adapter's oversized-session
// "turn:precompact" frame), or the harness's own automatic compaction at its context limit.
func compactionTrigger(sourceID, turnID string, compactSession bool) string {
	switch {
	case strings.HasPrefix(sourceID, "manual-"):
		return "manual"
	case sourceID == turnID+":precompact", sourceID == turnID+":compact" && compactSession:
		return "forced"
	default:
		return "auto"
	}
}

// learnedCompactionPredicate selects the agent_context_compacted events that can teach the learned threshold: only
// automatic compactions. Manual requests and forced pre-start compactions carry their trigger on the event; events
// recorded before triggers existed carry none, and are automatic unless their turn also settled a requested compaction
// (agent_compact_done or agent_context_compact_result), which is what manual and harness-resolved requests record.
const learnedCompactionPredicate = `e.kind='agent_context_compacted'
	AND COALESCE(json_extract(e.payload_json,'$.trigger'),'auto') NOT IN ('manual','forced')
	AND NOT EXISTS (SELECT 1 FROM event settled_compact WHERE settled_compact.turn_id=e.turn_id
		AND settled_compact.kind IN ('agent_compact_done','agent_context_compact_result'))`

// learnedCompactionSQL reads the pre-compaction context of the most recent automatic compaction observed for the agent's
// harness and model from any agent of the project (the store records one event per compaction; its payload names the
// tokens the context held before it, formatted as the notice shows them, and the tool and model the compaction was
// observed under). A harness compacts by harness and model, not per agent, so one agent's compaction teaches every card
// on that harness and model: on a default-only install, where the configuration names no threshold, the first observed
// automatic compaction fixes every card at once. The tool and model come from the event, not from the agent row: an agent
// switch rewrites those columns in place, so a compaction observed under the old model must not count as the new model's
// learned threshold. No row, or one whose pre-count was never measured, learns nothing. Driven from agent (the project's
// agents are few) into event's (agent_id, created_at) index, so no event scan.
const learnedCompactionSQL = `SELECT json_extract(e.payload_json,'$.pre_tokens') FROM agent a JOIN event e ON e.agent_id=a.id AND ` + learnedCompactionPredicate + `
	WHERE a.project_id=? AND json_extract(e.payload_json,'$.tool')=? AND json_extract(e.payload_json,'$.model')=?
	ORDER BY e.created_at DESC,e.rowid DESC LIMIT 1`

// resolveCompactionThreshold fills the card's compaction threshold from the first source that names one: the threshold the
// latest usage record carries (the harness's configuration or the layered setting the supervisor applied), else the most
// recent automatic compaction of the agent's harness and model in the project, else the model window. A layered setting
// never invents a threshold here: the latest record has to carry the value the supervisor applied, so a harness or older
// supervisor that applied none keeps the learned and model-window fallbacks, and a setting never masks or resets the
// compaction-loop guard's evidence (progress.go reads the automatic compaction events themselves, not this bar).
func resolveCompactionThreshold(usage *AgentUsage, learned *int64) {
	usage.CompactionThreshold, usage.CompactionThresholdSource = nil, ""
	switch {
	case usage.compactionConfigured != nil:
		usage.CompactionThreshold, usage.CompactionThresholdSource = usage.compactionConfigured, usage.configuredSource
		if usage.CompactionThresholdSource == "" {
			usage.CompactionThresholdSource = "compaction_threshold"
		}
	case learned != nil && *learned > 0:
		usage.CompactionThreshold, usage.CompactionThresholdSource = learned, "learned"
	case usage.ContextWindow != nil:
		usage.CompactionThreshold, usage.CompactionThresholdSource = usage.ContextWindow, "model_window"
	}
}

// agentLearnedCompaction reads the learned threshold for an agent: its project, harness and model name the compactions to
// learn from (learnedCompactionSQL).
func (s *Store) agentLearnedCompaction(ctx context.Context, agentID string) (*int64, error) {
	var projectID, tool, model string
	if err := s.db.QueryRowContext(ctx, `SELECT project_id,tool,COALESCE(model,'') FROM agent WHERE id=?`, agentID).Scan(&projectID, &tool, &model); err != nil {
		return nil, err
	}
	var learned sql.NullString
	err := s.db.QueryRowContext(ctx, learnedCompactionSQL, projectID, tool, model).Scan(&learned)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if !learned.Valid {
		return nil, nil
	}
	return measuredTokenCount(learned.String), nil
}

func (s *Store) AgentUsage(ctx context.Context, agentID string) (*AgentUsage, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	var input, output, read, write, used, window, configured sql.NullInt64
	var effortRequested, effortEffective, effortProvider, configuredSource sql.NullString
	var effortSource sql.NullString
	err := s.db.QueryRowContext(ctx, latestUsageSQL, agentID, agentID).
		Scan(&input, &output, &read, &write, &used, &window, &configured, &configuredSource, &effortRequested, &effortEffective, &effortSource, &effortProvider)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	usage := &AgentUsage{}
	if input.Valid {
		usage.TokensIn = &input.Int64
	}
	if read.Valid {
		usage.TokensCacheRead = &read.Int64
	}
	if write.Valid {
		usage.TokensCacheWrite = &write.Int64
	}
	if output.Valid {
		usage.TokensOut = &output.Int64
	}
	if used.Valid {
		usage.ContextUsed = &used.Int64
	}
	if window.Valid {
		usage.ContextWindow = &window.Int64
	}
	if configured.Valid {
		usage.compactionConfigured = &configured.Int64
	}
	usage.configuredSource = configuredSource.String
	if effortRequested.Valid {
		usage.EffortRequested = &effortRequested.String
	}
	if effortEffective.Valid {
		usage.EffortEffective = &effortEffective.String
	}
	if effortSource.Valid {
		usage.EffortSource = effortSource.String
	}
	if effortProvider.Valid {
		usage.EffortProviderValue = &effortProvider.String
	}
	if err != sql.ErrNoRows {
		// The card's memory bar divides by the first threshold that names one: the harness's configuration, the agent's last
		// observed compaction, or the model window (resolveCompactionThreshold).
		learned, learnedErr := s.agentLearnedCompaction(ctx, agentID)
		if learnedErr != nil {
			return nil, learnedErr
		}
		resolveCompactionThreshold(usage, learned)
	}
	var cost sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, agentCostSQL, agentID).Scan(&cost); err != nil {
		return nil, err
	}
	if cost.Valid {
		usage.CostSoFar = &cost.Float64
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM usage_record WHERE agent_id=? AND cost_est IS NOT NULL AND source='estimated')`, agentID).Scan(&usage.CostEstimated); err != nil {
			return nil, err
		}
	}
	if err == sql.ErrNoRows && !cost.Valid {
		return nil, nil
	}
	return usage, nil
}

func (tx *Tx) recordUsageOrCompaction(turnID, agentID, projectID, roomID, sourceID, kind string, payload []byte, progressEpoch int64, guard *CompactionGuardOutcome) error {
	var frame struct {
		Usage *struct {
			TokensIn                  *int64   `json:"tokens_in"`
			TokensOut                 *int64   `json:"tokens_out"`
			TokensCacheRead           *int64   `json:"tokens_cache_read"`
			TokensCacheWrite          *int64   `json:"tokens_cache_write"`
			ContextUsed               *int64   `json:"context_used"`
			ContextWindow             *int64   `json:"context_window"`
			CompactionThreshold       *int64   `json:"compaction_threshold"`
			CompactionThresholdSource string   `json:"compaction_threshold_source"`
			CostEstimate              *float64 `json:"cost_estimate"`
			CostSource                string   `json:"cost_source"`
			CostCumulative            bool     `json:"cost_cumulative"`
			TokensCumulative          bool     `json:"tokens_cumulative"`
			Model                     string   `json:"model"`
			Partial                   bool     `json:"partial"`
		} `json:"usage"`
		Compaction *struct {
			PreTokens  *int64 `json:"pre_tokens"`
			PostTokens *int64 `json:"post_tokens"`
		} `json:"compaction"`
	}
	if kind != "usage" && kind != "compaction" {
		return nil
	}
	if err := json.Unmarshal(payload, &frame); err != nil {
		return err
	}
	if kind == "usage" && frame.Usage != nil {
		id, err := newID("use")
		if err != nil {
			return err
		}
		u := frame.Usage
		var sessionID string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT session_id FROM turn WHERE id=?`, turnID).Scan(&sessionID); err != nil {
			return err
		}
		cost, total := u.CostEstimate, (*float64)(nil)
		costUnknownBaseline := false
		if u.CostCumulative && u.CostEstimate != nil {
			cost, total, costUnknownBaseline, err = tx.costSinceLastTotalInSession(sessionID, agentID, *u.CostEstimate)
			if err != nil {
				return err
			}
		}
		tokensIn, tokensOut, cacheRead, cacheWrite := u.TokensIn, u.TokensOut, u.TokensCacheRead, u.TokensCacheWrite
		var totalsIn, totalsOut, totalsRead, totalsWrite *int64
		tokensUnknownBaseline := false
		if u.TokensCumulative {
			// The harness reports the session's running totals (a cold Codex thread reports the thread's totals, earlier turns
			// included). Turn them into this turn's own usage by subtracting the session's previous totals, and remember the
			// new totals either way, so the next turn subtracts from the latest one. A session whose earlier totals the store
			// never measured records no tokens, rather than the whole lifetime.
			tokensIn, tokensOut, cacheRead, cacheWrite, totalsIn, totalsOut, totalsRead, totalsWrite, tokensUnknownBaseline, err = tx.tokensSinceLastTotalInSession(sessionID, agentID, u.TokensIn, u.TokensOut, u.TokensCacheRead, u.TokensCacheWrite)
			if err != nil {
				return err
			}
			if tokensUnknownBaseline && cost != nil {
				// The cost was priced over the reported totals, so without a token baseline it is no more knowable than they are.
				cost = nil
			}
			costUnknownBaseline = costUnknownBaseline || tokensUnknownBaseline
		} else {
			// Own per-turn deltas (a warm Codex turn, OpenCode, Vibe): remember the totals the session is left at, so the next
			// cumulative report subtracts the right baseline instead of counting these turns again. A cold Codex turn after warm
			// ones reports the thread's totals since its beginning, warm turns included.
			totalsIn, totalsOut, totalsRead, totalsWrite, err = tx.totalsAfterOwn(sessionID, agentID, tokensIn, tokensOut, cacheRead, cacheWrite)
			if err != nil {
				return err
			}
			if !u.CostCumulative {
				if total, err = tx.costTotalAfterOwn(sessionID, agentID, cost); err != nil {
					return err
				}
			}
		}
		// The report is recorded, so a session reset marker has served its purpose: the next report is priced against what this
		// report left behind. A keep-alive ping never reaches here, so a ping after a reset leaves the marker standing for the
		// session's next real turn.
		if err := tx.clearCostResetMarker(sessionID); err != nil {
			return err
		}
		model := u.Model
		if model == "" {
			// The agent's configured model, when the harness did not name one.
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(model,'') FROM agent WHERE id=?`, agentID).Scan(&model); err != nil {
				return err
			}
		}
		partial := 0
		if u.Partial {
			partial = 1
		}
		source := "measured"
		if cost != nil && u.CostSource == "estimated" {
			source = "estimated"
		}
		if costUnknownBaseline {
			// A report the store cannot turn into this turn's own spend is marked estimated rather than measured, and never
			// recorded as the session's whole lifetime.
			source = "estimated"
		}
		result, err := tx.Exec(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,tokens_cache_read,tokens_cache_write,context_used,context_window,compaction_threshold,compaction_threshold_source,cost_est,cost_total,tokens_in_total,tokens_out_total,tokens_cache_read_total,tokens_cache_write_total,model,partial,source,created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(source_event_id) DO NOTHING`, id, sourceID, turnID, agentID, roomID, projectID,
			tokensIn, tokensOut, cacheRead, cacheWrite, u.ContextUsed, u.ContextWindow, u.CompactionThreshold, u.CompactionThresholdSource, cost, total, totalsIn, totalsOut, totalsRead, totalsWrite, model, partial, source, timestamp())
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil || inserted == 0 {
			return err
		}
		return tx.evaluateUsageFor(roomID, projectID)
	}
	if kind == "compaction" && frame.Compaction != nil {
		// The compaction is observed under the tool and model the agent runs with now, and the event records both: the learned
		// threshold matches them against the event, not against the agent row, whose tool and model an agent switch rewrites in
		// place (a compaction observed under the old model would otherwise count as the new model's learned threshold).
		var compactTool, compactModel string
		var compactSession bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.tool,COALESCE(a.model,''),t.compact_session FROM agent a JOIN turn t ON t.id=? WHERE a.id=?`, turnID, agentID).
			Scan(&compactTool, &compactModel, &compactSession); err != nil {
			return err
		}
		trigger := compactionTrigger(sourceID, turnID, compactSession)
		if _, err := tx.AppendEvent(Event{Kind: "agent_context_compacted", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID,
			PayloadJSON: payloadJSON(map[string]string{"pre_tokens": formatMeasuredTokenCount(frame.Compaction.PreTokens), "post_tokens": formatMeasuredTokenCount(frame.Compaction.PostTokens), "tool": compactTool, "model": compactModel, "trigger": trigger, "progress_epoch": strconv.Itoa(int(progressEpoch))})}); err != nil {
			return err
		}
		// The notice names the agent by its stored @agt_<id> token (names are reusable); the human view translates it.
		if err := tx.postAgentContextNotice(agentID,
			fmt.Sprintf("@%s's context was compacted (%s → %s tokens)", agentID, formatMeasuredTokenCount(frame.Compaction.PreTokens), formatMeasuredTokenCount(frame.Compaction.PostTokens))); err != nil {
			return err
		}
		// The harness can compact on its own (an automatic compaction at the context limit) while a manual request is still
		// queued: the session is compacted all the same, so the request is settled as done instead of hanging on the card
		// and on the queue. A manual compaction settles from its own source id in the caller (delivery_state.go), not here.
		if strings.HasPrefix(sourceID, "manual-") {
			return nil
		}
		var pendingID string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM agent_context_compact WHERE agent_id=?`, agentID).Scan(&pendingID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if err := tx.settleAgentCompact(pendingID, agentID, "done", "", turnID); err != nil {
				return err
			}
		}
		if trigger == "auto" {
			outcome, err := tx.evaluateCompactionLoop(turnID, agentID, projectID, roomID, progressEpoch)
			if err != nil {
				return err
			}
			if guard != nil {
				*guard = outcome
			}
		}
		return nil
	}
	return nil
}

func formatMeasuredTokenCount(measured *int64) string {
	if measured == nil || *measured <= 0 {
		return "—"
	}
	value := *measured
	if value < 1000 {
		return fmt.Sprint(value)
	}
	if value%1000 == 0 {
		return fmt.Sprintf("%dk", value/1000)
	}
	return fmt.Sprintf("%.1fk", float64(value)/1000)
}

// measuredTokenCount reads back what formatMeasuredTokenCount wrote ("9000", "9k", "9.1k"): the token count it names, or nil
// when the text names none (the notice shows "—" for a compaction whose counts were never measured).
func measuredTokenCount(formatted string) *int64 {
	if formatted == "" || formatted == "—" {
		return nil
	}
	value, suffix, found := strings.Cut(formatted, "k")
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || number < 0 || (found && suffix != "") {
		return nil
	}
	if found {
		number *= 1000
	}
	tokens := int64(math.Round(number))
	if tokens <= 0 {
		return nil
	}
	return &tokens
}

// ensureUsageTotalColumns adds the four session-total token columns of usage_record unless the database already has them, so a
// migration replayed over a rewound database does not collide with columns it added the first time.
func ensureUsageTotalColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []string{"tokens_in_total", "tokens_out_total", "tokens_cache_read_total", "tokens_cache_write_total"} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('usage_record') WHERE name=?`, column).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE usage_record ADD COLUMN `+column+` INTEGER`); err != nil {
			return err
		}
	}
	return nil
}

// ensureUsageThresholdColumn adds the compaction-threshold column of usage_record the same way (see migration 163).
func ensureUsageThresholdColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('usage_record') WHERE name='compaction_threshold'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE usage_record ADD COLUMN compaction_threshold INTEGER`)
	return err
}

// costSinceLastTotalInSession turns a session's running total into one report's own cost: a turn or a keep-alive ping known by its session.
// The first report of a fresh session is its own cost. The first report of a session that continues earlier history the store never measured
// (a native resume, a fork) has no baseline: its whole lifetime is not its own cost, so none is recorded and the row is marked estimated. A
// difference that is negative (the harness restarted its count, or earlier turns priced dearer than this base-rate total) is unknown, never
// zero, and the baseline stays at the higher of the two totals, so the next turn is charged only its own spend. It returns the report's cost
// (nil when unknown), the total to remember, and whether the cost is unknown because the session's earlier total was never measured.
func (tx *Tx) costSinceLastTotalInSession(sessionID, agentID string, total float64) (*float64, *float64, bool, error) {
	var previous sql.NullFloat64
	err := tx.tx.QueryRowContext(tx.ctx, previousTotalSQL, agentID, sessionID).Scan(&previous)
	if err != nil && err != sql.ErrNoRows {
		return nil, nil, false, err
	}
	remembered := total
	if !previous.Valid {
		marker, err := tx.sessionCostWasReset(sessionID)
		if err != nil {
			return nil, nil, false, err
		}
		resumed := false
		if !marker {
			resumed, err = tx.sessionContinuesUnmeasuredHistory(sessionID)
			if err != nil {
				return nil, nil, false, err
			}
			if !resumed {
				// A chain whose earlier rows carry no cost total has no cost baseline when one of them ever recorded a cost (a
				// report the harness could not price, a pre-fix row): that spend is not this report's own, and its total was never
				// known, so the whole lifetime cannot be priced as this turn's own. A chain where no row ever recorded a cost has
				// nothing earlier to charge this report with: the uncharged cumulative total is real spend, and recording it seeds
				// the baseline for the turns after.
				var priced int
				if err := tx.tx.QueryRowContext(tx.ctx, sessionChainCostSQL, agentID, sessionID).Scan(&priced); err != nil {
					return nil, nil, false, err
				}
				resumed = priced > 0
			}
		}
		if resumed {
			// The report covers history the store has no cost total for: the whole lifetime is never a turn's own cost.
			return nil, &remembered, true, nil
		}
		// The first report of a session that started empty (a reset marks this case): the total is its own cost. The reset
		// marker is consumed once the report is recorded, not here: the token path reads the same marker, and a keep-alive ping
		// (which never records a fresh baseline) must leave it standing.
		return &total, &remembered, false, nil
	}
	difference := total - previous.Float64
	if difference < 0 {
		// A total below the remembered one (the harness restarted its count, or earlier turns priced dearer than this base-rate
		// total) must never move the baseline down: the next turn above the old baseline would charge spend that was already
		// recorded. Keep the higher baseline and leave this report's own cost unknown, never zero.
		highest := previous.Float64
		return nil, &highest, false, nil
	}
	return &difference, &remembered, false, nil
}

// sessionContinuesUnmeasuredHistory says whether the harness session carries earlier history whose spend the store never recorded: a session
// resumed from a native session aimebu gave no earlier session row to (a v1 legacy session, or a report older than the totals), or a fork of
// another session. A session whose native thread was reset (recordNativeSessionReset) is treated as fresh even though its earlier rows
// remain: the new thread's totals started at zero, so its first report is its own spend. A fresh session's first report is its own spend.
func (tx *Tx) sessionContinuesUnmeasuredHistory(sessionID string) (bool, error) {
	reset, err := tx.sessionCostWasReset(sessionID)
	if err != nil || reset {
		return false, err
	}
	var mode, forkOf string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT start_mode,COALESCE(fork_of,'') FROM session WHERE id=?`, sessionID).Scan(&mode, &forkOf); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return mode == "native_resume" || forkOf != "", nil
}

// sessionCostWasReset says whether the session's native thread was reset and no report has followed yet: the reset marker
// (cost_reset_marker) is written when the reset forgets the chain's totals, and consumed when the first report after the reset is
// baselined as a fresh session's own spend.
func (tx *Tx) sessionCostWasReset(sessionID string) (bool, error) {
	var n int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM cost_reset_marker WHERE session_id=?`, sessionID).Scan(&n); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return n > 0, nil
}

// clearCostResetMarker consumes the reset marker once a report has been baselined against it.
func (tx *Tx) clearCostResetMarker(sessionID string) error {
	_, err := tx.Exec(`DELETE FROM cost_reset_marker WHERE session_id=?`, sessionID)
	return err
}

// tokensSinceLastTotalInSession turns a harness session's running token totals into one report's own usage, the way costSinceLastTotalInSession
// turns a running cost total into the report's own cost. It returns the report's own token figures (nil where unknown), the session's totals to
// remember, and whether the tokens are unknown because the session's earlier totals were never measured.
func (tx *Tx) tokensSinceLastTotalInSession(sessionID, agentID string, in, out, read, write *int64) (tokensIn, tokensOut, cacheRead, cacheWrite, totalsIn, totalsOut, totalsRead, totalsWrite *int64, unknownBaseline bool, err error) {
	var prevIn, prevOut, prevRead, prevWrite sql.NullInt64
	hasPrevious, err := tx.sessionTokenTotals(sessionID, agentID, &prevIn, &prevOut, &prevRead, &prevWrite)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, false, err
	}
	if hasPrevious {
		tokensIn = tokenDelta(in, prevIn)
		tokensOut = tokenDelta(out, prevOut)
		cacheRead = tokenDelta(read, prevRead)
		cacheWrite = tokenDelta(write, prevWrite)
		// A category the harness did not report leaves the remembered total as it was.
		totalsIn, totalsOut, totalsRead, totalsWrite = totalOr(in, prevIn), totalOr(out, prevOut), totalOr(read, prevRead), totalOr(write, prevWrite)
		return tokensIn, tokensOut, cacheRead, cacheWrite, totalsIn, totalsOut, totalsRead, totalsWrite, false, nil
	}
	marker, err := tx.sessionCostWasReset(sessionID)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, nil, false, err
	}
	resumed := false
	if !marker {
		resumed, err = tx.sessionContinuesUnmeasuredHistory(sessionID)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, nil, nil, false, err
		}
		var history int
		if err := tx.tx.QueryRowContext(tx.ctx, sessionChainUsageSQL, agentID, sessionID).Scan(&history); err != nil {
			return nil, nil, nil, nil, nil, nil, nil, nil, false, err
		}
		resumed = resumed || history > 0
	}
	if resumed {
		// The report covers history the store has no totals for: the whole lifetime is never a turn's own usage. The reported
		// totals are still remembered, so the next turn subtracts from them.
		return nil, nil, nil, nil, in, out, read, write, true, nil
	}
	// The first report of a session that started empty (a reset marks this case): the totals are this turn's own usage. The reset
	// marker is consumed once the report is recorded, not here: the cost path reads the same marker, and a keep-alive ping (which
	// never records a fresh baseline) must leave it standing.
	return in, out, read, write, in, out, read, write, false, nil
}

// totalsAfterOwn returns the session's token totals a row of own per-turn deltas leaves the session at, so the next cumulative report
// subtracts the right baseline instead of counting these turns again: the previous totals plus the deltas when the chain has a baseline, the
// deltas themselves when the row is the first report of a session that started empty (a cost reset marks that case), and nothing when the
// session continues history the store never measured or holds earlier rows without totals.
func (tx *Tx) totalsAfterOwn(sessionID, agentID string, in, out, read, write *int64) (totalsIn, totalsOut, totalsRead, totalsWrite *int64, err error) {
	var prevIn, prevOut, prevRead, prevWrite sql.NullInt64
	hasPrevious, err := tx.sessionTokenTotals(sessionID, agentID, &prevIn, &prevOut, &prevRead, &prevWrite)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if hasPrevious {
		return intTotalAfter(prevIn, in), intTotalAfter(prevOut, out), intTotalAfter(prevRead, read), intTotalAfter(prevWrite, write), nil
	}
	reset, err := tx.sessionCostWasReset(sessionID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if reset {
		// The session's thread was reset and no report has followed yet: this warm turn is the fresh thread's own spend, and its
		// deltas are the totals the next cold report is priced against. The marker is consumed once the report is recorded.
		return in, out, read, write, nil
	}
	resumed, err := tx.sessionContinuesUnmeasuredHistory(sessionID)
	if err != nil || resumed {
		return nil, nil, nil, nil, err
	}
	var history int
	if err := tx.tx.QueryRowContext(tx.ctx, sessionChainUsageSQL, agentID, sessionID).Scan(&history); err != nil {
		return nil, nil, nil, nil, err
	}
	if history > 0 {
		// Earlier rows the store cannot build a baseline from: their totals were never recorded.
		return nil, nil, nil, nil, nil
	}
	// The first report of a session that started empty: the deltas are the totals.
	return in, out, read, write, nil
}

// intTotalAfter is one category's session total after a row of own deltas: the previous total plus the delta, the previous total kept when
// this row did not report the category, and nothing when neither side is known.
func intTotalAfter(previous sql.NullInt64, own *int64) *int64 {
	if own == nil {
		if previous.Valid {
			value := previous.Int64
			return &value
		}
		return nil
	}
	if !previous.Valid {
		return nil
	}
	total := previous.Int64 + *own
	return &total
}

// costTotalAfterOwn returns the session's running cost total a row of own per-turn cost leaves the session at, the way totalsAfterOwn works
// for tokens: the previous total plus this row's own cost when the chain has a baseline, the own cost when the row is the first costed report
// of a session that started empty (a cost reset marks that case), and nothing when the session continues history the store never measured. A
// row that records no cost carries the chain's last remembered total forward unchanged, so the next costed report subtracts from that total;
// a chain with no costed row yet has no baseline, and its first costed report counts in full. The prices are linear in the tokens, so the
// derived total is the running total the next cumulative report is priced against.
func (tx *Tx) costTotalAfterOwn(sessionID, agentID string, cost *float64) (*float64, error) {
	var previous sql.NullFloat64
	err := tx.tx.QueryRowContext(tx.ctx, previousTotalSQL, agentID, sessionID).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if cost == nil {
		if previous.Valid {
			total := previous.Float64
			return &total, nil
		}
		return nil, nil
	}
	if previous.Valid {
		total := previous.Float64 + *cost
		return &total, nil
	}
	reset, err := tx.sessionCostWasReset(sessionID)
	if err != nil {
		return nil, err
	}
	if reset {
		// The session's thread was reset and no report has followed yet: this warm turn's own cost starts the fresh thread's total.
		return cost, nil
	}
	resumed, err := tx.sessionContinuesUnmeasuredHistory(sessionID)
	if err != nil || resumed {
		return nil, err
	}
	var priced int
	if err := tx.tx.QueryRowContext(tx.ctx, sessionChainCostSQL, agentID, sessionID).Scan(&priced); err != nil {
		return nil, err
	}
	if priced > 0 {
		return nil, nil
	}
	return cost, nil
}

// tokenDelta is what one category spent on its own: the difference from the session's previous total, nil when either side is unknown or the
// difference is negative (the harness restarted its count).
func tokenDelta(reported *int64, previous sql.NullInt64) *int64 {
	if reported == nil || !previous.Valid {
		return nil
	}
	difference := *reported - previous.Int64
	if difference < 0 {
		return nil
	}
	return &difference
}

// totalOr keeps the reported total, or the remembered one when the harness did not report the category this time.
func totalOr(reported *int64, previous sql.NullInt64) *int64 {
	if reported != nil {
		return reported
	}
	if previous.Valid {
		value := previous.Int64
		return &value
	}
	return nil
}

// sessionTokenTotals reads the session's most recent remembered token totals, following a native session across stopped/start generations the
// way previousTotalSQL follows the cost total. It says whether any were found.
func (tx *Tx) sessionTokenTotals(sessionID, agentID string, in, out, read, write *sql.NullInt64) (bool, error) {
	err := tx.tx.QueryRowContext(tx.ctx, previousTokenTotalsSQL, agentID, sessionID).Scan(in, out, read, write)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// previousTokenTotalsSQL follows a native session across stopped/start generations, as previousTotalSQL does for the cost total. It takes the
// latest row with any non-null token total: a row whose totals were never recorded is skipped, but a row that reported some categories (and
// not others) still baselines those, and the per-category delta handles the missing ones.
const previousTokenTotalsSQL = `SELECT u.tokens_in_total,u.tokens_out_total,u.tokens_cache_read_total,u.tokens_cache_write_total FROM usage_record u LEFT JOIN turn t ON t.id=u.turn_id
	WHERE u.agent_id=? AND (u.tokens_in_total IS NOT NULL OR u.tokens_out_total IS NOT NULL OR u.tokens_cache_read_total IS NOT NULL OR u.tokens_cache_write_total IS NOT NULL) AND EXISTS (
		SELECT 1 FROM session current JOIN session prior ON prior.id=COALESCE(t.session_id,u.session_id)
		WHERE current.id=? AND (current.id=prior.id OR
			(current.native_session_id IS NOT NULL AND current.native_session_id=prior.native_session_id)))
	ORDER BY u.created_at DESC,u.rowid DESC LIMIT 1`

// sessionChainUsageSQL counts the usage rows already recorded for a native session's chain, whatever their shape: a session with earlier
// measured history has no baseline even when none of it remembered totals.
const sessionChainUsageSQL = `SELECT COUNT(*) FROM usage_record u LEFT JOIN turn t ON t.id=u.turn_id
	WHERE u.agent_id=? AND EXISTS (
		SELECT 1 FROM session current JOIN session prior ON prior.id=COALESCE(t.session_id,u.session_id)
		WHERE current.id=? AND (current.id=prior.id OR
			(current.native_session_id IS NOT NULL AND current.native_session_id=prior.native_session_id)))`

// sessionChainCostSQL counts the chain's rows that ever recorded a cost: an unknown cost baseline exists only when an earlier row charged
// spend the store no longer has a running total for. A chain where no row ever recorded a cost leaves the next cumulative total uncharged
// spend, which is recorded as the fresh baseline.
const sessionChainCostSQL = `SELECT COUNT(*) FROM usage_record u LEFT JOIN turn t ON t.id=u.turn_id
	WHERE u.agent_id=? AND u.cost_est IS NOT NULL AND EXISTS (
		SELECT 1 FROM session current JOIN session prior ON prior.id=COALESCE(t.session_id,u.session_id)
		WHERE current.id=? AND (current.id=prior.id OR
			(current.native_session_id IS NOT NULL AND current.native_session_id=prior.native_session_id)))`

// previousTotalSQL follows a native session across stopped/start generations.
// A resumed Claude turn reports the whole native session's cost, even when
// aimebu gave that continuation a new session row.
const previousTotalSQL = `SELECT u.cost_total FROM usage_record u LEFT JOIN turn t ON t.id=u.turn_id
	WHERE u.agent_id=? AND u.cost_total IS NOT NULL AND EXISTS (
		SELECT 1 FROM session current JOIN session prior ON prior.id=COALESCE(t.session_id,u.session_id)
		WHERE current.id=? AND (current.id=prior.id OR
			(current.native_session_id IS NOT NULL AND current.native_session_id=prior.native_session_id)))
	ORDER BY u.created_at DESC,u.rowid DESC LIMIT 1`

// rebaseKeptSessionCost re-prices the chain's remembered cost total at the new model, for a harness whose cost aimebu
// estimates from tokens (Codex): its next cumulative report covers the whole native thread, so a remembered total priced
// at the old model would charge the pre-switch spend again at the new model's rates. The row re-priced is the one the cost
// difference reads (previousTotalSQL): the newest row of the native session's chain that carries a total. A harness that
// reports its own cumulative cost (Claude Code) keeps its remembered total unchanged, so the caller skips this.
func (tx *Tx) rebaseKeptSessionCost(agentID, sessionID, newModel string) error {
	var rowID string
	var in, out, read, write sql.NullInt64
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT u.id,u.tokens_in_total,u.tokens_out_total,u.tokens_cache_read_total,u.tokens_cache_write_total FROM usage_record u LEFT JOIN turn t ON t.id=u.turn_id
		WHERE u.agent_id=? AND u.cost_total IS NOT NULL AND EXISTS (
			SELECT 1 FROM session current JOIN session prior ON prior.id=COALESCE(t.session_id,u.session_id)
			WHERE current.id=? AND (current.id=prior.id OR
				(current.native_session_id IS NOT NULL AND current.native_session_id=prior.native_session_id)))
		ORDER BY u.created_at DESC,u.rowid DESC LIMIT 1`, agentID, sessionID).Scan(&rowID, &in, &out, &read, &write)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rebased := pricing.EstimateAtBaseRate(newModel, nullInt64Value(in), nullInt64Value(out), nullInt64Value(read), nullInt64Value(write))
	if rebased == nil {
		return nil
	}
	_, err = tx.Exec(`UPDATE usage_record SET cost_total=? WHERE id=?`, *rebased, rowID)
	return err
}

// nullInt64Value keeps a remembered total's value, or nil when the row never recorded that category.
func nullInt64Value(v sql.NullInt64) *int64 {
	if v.Valid {
		value := v.Int64
		return &value
	}
	return nil
}
