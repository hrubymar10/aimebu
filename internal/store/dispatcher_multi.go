package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// DispatcherLimit is the fixed safety bound on non-revoked dispatchers in one
// project. It is policy, not an editable role cardinality.
const DispatcherLimit = 8

// ErrDispatcherLimit refuses creating a dispatcher beyond DispatcherLimit in
// the same transaction that would create it.
var ErrDispatcherLimit = errors.New("dispatcher_limit")

// DispatcherLimitError carries the count and the fixed bound.
type DispatcherLimitError struct {
	Count int
	Limit int
}

func (e *DispatcherLimitError) Error() string {
	return fmt.Sprintf("a project can have at most %d dispatchers; this project already has %d", e.Limit, e.Count)
}

func (e *DispatcherLimitError) Is(target error) bool { return target == ErrDispatcherLimit }

// ErrLastDispatcher refuses closing or removing the only dispatcher of a
// project while its flow still requires a dispatcher.
var ErrLastDispatcher = errors.New("last_dispatcher")

// LastDispatcherError names the required remedy.
type LastDispatcherError struct{}

func (e *LastDispatcherError) Error() string {
	return "this is the last dispatcher: add another dispatcher or change the flow before closing this track or removing it"
}

func (e *LastDispatcherError) Is(target error) bool { return target == ErrLastDispatcher }

// dispatcherSeatPredicate is the one count predicate for how many dispatcher
// seats a project holds: a non-revoked dispatcher that is not stopped, or a
// stopped dispatcher that still owns an open routing room (it cannot be resumed
// without that track and keeps its seat until the track closes). Every count
// site uses it: creation, resume, team setup, role change and lastDispatcherBlocked.
var dispatcherSeatPredicate = `a.revoked_at IS NULL AND (a.desired<>'stopped' OR EXISTS(SELECT 1 FROM room rr WHERE rr.project_id=a.project_id AND rr.assigner_agent_id=a.id AND rr.lifecycle='open' AND ` + routingRoomKeySQL("rr.team_flow_room_key") + `))`

func dispatcherCountQ(ctx context.Context, q rowQuerier, projectID, excludeID string) (int, error) {
	var count int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.id<>? AND r.role_key='dispatcher' AND `+dispatcherSeatPredicate, projectID, excludeID).Scan(&count)
	return count, err
}

func activeDispatcherRowsQ(ctx context.Context, q rowQuerier, projectID string) ([]roomRecipient, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.id,a.slug,r.role_key,r.cap_is_lead,a.revoked_at IS NOT NULL,a.project_id,p.name,a.created_at,a.desired
		FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
		WHERE a.project_id=? AND r.role_key='dispatcher' AND a.revoked_at IS NULL AND a.desired='active'
		ORDER BY a.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []roomRecipient
	for rows.Next() {
		var item roomRecipient
		item.kind = "agent"
		if err := rows.Scan(&item.id, &item.slug, &item.role, &item.lead, &item.revoked, &item.projectID, &item.projectName, &item.createdAt, &item.desired); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// dispatcherCreationAllowed enforces the fixed bound of non-revoked
// dispatchers in the same transaction as the creation.
func (tx *Tx) dispatcherCreationAllowed(projectID string) error {
	if projectID == "" || projectID == AgentDMProjectID {
		return nil
	}
	var system int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT system FROM project WHERE id=?`, projectID).Scan(&system); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if system == 1 {
		return nil
	}
	count, err := dispatcherCountQ(tx.ctx, tx.tx, projectID, "")
	if err != nil {
		return err
	}
	if count >= DispatcherLimit {
		return &DispatcherLimitError{Count: count, Limit: DispatcherLimit}
	}
	return nil
}

// mentionContext carries the room facts the mention resolver needs to scope a
// generic @dispatcher token when several dispatchers are active.
type mentionContext struct {
	roomID          string
	projectID       string
	roomKind        string
	roomOwner       string
	dispatcherCount int
	dispatchers     []roomRecipient
}

func mentionContextForRoomQ(ctx context.Context, q rowQuerier, roomID, projectID string) (mentionContext, error) {
	mctx := mentionContext{roomID: roomID, projectID: projectID}
	var kind, key, title, purpose string
	err := q.QueryRowContext(ctx, `SELECT kind,COALESCE(team_flow_room_key,''),title,COALESCE(purpose,'') FROM room WHERE id=?`, roomID).Scan(&kind, &key, &title, &purpose)
	if err == nil {
		mctx.roomKind = flowRoomKind(kind, key, title, purpose)
		if owner, oerr := ownerOfRoom(ctx, q, roomID); oerr == nil {
			mctx.roomOwner = owner
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return mctx, err
	}
	dispatchers, err := activeDispatcherRowsQ(ctx, q, projectID)
	if err != nil {
		return mctx, err
	}
	mctx.dispatchers = dispatchers
	mctx.dispatcherCount = len(dispatchers)
	return mctx, nil
}

func (tx *Tx) mentionContextForRoom(roomID, projectID string) (mentionContext, error) {
	return mentionContextForRoomQ(tx.ctx, tx.tx, roomID, projectID)
}

// dispatcherRoleTarget returns the single dispatcher a role token addresses
// in this room when more than one dispatcher is active. In a task or routing
// room that is the room's owner when it is an active dispatcher; elsewhere the
// token is ambiguous and names nobody.
func (c mentionContext) dispatcherRoleTarget(members []roomRecipient) (member roomRecipient, found bool, ambiguous []roomRecipient) {
	if c.dispatcherCount <= 1 {
		return roomRecipient{}, false, nil
	}
	active := map[string]bool{}
	for _, d := range c.dispatchers {
		active[strings.ToLower(d.id)] = true
	}
	if (c.roomKind == "task" || c.roomKind == "routing") && c.roomOwner != "" && active[strings.ToLower(c.roomOwner)] {
		for _, m := range members {
			if m.kind == "agent" && !m.revoked && strings.EqualFold(m.id, c.roomOwner) && strings.EqualFold(m.role, "dispatcher") {
				return m, true, nil
			}
		}
	}
	out := make([]roomRecipient, 0, len(c.dispatchers))
	for _, d := range c.dispatchers {
		out = append(out, d)
	}
	return roomRecipient{}, false, out
}

func dispatcherAmbiguityList(dispatchers []roomRecipient) string {
	forms := make([]string, 0, len(dispatchers))
	for _, d := range dispatchers {
		forms = append(forms, "@"+d.id)
	}
	return strings.Join(forms, ", ")
}

// flowRequiresDispatcher reports whether the project's current flow keeps a
// dispatcher as a core role, so removing its last dispatcher must first change
// the flow.
func (tx *Tx) flowRequiresDispatcher(projectID string) (bool, error) {
	var flowKey string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey)
	if err != nil {
		return false, err
	}
	if flowKey == "" || flowKey == "custom" {
		return false, nil
	}
	t, ok := teamFlowTemplate(flowKey)
	return ok && flowAllows(t.CoreRoles, "dispatcher"), nil
}

// lastDispatcherBlocked reports whether removing dispatcherID would leave the
// project with no dispatcher while its flow requires one.
func (tx *Tx) lastDispatcherBlocked(dispatcherID string) (bool, error) {
	var projectID, roleKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.revoked_at IS NULL`, dispatcherID).Scan(&projectID, &roleKey); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if roleKey != "dispatcher" {
		return false, nil
	}
	count, err := dispatcherCountQ(tx.ctx, tx.tx, projectID, dispatcherID)
	if err != nil {
		return false, err
	}
	if count > 0 {
		return false, nil
	}
	return tx.flowRequiresDispatcher(projectID)
}

// healthyLeadForFailover chooses an active healthy project lead, else any
// non-revoked lead, never by creation order.
func (tx *Tx) healthyLeadForFailover(projectID, exclude string) (string, error) {
	var id string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.id<>? AND (r.cap_is_lead=1 OR r.role_key='leader') AND a.revoked_at IS NULL
		ORDER BY CASE WHEN a.desired='active' AND a.recovery_block=0 THEN 0 ELSE 1 END,a.id LIMIT 1`, projectID, exclude).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// leadNoticeRoom chooses an open room the lead is in, preferring its home
// room, then the project home, then general, never an owned task room it
// cannot read.
func (tx *Tx) leadNoticeRoom(projectID, leadID string) (string, error) {
	if leadID != "" {
		var home string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(a.home_room_id,'') FROM agent a JOIN room r ON r.id=a.home_room_id
			WHERE a.id=? AND r.lifecycle='open'`, leadID).Scan(&home); err == nil && home != "" {
			return home, nil
		}
	}
	var id string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' AND lifecycle='open' ORDER BY created_at,id LIMIT 1`, projectID).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
		WHERE r.project_id=? AND r.lifecycle='open' ORDER BY CASE WHEN r.team_flow_room_key='general' THEN 0 ELSE 1 END,r.created_at,r.id LIMIT 1`, leadID, projectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// DispatcherFailover is the durable outcome of one dispatcher failover: what
// moved to the lead, what rounds were superseded, and the audit records.
type DispatcherFailover struct {
	FailedOver    bool     `json:"failed_over"`
	DispatcherID  string   `json:"dispatcher_id"`
	ProjectID     string   `json:"project_id"`
	LeadID        string   `json:"lead_id,omitempty"`
	NoticeRoomID  string   `json:"notice_room_id,omitempty"`
	MovedRoomIDs  []string `json:"moved_room_ids,omitempty"`
	MovedAgentIDs []string `json:"moved_agent_ids,omitempty"`
	// A lost or stopped dispatcher keeps its rooms and agents. TrackRoomIDs
	// lists the open or closing task rooms it still owns (the lead acts for
	// them) and LiveAgentCount counts its live workers; MovedRoomIDs and
	// MovedAgentIDs list what moved to the lead for good, which only a revoke
	// (the sweep; a revoke has no hook) or a pair close does.
	TrackRoomIDs     []string `json:"track_room_ids,omitempty"`
	LiveAgentCount   int      `json:"live_agent_count,omitempty"`
	ReassignedItems  []string `json:"reassigned_item_ids,omitempty"`
	SupersededRounds []string `json:"superseded_round_ids,omitempty"`
	NoticeMessageID  string   `json:"notice_message_id,omitempty"`
	EventID          string   `json:"event_id,omitempty"`
	Marker           string   `json:"marker,omitempty"`
}

func (tx *Tx) failoverMarkerSeen(dispatcherID, marker string) (bool, error) {
	var seen int
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE kind='dispatcher_failover' AND json_extract(payload_json,'$.dispatcher_id')=? AND json_extract(payload_json,'$.marker')=?)`, dispatcherID, marker).Scan(&seen)
	return seen == 1, err
}

// failoverDispatcherLocked fails one dispatcher's track over to the project's
// lead inside the caller's transaction, idempotent by marker. A lost or
// stopped dispatcher keeps its rooms and agents (routing already reaches the
// lead through resolveManagerOwnerFrom): only its open recovery and ask items
// move to the lead, and its open stall rounds are superseded; neither goes
// back. Ownership moves for good only when the dispatcher cannot return or
// somebody decides: a revoke (the sweep; a revoke has no hook) or a pair close
// moves its live task rooms (open or closing) and live agents (not stopped,
// not revoked) to the lead. The marker gates only the notice and the audit
// event: a repeat for the same loss or stop still moves items and rounds that
// appeared meanwhile, but writes no second notice. The notice counts only live
// things and prints the trigger once.
func (tx *Tx) failoverDispatcherLocked(dispatcherID, trigger, marker string) (DispatcherFailover, error) {
	out := DispatcherFailover{DispatcherID: dispatcherID, Marker: marker}
	var projectID, roleKey, desired, observed string
	var generation int
	var revoked bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,r.role_key,a.desired,a.observed,a.generation,a.revoked_at IS NOT NULL FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, dispatcherID).Scan(&projectID, &roleKey, &desired, &observed, &generation, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.ProjectID = projectID
	if roleKey != "dispatcher" || projectID == AgentDMProjectID {
		return out, nil
	}
	if marker == "" {
		if desired == "stopped" {
			var rev int64
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT desired_rev FROM agent WHERE id=?`, dispatcherID).Scan(&rev); err != nil {
				return out, err
			}
			marker = fmt.Sprintf("stop:%d", rev)
		} else {
			// A loss is not a one-off: a dispatcher its lead sent back to work
			// can lose a turn again in the same desired/observed/generation
			// state, and an identical marker would dedup that second failover
			// away. The marker names the lost turn this loss is about, so a
			// sweep racing the reconcile hello over the same loss derives the
			// same marker and dedups against it, while every new loss marks a
			// new turn and derives a fresh marker. A lost turn never runs
			// again (only exited or killed) and a retry records a new turn,
			// so the id separates the losses.
			var lostTurnID string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM turn WHERE agent_id=? AND exec='lost' ORDER BY id DESC LIMIT 1`, dispatcherID).Scan(&lostTurnID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return out, err
			}
			marker = fmt.Sprintf("state:%s:%s:%d:%s", desired, observed, generation, lostTurnID)
		}
		out.Marker = marker
	}
	seen, err := tx.failoverMarkerSeen(dispatcherID, marker)
	if err != nil {
		return out, err
	}
	leadID, err := tx.healthyLeadForFailover(projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	out.LeadID = leadID
	var leadAssigner any = nil
	if leadID != "" {
		leadAssigner = leadID
	}
	// A revoke (no hook exists; the sweep finds it) and a pair close move the
	// live rows to the lead for good; a lost or stopped dispatcher keeps them.
	fullMove := revoked || trigger == "pair_close"
	// Task rooms belong to the track. A full move takes the live ones (open or
	// closing); a lost or stopped dispatcher keeps every room, and the notice
	// lists the open ones the lead now acts for. The routing room is the pair's
	// own room and stays with its dispatcher (open until the pair is closed) so
	// a later delete still finds exactly that track's room.
	roomRows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,lifecycle FROM room WHERE project_id=? AND assigner_agent_id=? AND kind='task'
		AND NOT `+routingRoomKeySQL("team_flow_room_key")+` ORDER BY id`, projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	var failoverRoutingRoom string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND assigner_agent_id=? AND `+routingRoomKeySQL("team_flow_room_key")+` ORDER BY id LIMIT 1`, projectID, dispatcherID).Scan(&failoverRoutingRoom); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	var movedRoomIDs, trackRoomIDs []string
	for roomRows.Next() {
		var id, lifecycle string
		if err := roomRows.Scan(&id, &lifecycle); err != nil {
			roomRows.Close()
			return out, err
		}
		if lifecycle == "open" || lifecycle == "closing" {
			trackRoomIDs = append(trackRoomIDs, id)
		}
		if fullMove && (lifecycle == "open" || lifecycle == "closing") {
			movedRoomIDs = append(movedRoomIDs, id)
		}
	}
	err = roomRows.Err()
	roomRows.Close()
	if err != nil {
		return out, err
	}
	for _, id := range movedRoomIDs {
		// Marking the ownership change before the hand-over keeps the
		// predicate exact: the rows that still name the failed-over dispatcher
		// are the rows the hand-over takes.
		if err := tx.bumpAssignerChangedSeq("room", `id=? AND assigner_agent_id=?`, id, dispatcherID); err != nil {
			return out, err
		}
		if _, err := tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=? AND assigner_agent_id=?`, leadAssigner, id, dispatcherID); err != nil {
			return out, err
		}
		out.MovedRoomIDs = append(out.MovedRoomIDs, id)
	}
	if !fullMove {
		out.TrackRoomIDs = trackRoomIDs
	}
	// Live workers only: a stopped or revoked worker is nobody's work to hand
	// over. A lost or stopped dispatcher keeps even its live workers; the
	// notice counts them, and a full move takes them for good.
	agentsQ := `SELECT id FROM agent WHERE project_id=? AND assigner_agent_id=? AND id<>? AND revoked_at IS NULL AND desired<>'stopped' ORDER BY id`
	agentRows, err := tx.tx.QueryContext(tx.ctx, agentsQ, projectID, dispatcherID, dispatcherID)
	if err != nil {
		return out, err
	}
	var liveAgentIDs []string
	for agentRows.Next() {
		var id string
		if err := agentRows.Scan(&id); err != nil {
			agentRows.Close()
			return out, err
		}
		liveAgentIDs = append(liveAgentIDs, id)
	}
	err = agentRows.Err()
	agentRows.Close()
	if err != nil {
		return out, err
	}
	out.LiveAgentCount = len(liveAgentIDs)
	if fullMove {
		for _, id := range liveAgentIDs {
			if err := tx.bumpAssignerChangedSeq("agent", `id=? AND assigner_agent_id=?`, id, dispatcherID); err != nil {
				return out, err
			}
			if _, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=? AND assigner_agent_id=?`, leadAssigner, id, dispatcherID); err != nil {
				return out, err
			}
			out.MovedAgentIDs = append(out.MovedAgentIDs, id)
		}
	}
	// Every open recovery, delivery-failed or ask item held by the dispatcher
	// moves to the lead; without a lead the card goes to the people.
	itemRows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM inbox_item WHERE project_id=? AND state='open' AND recovery_lead_id=? ORDER BY id`, projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	var itemIDs []string
	for itemRows.Next() {
		var id string
		if err := itemRows.Scan(&id); err != nil {
			itemRows.Close()
			return out, err
		}
		itemIDs = append(itemIDs, id)
	}
	err = itemRows.Err()
	itemRows.Close()
	if err != nil {
		return out, err
	}
	for _, id := range itemIDs {
		if leadID != "" {
			if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=?,rev=rev+1 WHERE id=? AND state='open'`, leadID, id); err != nil {
				return out, err
			}
		} else {
			if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=NULL,lead_due_at=NULL,rev=rev+1 WHERE id=? AND state='open'`, id); err != nil {
				return out, err
			}
		}
		out.ReassignedItems = append(out.ReassignedItems, id)
	}
	// With no live work at all there is nothing to fail over and no
	// marker/notice is written: a pair close that already failed over must not
	// duplicate its notice when the stop hook runs. In a full move the live
	// rooms and agents are exactly the moved ones, so the same check covers
	// both modes.
	if len(trackRoomIDs) == 0 && out.LiveAgentCount == 0 && len(out.ReassignedItems) == 0 {
		// An idle dispatcher with only a routing room has no round work either.
		var openRounds int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM dispatcher_round WHERE dispatcher_id=? AND superseded_at IS NULL AND canceled_at IS NULL`, dispatcherID).Scan(&openRounds); err != nil {
			return out, err
		}
		if openRounds == 0 {
			if seen {
				return out, nil
			}
			// A dispatcher stop still records the failover marker so the
			// sweep is idempotent, but only a notice when something moved.
			event, err := tx.AppendEvent(Event{Kind: "dispatcher_failover", ProjectID: projectID, AgentID: dispatcherID,
				PayloadJSON: payloadJSON(map[string]string{"dispatcher_id": dispatcherID, "lead_id": leadID, "trigger": trigger, "marker": marker, "empty": "1"})})
			if err != nil {
				return out, err
			}
			out.EventID = event.ID
			out.FailedOver = true
			return out, nil
		}
	}
	// Open stall rounds are superseded with one summary notice; the dead
	// dispatcher can never answer them and the sweep must not alert later.
	roundRows, err := tx.tx.QueryContext(tx.ctx, `SELECT dr.assignment_message_id,dr.alerted_at IS NULL,COALESCE(r.lifecycle,'')
		FROM dispatcher_round dr LEFT JOIN room r ON r.id=dr.room_id
		WHERE dr.dispatcher_id=? AND dr.superseded_at IS NULL AND dr.canceled_at IS NULL ORDER BY dr.assignment_message_id`, dispatcherID)
	if err != nil {
		return out, err
	}
	var roundIDs []string
	unalertedOpenRounds := 0
	for roundRows.Next() {
		var id string
		var unalerted bool
		var lifecycle string
		if err := roundRows.Scan(&id, &unalerted, &lifecycle); err != nil {
			roundRows.Close()
			return out, err
		}
		roundIDs = append(roundIDs, id)
		// The notice counts only the rounds a lead could still act on: never
		// alerted, and in a room that is not closed.
		if unalerted && lifecycle != "closed" {
			unalertedOpenRounds++
		}
	}
	err = roundRows.Err()
	roundRows.Close()
	if err != nil {
		return out, err
	}
	if len(roundIDs) > 0 {
		if _, err := tx.Exec(`UPDATE dispatcher_round SET superseded_at=? WHERE dispatcher_id=? AND superseded_at IS NULL AND canceled_at IS NULL`, timestamp(), dispatcherID); err != nil {
			return out, err
		}
		out.SupersededRounds = roundIDs
	}
	if seen {
		// The marker gates only the notice and the event: the items and
		// rounds above still moved, but this loss or stop has already been
		// reported once.
		return out, nil
	}
	// One self-contained summary notice in a room the lead can read, with a
	// link to the routing room when one exists. It counts only live things
	// and names the moved or kept rooms (first 20 ids).
	noticeRoom, err := tx.leadNoticeRoom(projectID, leadID)
	if err != nil {
		return out, err
	}
	if noticeRoom != "" {
		routingRoom := failoverRoutingRoom
		summary := "Dispatcher failed over to the lead"
		display := failoverTriggerDisplay(trigger, desired, observed, revoked)
		var body string
		roomIDs := trackRoomIDs
		liveAgents := out.LiveAgentCount
		if fullMove {
			roomIDs, liveAgents = out.MovedRoomIDs, len(out.MovedAgentIDs)
			body = fmt.Sprintf("Dispatcher @%s is unavailable (%s); %d task room(s) and %d agent(s) moved to the lead for good, %d open item(s) moved and %d open stall round(s) superseded.",
				dispatcherID, display, len(roomIDs), liveAgents, len(out.ReassignedItems), unalertedOpenRounds)
		} else {
			body = fmt.Sprintf("Dispatcher @%s is unavailable (%s); the lead acts for its track: %d open task room(s), %d live agent(s), %d open item(s) moved to the lead and %d open stall round(s) superseded.",
				dispatcherID, display, len(roomIDs), liveAgents, len(out.ReassignedItems), unalertedOpenRounds)
		}
		if len(roomIDs) > 0 {
			body += " Rooms: " + failoverRoomList(roomIDs) + "."
		}
		if len(out.ReassignedItems) > 0 {
			body += " Open items: " + strings.Join(out.ReassignedItems, ", ") + "."
		}
		message := Message{RoomID: noticeRoom, AuthorKind: "system", AuthorID: "system", Body: body, Summary: summary, OnlyTargets: []string{}}
		if routingRoom != "" {
			message.SummaryLink = "/#" + routingRoom
		}
		notice, err := tx.InsertMessage(message)
		if err != nil {
			return out, err
		}
		out.NoticeRoomID, out.NoticeMessageID = noticeRoom, notice.ID
		if leadID != "" && leadID != dispatcherID {
			if _, err := tx.InsertNote(Note{AgentID: leadID, MessageID: notice.ID, RoomID: noticeRoom, WakeReason: "dispatcher_failover"}); err != nil {
				return out, err
			}
		}
	}
	event, err := tx.AppendEvent(Event{Kind: "dispatcher_failover", ProjectID: projectID, RoomID: out.NoticeRoomID, AgentID: dispatcherID,
		PayloadJSON: payloadJSON(map[string]string{
			"dispatcher_id":     dispatcherID,
			"lead_id":           leadID,
			"trigger":           trigger,
			"marker":            marker,
			"notice_room_id":    out.NoticeRoomID,
			"notice_message_id": out.NoticeMessageID,
		})})
	if err != nil {
		return out, err
	}
	out.EventID = event.ID
	out.FailedOver = true
	return out, nil
}

// failoverTriggerDisplay names the one state word the failover notice prints
// for why the dispatcher is unavailable: the trigger printed once, honest
// about a sweep or pair close that found the dispatcher already stopped, lost
// or revoked.
func failoverTriggerDisplay(trigger, desired, observed string, revoked bool) string {
	switch {
	case revoked:
		return "revoked"
	case observed == "lost":
		return "lost"
	case desired == "stopped":
		return "stopped"
	case trigger == "pair_close":
		return "pair closed"
	default:
		return trigger
	}
}

// failoverRoomList renders the notice's room-id list: the first 20 ids, then
// a count of the rest.
func failoverRoomList(ids []string) string {
	const maxRoomIDs = 20
	shown, more := ids, 0
	if len(ids) > maxRoomIDs {
		shown, more = ids[:maxRoomIDs], len(ids)-maxRoomIDs
	}
	list := strings.Join(shown, ", ")
	if more > 0 {
		list += fmt.Sprintf(" (+%d more)", more)
	}
	return list
}

// SweepDispatcherFailovers is the idempotent periodic safety net. Its
// predicate drains itself: an unavailable dispatcher is swept only while it
// still holds open work the lead must receive (an open item or an open stall
// round), and a revoked dispatcher also while it still owns a live task room
// or live agent, because only a revoke and a pair close move ownership for
// good. A lost or stopped dispatcher that owns only rooms and agents is left
// alone: they keep their owner, and its stop or loss has already notified the
// lead.
func (s *Store) SweepDispatcherFailovers(ctx context.Context) error {
	ids, err := s.dispatcherFailoverCandidates(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.failoverDispatcherLocked(id, "sweep", "")
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// dispatcherFailoverAvailabilitySQL selects the sweep's candidates by
// availability alone: no ownership subqueries, so the statement touches only
// agent and role. Ownership is checked for these candidates only, by the flat
// per-source queries below.
const dispatcherFailoverAvailabilitySQL = `SELECT a.id, a.revoked_at IS NOT NULL FROM agent a JOIN role r ON r.id=a.role_id
	WHERE r.role_key='dispatcher' AND ` + dispatcherUnavailableSQL + `
	ORDER BY a.id`

// The sweep's ownership checks, one flat query per source table. Each is the
// bulk form of one EXISTS arm of the candidate query the sweep ran before the
// split: the same conditions, minus the per-row agent reference, which moves
// into the intersection with the candidates. The ownership arms filter on
// columns their source-table indexes do not lead with (room_assigner and
// agent_assigner lead with project_id; inbox_item has no index on
// recovery_lead_id), so evaluating the EXISTS per agent row scanned each
// table once per agent; the flat forms scan each table once per sweep and let
// the sweep intersect the small candidate set in Go instead. The sweep tests
// pin the split's candidates against that earlier per-row query.
const dispatcherFailoverOpenItemsSQL = `SELECT DISTINCT recovery_lead_id FROM inbox_item WHERE state='open' AND recovery_lead_id IS NOT NULL`

const dispatcherFailoverLiveRoundsSQL = `SELECT DISTINCT dispatcher_id FROM dispatcher_round WHERE superseded_at IS NULL AND canceled_at IS NULL`

var dispatcherFailoverRevokedRoomsSQL = `SELECT DISTINCT assigner_agent_id FROM room WHERE assigner_agent_id IS NOT NULL AND kind='task'
	AND NOT ` + routingRoomKeySQL("team_flow_room_key") + ` AND lifecycle IN ('open','closing')`

const dispatcherFailoverRevokedWorkersSQL = `SELECT DISTINCT assigner_agent_id FROM agent WHERE assigner_agent_id IS NOT NULL AND id<>assigner_agent_id
	AND revoked_at IS NULL AND desired<>'stopped'`

// dispatcherFailoverCandidates returns the agents the sweep fails over, in id
// order: the unavailable dispatchers that still hold open work the lead must
// receive (an open item or an open stall round), and the revoked ones that
// also still own a live task room or live agent. The availability pass runs
// first and the ownership checks run for its candidates only; the room and
// worker checks count for revoked candidates alone, matching the earlier
// per-row query's revoked gate.
func (s *Store) dispatcherFailoverCandidates(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, dispatcherFailoverAvailabilitySQL)
	if err != nil {
		return nil, err
	}
	var candidates []string
	revoked := map[string]bool{}
	for rows.Next() {
		var id string
		var isRevoked int64
		if err := rows.Scan(&id, &isRevoked); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, id)
		revoked[id] = isRevoked != 0
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	revokedCount := 0
	for _, id := range candidates {
		if revoked[id] {
			revokedCount++
		}
	}
	owned := map[string]bool{}
	for _, query := range []string{dispatcherFailoverOpenItemsSQL, dispatcherFailoverLiveRoundsSQL} {
		if err := collectOwnerIDs(ctx, s.db, query, owned); err != nil {
			return nil, err
		}
	}
	revokedOwned := map[string]bool{}
	if revokedCount > 0 {
		for _, query := range []string{dispatcherFailoverRevokedRoomsSQL, dispatcherFailoverRevokedWorkersSQL} {
			if err := collectOwnerIDs(ctx, s.db, query, revokedOwned); err != nil {
				return nil, err
			}
		}
	}
	var ids []string
	for _, id := range candidates {
		if owned[id] || revoked[id] && revokedOwned[id] {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// collectOwnerIDs runs one ownership query and adds its owner ids to hits.
func collectOwnerIDs(ctx context.Context, db *sql.DB, query string, hits map[string]bool) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		hits[id] = true
	}
	return rows.Err()
}

// DispatcherPairClose is the result of closing one dispatcher pair.
type DispatcherPairClose struct {
	DispatcherID    string             `json:"dispatcher_id"`
	ProjectID       string             `json:"project_id"`
	RoutingRoomID   string             `json:"routing_room_id,omitempty"`
	Room            Room               `json:"room"`
	Failover        DispatcherFailover `json:"failover"`
	Controls        []AgentCard        `json:"-"`
	NoticeMessageID string             `json:"notice_message_id,omitempty"`
	EventID         string             `json:"event_id,omitempty"`
}

func (tx *Tx) routingRoomsForDispatcher(dispatcherID string) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT r.id FROM room r JOIN agent a ON a.id=? AND a.project_id=r.project_id
		WHERE `+routingRoomKeySQL("r.team_flow_room_key")+` AND r.lifecycle<>'closed'
		AND (r.assigner_agent_id=a.id OR a.home_room_id=r.id
			OR EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=r.id AND m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL))
		ORDER BY r.id`, dispatcherID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// finalizeRoutingRoomClosedTx turns a routing room that just entered closing
// into closed at once: the pair close has stopped its dispatcher and failed
// over its work, so no grace is needed. History is kept and the room is never
// removed.
func (tx *Tx) finalizeRoutingRoomClosedTx(roomID, projectID string) error {
	var lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, roomID).Scan(&lifecycle); err != nil {
		return err
	}
	if lifecycle == "closed" {
		return nil
	}
	if _, err := tx.Exec(`UPDATE outbox SET state='held',held_reason='room_closed' WHERE room_id=? AND state IN ('proposed','validated')`, roomID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE room SET lifecycle='closed',lifecycle_rev=lifecycle_rev+1,closed_at=? WHERE id=?`, timestamp(), roomID); err != nil {
		return err
	}
	if err := tx.settleRoomInbox(roomID); err != nil {
		return err
	}
	_, err := tx.AppendEvent(Event{Kind: "room_closed", ProjectID: projectID, RoomID: roomID, PayloadJSON: payloadJSON(map[string]string{"room_id": roomID})})
	return err
}

// DispatcherLastBlocked reports whether removing this dispatcher is refused
// because it is the last dispatcher and the flow still requires one. The
// server calls it before retiring a worktree.
func (s *Store) DispatcherLastBlocked(ctx context.Context, dispatcherID string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var blocked bool
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		blocked, err = tx.lastDispatcherBlocked(dispatcherID)
		return err
	})
	return blocked, err
}

// closeDispatcherPairLocked closes one dispatcher's pair in the caller's
// transaction: fail over owned task rooms/workers/items, close the routing
// room (history kept, never RemoveRoom), stop the dispatcher when needed and
// record the audit event and notice. The routing room is closed inside this
// same transaction and its history is kept. When skipPermission is true the
// caller already authorized the actor (DELETE's owner check).
func (tx *Tx) closeDispatcherPairLocked(dispatcherID, actor string, skipPermission bool, preferredRoutingRoom string, trackClose *trackCloseInfo) (DispatcherPairClose, error) {
	out := DispatcherPairClose{DispatcherID: dispatcherID, Failover: DispatcherFailover{DispatcherID: dispatcherID}}
	var projectID, slug, roleKey, desired, observed string
	var revoked bool
	var rev int64
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.slug,r.role_key,a.desired,a.observed,a.revoked_at IS NOT NULL,a.desired_rev
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, dispatcherID).Scan(&projectID, &slug, &roleKey, &desired, &observed, &revoked, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return out, sql.ErrNoRows
	}
	if err != nil {
		return out, err
	}
	out.ProjectID = projectID
	if roleKey != "dispatcher" {
		return out, ErrForbidden
	}
	if !skipPermission {
		var actorIsAgent int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE id=? AND project_id=?)`, actor, projectID).Scan(&actorIsAgent); err != nil {
			return out, err
		}
		if actorIsAgent == 1 {
			if actor != dispatcherID {
				if err := tx.agentMayManage(actor, "agent", dispatcherID, "close"); err != nil {
					return out, err
				}
			}
		} else {
			if err := tx.roomLifecyclePermission(projectID, actor); err != nil {
				return out, err
			}
		}
	}
	blocked, err := tx.lastDispatcherBlocked(dispatcherID)
	if err != nil {
		return out, err
	}
	if blocked && !revoked {
		return out, &LastDispatcherError{}
	}
	// The stop transition below calls failover for the stopped state; using
	// the same marker here (the revision the stop will write) keeps the pair
	// close at one failover event and one notice, never a second empty one.
	// A dispatcher already stopped has already used stop:<rev>.
	marker := ""
	if desired != "stopped" {
		marker = fmt.Sprintf("stop:%d", rev+1)
	}
	stopDispatcher := func() error {
		actorKind := "user"
		var isAgent int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE id=?)`, actor).Scan(&isAgent); err != nil {
			return err
		}
		if isAgent == 1 {
			actorKind = "agent"
		}
		stopCard, err := tx.setAgentDesired(dispatcherID, actorKind, actor, "stopped", rev, false, false)
		if err != nil {
			return err
		}
		out.Controls = append(out.Controls, stopCard)
		return nil
	}
	// On a track close the dispatcher's stop runs first so setAgentDesired
	// settles its own open items before the empty failover marker is written;
	// the marker is the same stop:<rev+1> the transition uses, so the failover
	// call below is idempotent.
	if trackClose != nil && desired != "stopped" {
		if err := stopDispatcher(); err != nil {
			return out, err
		}
	}
	failover, err := tx.failoverDispatcherLocked(dispatcherID, "pair_close", marker)
	if err != nil {
		return out, err
	}
	out.Failover = failover
	// Stop the dispatcher if it is still active/paused: its track is closing.
	if desired != "stopped" && trackClose == nil {
		if err := stopDispatcher(); err != nil {
			return out, err
		}
	}
	routingIDs, err := tx.routingRoomsForDispatcher(dispatcherID)
	if err != nil {
		return out, err
	}
	if preferredRoutingRoom != "" {
		// A dispatcher can own more than one routing room. The room route names
		// which one the caller is closing; keep it first so the answer, notice
		// link and event name the requested room.
		for _, id := range routingIDs {
			if id != preferredRoutingRoom {
				continue
			}
			ordered := make([]string, 0, len(routingIDs))
			ordered = append(ordered, preferredRoutingRoom)
			for _, other := range routingIDs {
				if other != preferredRoutingRoom {
					ordered = append(ordered, other)
				}
			}
			routingIDs = ordered
			break
		}
	}
	for _, roomID := range routingIDs {
		if out.RoutingRoomID == "" {
			out.RoutingRoomID = roomID
		}
		var lifecycle string
		var roomRev int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle,lifecycle_rev FROM room WHERE id=?`, roomID).Scan(&lifecycle, &roomRev); err != nil {
			return out, err
		}
		if lifecycle == "open" {
			controls, err := tx.beginRoomCloseWithPermission(roomID, actor, roomRev, false, false, "")
			if err != nil {
				return out, err
			}
			out.Controls = append(out.Controls, controls...)
			if err := tx.finalizeRoutingRoomClosedTx(roomID, projectID); err != nil {
				return out, err
			}
		} else if lifecycle == "closing" {
			if err := tx.finalizeRoutingRoomClosedTx(roomID, projectID); err != nil {
				return out, err
			}
		}
		// Release the owner's home and owner reference so no closed routing
		// room strands the dispatcher or keeps a stale track owner.
		if _, err := tx.Exec(`UPDATE agent SET home_room_id=NULL WHERE id=? AND home_room_id=?`, dispatcherID, roomID); err != nil {
			return out, err
		}
		if _, err := tx.Exec(`UPDATE room SET assigner_agent_id=NULL WHERE id=?`, roomID); err != nil {
			return out, err
		}
		// Clearing the owner is an ownership change too: the room falls to the
		// lead, and older assignment evidence stops routing wakes to it.
		if err := tx.bumpAssignerChangedSeq("room", `id=?`, roomID); err != nil {
			return out, err
		}
	}
	// Audit notice in the lead's room.
	leadID, err := tx.healthyLeadForFailover(projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	noticeRoom, err := tx.leadNoticeRoom(projectID, leadID)
	if err != nil {
		return out, err
	}
	if noticeRoom != "" {
		routingHistory := "the routing room history is kept"
		if len(routingIDs) > 1 {
			routingHistory = "the routing room histories are kept"
		}
		body := fmt.Sprintf("Dispatcher @%s and its track closed (%s). Its task rooms, workers and open items failed over to the lead; %s.", dispatcherID, actor, routingHistory)
		summary := "Dispatcher track closed"
		if trackClose != nil {
			body = fmt.Sprintf("Dispatcher @%s's track #%s was closed by @%s: %d task room(s), %d worker(s), %d open item(s) and %d stall round(s) moved to @%s's track #%s. %s.",
				dispatcherID, out.RoutingRoomID, actor, trackClose.rooms, trackClose.agents, trackClose.items, trackClose.rounds,
				trackClose.targetID, trackClose.targetRoomID, routingHistory)
			summary = "Dispatcher track closed into target track"
		}
		msg := Message{RoomID: noticeRoom, AuthorKind: "system", AuthorID: "system", Body: body, Summary: summary, OnlyTargets: []string{}}
		if out.RoutingRoomID != "" {
			msg.SummaryLink = "/#" + out.RoutingRoomID
		}
		notice, err := tx.InsertMessage(msg)
		if err != nil {
			return out, err
		}
		out.NoticeMessageID = notice.ID
		if leadID != "" && trackClose == nil {
			if _, err := tx.InsertNote(Note{AgentID: leadID, MessageID: notice.ID, RoomID: noticeRoom, WakeReason: "dispatcher_pair_closed"}); err != nil {
				return out, err
			}
		}
	}
	eventPayload := map[string]string{
		"dispatcher_id":     dispatcherID,
		"routing_room_id":   out.RoutingRoomID,
		"lead_id":           leadID,
		"actor":             actor,
		"notice_message_id": out.NoticeMessageID,
	}
	if trackClose != nil {
		eventPayload["target_dispatcher_id"] = trackClose.targetID
		eventPayload["target_routing_room_id"] = trackClose.targetRoomID
		eventPayload["trigger"] = "track_close"
	}
	event, err := tx.AppendEvent(Event{Kind: "dispatcher_pair_closed", ProjectID: projectID, RoomID: out.RoutingRoomID, AgentID: dispatcherID,
		PayloadJSON: payloadJSON(eventPayload)})
	if err != nil {
		return out, err
	}
	out.EventID = event.ID
	return out, nil
}

// CloseDispatcherPair closes one dispatcher pair by its dispatcher id, in one
// transaction, and advances the closed routing room to closed. It is the one
// pair operation used by the person close route, the lead close tool and
// DELETE of the agent.
func (s *Store) CloseDispatcherPair(ctx context.Context, dispatcherID, actor string) error {
	_, err := s.CloseDispatcherPairDetailed(ctx, dispatcherID, actor)
	return err
}

// CloseDispatcherPairDetailed is CloseDispatcherPair returning the updated
// room, controls and audit details for HTTP/tool responses.
func (s *Store) CloseDispatcherPairDetailed(ctx context.Context, dispatcherID, actor string) (DispatcherPairClose, error) {
	var out DispatcherPairClose
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		out, err = tx.closeDispatcherPairLocked(dispatcherID, actor, false, "", nil)
		return err
	})
	if err != nil {
		return out, err
	}
	if out.RoutingRoomID != "" {
		room, err := s.RoomByID(ctx, out.RoutingRoomID)
		if err != nil {
			return out, err
		}
		out.Room = room
	}
	return out, nil
}

// CloseDispatcherPairForRoom closes the pair of the routing room's owner in
// one transaction; a routing room without a dispatcher owner is closed
// immediately with its history kept (never removed).
func (s *Store) CloseDispatcherPairForRoom(ctx context.Context, roomID, actor string, rev int64) (DispatcherPairClose, error) {
	var out DispatcherPairClose
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		out, err = tx.closeDispatcherPairForRoomLocked(roomID, actor, rev)
		if err != nil {
			return err
		}
		if out.RoutingRoomID != "" {
			room, err := tx.roomByID(out.RoutingRoomID)
			if err != nil {
				return err
			}
			out.Room = room
		}
		return nil
	})
	return out, err
}

// routeHandoffToLeadRoom records a handoff from a task room whose owner is
// unavailable or not a member (the lead is kept out of task rooms) in the
// lead's home room, with a link to the source room.
func (tx *Tx) routeHandoffToLeadRoom(roomID, authorID string, message *Message) error {
	var kind, lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind,lifecycle FROM room WHERE id=?`, roomID).Scan(&kind, &lifecycle); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if kind != "task" || lifecycle != "open" {
		return nil
	}
	var projectID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM room WHERE id=?`, roomID).Scan(&projectID); err != nil {
		return err
	}
	if projectID == AgentDMProjectID {
		return nil
	}
	owner := ""
	if message != nil {
		resolved, err := tx.handoffOwner(roomID, authorID, message.ReplyTo, message.SourceOutID)
		if err != nil {
			return err
		}
		owner = resolved
	} else {
		resolved, err := ownerOfRoom(tx.ctx, tx.tx, roomID)
		if err != nil {
			return err
		}
		owner = resolved
	}
	leadID, err := tx.healthyLeadForFailover(projectID, "")
	if err != nil {
		return err
	}
	if owner == "" || owner == authorID {
		owner = leadID
	}
	if owner == "" {
		return nil
	}
	ok, err := tx.healthyManager(owner, true)
	if err != nil {
		return err
	}
	if !ok {
		owner = leadID
	}
	if owner == "" || owner == authorID {
		return nil
	}
	var member int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, owner).Scan(&member); err != nil {
		return err
	}
	if member > 0 {
		return nil
	}
	dest, err := tx.leadNoticeRoom(projectID, owner)
	if err != nil || dest == "" || dest == roomID {
		return err
	}
	notice, err := tx.InsertMessage(Message{RoomID: dest, AuthorKind: "system", AuthorID: "system",
		Body:    fmt.Sprintf("@%s handed off in #%s; its owner @%s is not in that room.", authorID, roomID, owner),
		Summary: "Handoff from a task room with no live owner", SummaryLink: "/#" + roomID, OnlyTargets: []string{}})
	if err != nil {
		return err
	}
	_, err = tx.InsertNote(Note{AgentID: owner, MessageID: notice.ID, RoomID: dest, WakeReason: "handoff"})
	return err
}

// resumeDispatcherTrackOpen refuses resuming a dispatcher whose track room is
// closed (or removed): its pair was closed explicitly and resume must not
// revive it. A stop without a pair close leaves the track open (ownership may
// have moved to the lead), so resume is allowed and never retakes ownership.
func (tx *Tx) resumeDispatcherTrackOpen(agentID string) error {
	var roleKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, agentID).Scan(&roleKey); err != nil {
		return err
	}
	if roleKey != "dispatcher" {
		return nil
	}
	var total int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room WHERE project_id=(SELECT project_id FROM agent WHERE id=?) AND assigner_agent_id=? AND `+routingRoomKeySQL("team_flow_room_key")+` AND lifecycle='open'`, agentID, agentID).Scan(&total); err != nil {
		return err
	}
	if total > 0 {
		return nil
	}
	var closed int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT CASE WHEN EXISTS(
		SELECT 1 FROM event WHERE kind='dispatcher_pair_closed' AND json_extract(payload_json,'$.dispatcher_id')=?
	) THEN 1 ELSE 0 END`, agentID).Scan(&closed); err != nil {
		return err
	}
	if closed > 0 {
		return ErrTrackClosed
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room WHERE project_id=(SELECT project_id FROM agent WHERE id=?) AND assigner_agent_id IS NULL AND `+routingRoomKeySQL("team_flow_room_key")+` AND lifecycle='closed' AND EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=room.id AND m.member_kind='agent' AND m.member_id=?)`, agentID, agentID).Scan(&closed); err != nil {
		return err
	}
	if closed > 0 {
		return ErrTrackClosed
	}
	return nil
}

// ErrTrackClosed refuses resuming a dispatcher whose track was closed.
var ErrTrackClosed = errors.New("track_closed")

// ErrRoutingRoomExists refuses creating a second open routing room with the
// same routing-<name> key in one project.
var ErrRoutingRoomExists = errors.New("routing_room_exists")

// RoutingRoomTitle reports whether a task-room title names a routing room
// (routing or routing-<name>): agents' create_room refuses such titles, because
// routing rooms are made by team setup and the lead's dispatcher track tools.
func RoutingRoomTitle(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	if t == routingRoomKey {
		return true
	}
	_, ok := routingRoomKeyFromTitle(t)
	return ok
}

// ErrTrackRequired refuses an omitted track in open_dispatcher_track when the
// default track's name routing is held by a room that is not closed.
var ErrTrackRequired = errors.New("track_required")

// ErrInvalidTrack refuses a runtime track argument that names no routing room.
var ErrInvalidTrack = errors.New("invalid_track")

const runtimeTrackRule = "a track is routing or routing-<name>, or a bare <name> (lowercase letters, digits, - and _, 1-32 characters, no leading or trailing -)"

type invalidTrackError struct{}

func (invalidTrackError) Error() string        { return runtimeTrackRule }
func (invalidTrackError) Is(target error) bool { return target == ErrInvalidTrack }

// NormalizeRuntimeTrack normalizes the track argument of open_dispatcher_track:
// trim and lowercase; empty stays empty (resolved in the spawn transaction);
// routing stays routing; routing-<name> stays; a bare <name> gets the routing-
// prefix. It is a pure function of its input, so a keyed retry can be checked
// before the replay lookup and take the same digest.
func NormalizeRuntimeTrack(raw string) (string, error) {
	return normalizeRuntimeTrack(raw)
}

func normalizeRuntimeTrack(raw string) (string, error) {
	track := strings.ToLower(strings.TrimSpace(raw))
	if track == "" || track == routingRoomKey {
		return track, nil
	}
	if strings.HasPrefix(track, routingRoomKeyPrefix) {
		if key, ok := routingRoomKeyFromTitle(track); ok {
			return key, nil
		}
		return "", invalidTrackError{}
	}
	if key, ok := routingRoomKeyFromTitle(routingRoomKeyPrefix + track); ok {
		return key, nil
	}
	return "", invalidTrackError{}
}

// resolveRuntimeTrack resolves an empty track inside the spawn transaction: it
// names routing while no room of that key is open or closing, and is refused
// with ErrTrackRequired otherwise. CreateRoom's uniqueness check then runs with
// the same lifecycle<>'closed' predicate.
func (tx *Tx) resolveRuntimeTrack(projectID, raw string) (string, error) {
	track, err := normalizeRuntimeTrack(raw)
	if err != nil {
		return "", err
	}
	if track != "" {
		return track, nil
	}
	var held bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room WHERE project_id=? AND team_flow_room_key=? AND lifecycle<>'closed')`, projectID, routingRoomKey).Scan(&held); err != nil {
		return "", err
	}
	if held {
		return "", ErrTrackRequired
	}
	return routingRoomKey, nil
}

// dispatcherTrackFlowError refuses open_dispatcher_track unless the flow has
// dispatchers as a core role (leader-dispatcher). The same error is raised by
// the spawn transaction and by the preflight the spawn route runs after the
// idempotency replay lookup, so a new request answers team_flow_rule before it
// asks for a role default pool.
func dispatcherTrackFlowError(flowKey string) error {
	t, ok := teamFlowTemplate(flowKey)
	if !ok || flowKey == "" || flowKey == "custom" || !flowAllows(t.CoreRoles, "dispatcher") {
		detail := "this project's flow has no dispatcher role; choose the leader-dispatcher flow or team setup first"
		if ok && flowKey != "" && flowKey != "custom" {
			detail = fmt.Sprintf("in the %s flow a dispatcher is not a core role; open_dispatcher_track needs a flow with dispatchers", flowKey)
		}
		return &TeamFlowRuleError{Detail: detail}
	}
	return nil
}

// DispatcherTrackFlowRule runs dispatcherTrackFlowError against the project's
// stored flow; the spawn route calls it after a keyed replay was ruled out.
func (s *Store) DispatcherTrackFlowRule(ctx context.Context, projectID string) error {
	if err := s.checkTxReentry(ctx); err != nil {
		return err
	}
	var flowKey string
	if err := s.readDB.QueryRowContext(ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return err
	}
	return dispatcherTrackFlowError(flowKey)
}

// openRoutingTrackRoom creates a new routing room in the spawn transaction:
// the actor must be an active lead, the flow must have dispatchers as a core
// role, and the room is created unowned (SkipOwnerInference) so the new
// dispatcher's seat claims it. The room is a task room under home with purpose
// general, key and title track.
func (tx *Tx) openRoutingTrackRoom(anchorRoomID, actorID, rawTrack string) (Room, string, error) {
	var projectID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM room WHERE id=?`, anchorRoomID).Scan(&projectID); err != nil {
		return Room{}, "", err
	}
	var desired string
	var lead int
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired,r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.id=? AND a.project_id=? AND a.revoked_at IS NULL`, actorID, projectID).Scan(&desired, &lead)
	if errors.Is(err, sql.ErrNoRows) {
		return Room{}, "", ErrForbidden
	}
	if err != nil {
		return Room{}, "", err
	}
	if lead == 0 || desired != "active" {
		return Room{}, "", ErrForbidden
	}
	var flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return Room{}, "", err
	}
	if err := dispatcherTrackFlowError(flowKey); err != nil {
		return Room{}, "", err
	}
	track, err := tx.resolveRuntimeTrack(projectID, rawTrack)
	if err != nil {
		return Room{}, "", err
	}
	var homeID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' ORDER BY created_at,id LIMIT 1`, projectID).Scan(&homeID); err != nil {
		return Room{}, "", err
	}
	room, err := tx.CreateRoom(Room{ProjectID: projectID, ParentID: homeID, Kind: "task", Title: track, Purpose: RoomPurposeGeneral, TeamFlowRoomKey: track, CreatedBy: actorID, SkipOwnerInference: true})
	if err != nil {
		return Room{}, "", err
	}
	if err := tx.AddMember(room.ID, "agent", actorID); err != nil {
		return Room{}, "", err
	}
	return room, track, nil
}

// routingRoomKeyFromTitle recognizes the hard routing prefix routing-<name>
// with a slug-like suffix.
func routingRoomKeyFromTitle(title string) (string, bool) {
	t := strings.ToLower(strings.TrimSpace(title))
	if !strings.HasPrefix(t, routingRoomKeyPrefix) || len(t) > len(routingRoomKeyPrefix)+32 {
		return "", false
	}
	suffix := strings.TrimPrefix(t, routingRoomKeyPrefix)
	if suffix == "" || suffix[0] == '-' || suffix[len(suffix)-1] == '-' {
		return "", false
	}
	for _, r := range suffix {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return "", false
		}
	}
	return t, true
}

// seatNewDispatcherForSpawn seats a new dispatcher in an existing routing room
// that no other dispatcher owns or occupies: an explicit routing room the spawn
// names first, else the project's sole unowned routing room. It never guesses
// among several unowned rooms and never shares another dispatcher's room; it
// returns "" when no room can be seated.
func (tx *Tx) seatNewDispatcherForSpawn(projectID, dispatcherID, preferredRoomID string) (string, error) {
	type candidate struct {
		id, key, title, purpose string
		assigner                sql.NullString
	}
	read := func(query string, args ...any) ([]candidate, error) {
		rows, err := tx.tx.QueryContext(tx.ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.key, &c.title, &c.purpose, &c.assigner); err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, rows.Err()
	}
	rooms, err := read(`SELECT id,COALESCE(team_flow_room_key,''),title,purpose,assigner_agent_id FROM room
		WHERE project_id=? AND lifecycle='open' AND kind='task' AND `+routingRoomKeySQL("team_flow_room_key")+`
		ORDER BY id`, projectID)
	if err != nil {
		return "", err
	}
	claim := func(id string) (string, error) {
		result, err := tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=? AND (assigner_agent_id IS NULL OR assigner_agent_id=?)`, dispatcherID, id, dispatcherID)
		if err != nil {
			return "", err
		}
		if claimed, _ := result.RowsAffected(); claimed > 0 {
			// A fresh claim is an ownership change: assignment evidence older
			// than it stops routing wakes to the previous owner.
			if err := tx.bumpAssignerChangedSeq("room", `id=?`, id); err != nil {
				return "", err
			}
		}
		if err := tx.AddMember(id, "agent", dispatcherID); err != nil {
			return "", err
		}
		return id, nil
	}
	free := func(c candidate) (bool, error) {
		if c.assigner.Valid && c.assigner.String != dispatcherID {
			return false, nil
		}
		var other int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member m JOIN agent a ON a.id=m.member_id JOIN role r ON r.id=a.role_id
			WHERE m.room_id=? AND m.member_kind='agent' AND m.left_at IS NULL AND a.revoked_at IS NULL AND r.role_key='dispatcher' AND a.id<>?`, c.id, dispatcherID).Scan(&other); err != nil {
			return false, err
		}
		return other == 0, nil
	}
	if preferredRoomID != "" {
		for _, c := range rooms {
			if c.id == preferredRoomID {
				ok, err := free(c)
				if err != nil {
					return "", err
				}
				if ok {
					return claim(c.id)
				}
				break
			}
		}
	}
	var freeRooms []candidate
	unowned := 0
	for _, c := range rooms {
		ok, err := free(c)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		freeRooms = append(freeRooms, c)
		if !c.assigner.Valid || c.assigner.String == "" {
			unowned++
		}
	}
	if unowned != 1 {
		// No explicit routing room and no sole unowned one: never guess among
		// several; a dispatcher never shares another's routing room.
		return "", nil
	}
	return claim(freeRooms[0].id)
}

// routingRoomKeyFromRoom returns the canonical routing key of a room from its
// stored flow key.
func routingRoomKeyFromRoom(kind, key, title, purpose string) string {
	if flowRoomKind(kind, key, title, purpose) != "routing" {
		return ""
	}
	return strings.ToLower(key)
}

// closeDispatcherPairForRoomLocked resolves the routing room's owner
// dispatcher and closes that pair inside the caller's transaction.
func (tx *Tx) closeDispatcherPairForRoomLocked(roomID, actor string, rev int64) (DispatcherPairClose, error) {
	var projectID, kind, key, title, purpose, lifecycle string
	var owner sql.NullString
	var currentRev int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,COALESCE(team_flow_room_key,''),title,COALESCE(purpose,''),assigner_agent_id,lifecycle,lifecycle_rev FROM room WHERE id=?`, roomID).
		Scan(&projectID, &kind, &key, &title, &purpose, &owner, &lifecycle, &currentRev); err != nil {
		return DispatcherPairClose{}, err
	}
	if flowRoomKind(kind, key, title, purpose) != "routing" {
		return DispatcherPairClose{}, ErrFlowRoom
	}
	if err := tx.roomClosePermission(projectID, roomID, kind, actor); err != nil {
		return DispatcherPairClose{}, err
	}
	if rev != currentRev {
		return DispatcherPairClose{}, &StaleRoomRevError{Rev: currentRev}
	}
	dispatcherID := ""
	if owner.Valid && owner.String != "" {
		var isDispatcher int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND r.role_key='dispatcher' AND a.revoked_at IS NULL)`, owner.String).Scan(&isDispatcher); err != nil {
			return DispatcherPairClose{}, err
		}
		if isDispatcher == 1 {
			dispatcherID = owner.String
		}
	}
	if dispatcherID == "" {
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id JOIN room_member m ON m.member_id=a.id AND m.member_kind='agent' AND m.room_id=? AND m.left_at IS NULL
			WHERE r.role_key='dispatcher' AND a.revoked_at IS NULL ORDER BY a.id LIMIT 1`, roomID).Scan(&dispatcherID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return DispatcherPairClose{}, err
		}
	}
	out := DispatcherPairClose{ProjectID: projectID, DispatcherID: dispatcherID, RoutingRoomID: roomID}
	if dispatcherID == "" {
		// An unowned routing room has no pair to fail over; it still closes
		// with its history kept.
		if lifecycle == "open" {
			settled, err := tx.beginRoomCloseWithPermission(roomID, actor, currentRev, false, false, "")
			if err != nil {
				return DispatcherPairClose{}, err
			}
			out.Controls = append(out.Controls, settled...)
			if err := tx.finalizeRoutingRoomClosedTx(roomID, projectID); err != nil {
				return DispatcherPairClose{}, err
			}
		}
		return out, nil
	}
	closed, err := tx.closeDispatcherPairLocked(dispatcherID, actor, true, roomID, nil)
	if err != nil {
		return DispatcherPairClose{}, err
	}
	return closed, nil
}

// RoomCloseHomeSlugs lists active lead or dispatcher slugs whose home is the
// room and whose resume a close would refuse (the person close route guard).
func (s *Store) RoomCloseHomeSlugs(ctx context.Context, room Room) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.slug FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.home_room_id=? AND a.project_id=? AND a.revoked_at IS NULL AND a.desired<>'stopped'
		AND r.role_key IN ('leader','dispatcher') ORDER BY a.slug`, room.ID, room.ProjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var slugs []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return nil, err
		}
		slugs = append(slugs, slug)
	}
	return slugs, rows.Err()
}
