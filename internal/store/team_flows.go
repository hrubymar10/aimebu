package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type FlowRoom struct {
	Key        string `json:"key"`
	Title      string `json:"title"`
	Kind       string `json:"kind"`
	Restricted bool   `json:"restricted"`
}
type FlowDiagramRoom struct {
	Key   string   `json:"key"`
	Label string   `json:"label"`
	Roles []string `json:"roles"`
}
type FlowEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}
type FlowJoinRule struct {
	RoomKind     string   `json:"room_kind"`
	AllowedRoles []string `json:"allowed_roles"`
}
type FlowSpawnRule struct {
	ActorRole    string   `json:"actor_role"`
	AllowedRoles []string `json:"allowed_roles"`
}
type TeamFlowTemplate struct {
	Key            string `json:"key"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	Recommendation string `json:"recommendation"`
	Diagram        struct {
		Rooms []FlowDiagramRoom `json:"rooms"`
		Edges []FlowEdge        `json:"edges"`
	} `json:"diagram"`
	Rooms             []FlowRoom        `json:"rooms"`
	JoinRules         []FlowJoinRule    `json:"join_rules"`
	SpawnRules        []FlowSpawnRule   `json:"spawn_rules"`
	RoleTextOverrides map[string]string `json:"role_text_overrides"`
	AutoJoinRoles     []string          `json:"auto_join_roles"`
	CoreRoles         []string          `json:"core_roles"`
	GrantRoles        []string          `json:"grant_roles"`
}
type FlowConflict struct {
	AgentID         string `json:"agent_id"`
	Slug            string `json:"slug"`
	RoleKey         string `json:"role_key"`
	RoleLabel       string `json:"role_label"`
	RoomID          string `json:"room_id"`
	RoomTitle       string `json:"room_title"`
	Reason          string `json:"reason"`
	SuggestedAction string `json:"suggested_action"`
}
type FlowRemoval struct {
	AgentID string `json:"agent_id"`
	RoomID  string `json:"room_id"`
}
type TeamFlowState struct {
	Key           string           `json:"key"`
	Rev           int64            `json:"rev"`
	ReviewPending bool             `json:"review_pending"`
	Template      TeamFlowTemplate `json:"template"`
	Conflicts     []FlowConflict   `json:"conflicts"`
}
type TeamFlowPreview struct {
	Key                      string                     `json:"key"`
	CreateRooms              []FlowRoom                 `json:"create_rooms"`
	PreservedRestrictedRooms []FlowPreservedRestriction `json:"preserved_restricted_rooms"`
	RoleChanges              []any                      `json:"role_changes"`
	Conflicts                []FlowConflict             `json:"conflicts"`
}
type FlowPreservedRestriction struct {
	RoomID string `json:"room_id"`
	Title  string `json:"title"`
}
type TeamFlowApplied struct {
	Key           string         `json:"key"`
	Rev           int64          `json:"rev"`
	ReviewPending bool           `json:"review_pending"`
	CreatedRooms  []Room         `json:"created_rooms"`
	Conflicts     []FlowConflict `json:"conflicts"`
}

var ErrTeamFlowRule = errors.New("team flow rule forbids this action")
var ErrTeamFlowRev = errors.New("team flow revision changed")
var ErrTeamFlowSelection = errors.New("selected room membership is no longer a conflict")

// TeamFlowRuleError is a team_flow_rule refusal that names what the caller can
// do instead: the roles its flow lets it spawn and the rooms each may join, or
// the roles the target room admits. It wraps ErrTeamFlowRule, so every
// errors.Is(ErrTeamFlowRule) check keeps working; the server handlers prefer
// the detail over the generic sentinel text.
type TeamFlowRuleError struct{ Detail string }

func (e *TeamFlowRuleError) Error() string { return e.Detail }
func (e *TeamFlowRuleError) Unwrap() error { return ErrTeamFlowRule }

// flowRoomKindsFor lists the room kinds the template's join rules admit a role
// into, in the template's order.
func flowRoomKindsFor(t TeamFlowTemplate, role string) []string {
	var kinds []string
	for _, rule := range t.JoinRules {
		if flowAllows(rule.AllowedRoles, role) {
			kinds = append(kinds, rule.RoomKind)
		}
	}
	return kinds
}

// flowKindsText renders room kinds for an error: "general or task rooms" for
// two, the one kind for one, and "no room" for none.
func flowKindsText(kinds []string) string {
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		switch kind {
		case "home":
			parts = append(parts, "the home room")
		case "task":
			parts = append(parts, "task rooms")
		case "research":
			parts = append(parts, "research rooms")
		default:
			parts = append(parts, kind)
		}
	}
	switch len(parts) {
	case 0:
		return "no room"
	case 1:
		return parts[0]
	default:
		return strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
	}
}

// flowSpawnRuleDetail describes what actorRole may spawn under the flow and
// where each role may join, so a refused spawn names an action the caller can
// take. Consecutive roles the flow sends to the same rooms are grouped, as in
// "in the leader-workers flow a leader may spawn worker, reviewer (into general
// or task rooms)"; a role the flow does not offer at all is named as the
// project owner's flow choice, never as a change the spawning caller could
// make.
func flowSpawnRuleDetail(t TeamFlowTemplate, actorRole, targetRole string) string {
	var parts []string
	for _, rule := range t.SpawnRules {
		if rule.ActorRole != actorRole {
			continue
		}
		for start := 0; start < len(rule.AllowedRoles); {
			kinds := flowKindsText(flowRoomKindsFor(t, rule.AllowedRoles[start]))
			end := start + 1
			for end < len(rule.AllowedRoles) && flowKindsText(flowRoomKindsFor(t, rule.AllowedRoles[end])) == kinds {
				end++
			}
			group := strings.Join(rule.AllowedRoles[start:end], ", ")
			if kinds == "no room" {
				parts = append(parts, group)
			} else {
				parts = append(parts, fmt.Sprintf("%s (into %s)", group, kinds))
			}
			start = end
		}
	}
	var detail string
	if len(parts) == 0 {
		detail = fmt.Sprintf("in the %s flow a %s may not spawn agents", t.Key, actorRole)
	} else {
		detail = fmt.Sprintf("in the %s flow a %s may spawn %s", t.Key, actorRole, strings.Join(parts, ", "))
	}
	for _, other := range TeamFlowTemplates() {
		if other.Key == t.Key || other.Key == "custom" {
			continue
		}
		if flowActorRole(other, actorRole) && flowAllows(spawnRuleRoles(other, actorRole), targetRole) {
			return detail + fmt.Sprintf("; %s is not available in this project's flow; the project owner chooses the flow", targetRole)
		}
	}
	return detail + fmt.Sprintf("; no flow lets a %s spawn %s", actorRole, targetRole)
}

// spawnRuleRoles collects the roles one actor role may spawn in a template.
func spawnRuleRoles(t TeamFlowTemplate, actorRole string) []string {
	for _, rule := range t.SpawnRules {
		if rule.ActorRole == actorRole {
			return rule.AllowedRoles
		}
	}
	return nil
}

// flowJoinRuleDetail describes who may join a room kind the refused role may
// not, so a refused join or spawn-into names the room's actual rule. Example:
// "in the leader-dispatcher flow a worker may not join the home room; it
// admits leader".
func flowJoinRuleDetail(t TeamFlowTemplate, roomKind, role string) string {
	rule, ok := flowJoinRule(t, roomKind)
	if !ok {
		return fmt.Sprintf("in the %s flow a %s may not join %s; the flow defines no %s rooms", t.Key, role, flowRoomKindSingular(roomKind), roomKind)
	}
	admits := strings.Join(rule.AllowedRoles, ", ")
	if admits == "" {
		admits = "no role"
	}
	return fmt.Sprintf("in the %s flow a %s may not join %s; it admits %s", t.Key, role, flowRoomKindSingular(roomKind), admits)
}

// flowJoinRefusalDetail builds the join refusal for a flow key, falling back to
// the generic sentinel text for a flow the templates do not know.
func flowJoinRefusalDetail(flowKey, roomKind, role string) string {
	if t, ok := teamFlowTemplate(flowKey); ok {
		return flowJoinRuleDetail(t, roomKind, role)
	}
	return "this team flow does not allow that role in this room"
}

// flowRoomKindSingular names one room kind in an error: "a task room",
// "the home room", "general".
func flowRoomKindSingular(kind string) string {
	switch kind {
	case "home":
		return "the home room"
	case "task":
		return "a task room"
	case "research":
		return "a research room"
	default:
		return kind
	}
}

func TeamFlowTemplates() []TeamFlowTemplate {
	base := TeamFlowTemplate{Key: "leader-workers", Label: "Leader and workers", Description: "The leader plans with you and manages workers and reviewers.", Recommendation: "Recommended for small to medium projects."}
	base.Rooms = []FlowRoom{{Key: "home", Title: "Home", Kind: "home"}, {Key: "general", Title: "general", Kind: "task"}}
	base.Diagram.Rooms = []FlowDiagramRoom{{"home", "Home", []string{"leader"}}, {"general", "General and tasks", []string{"leader", "worker", "reviewer"}}}
	base.Diagram.Edges = []FlowEdge{{"home", "general"}}
	base.JoinRules = []FlowJoinRule{{"home", []string{"leader"}}, {"general", []string{"leader", "worker", "reviewer"}}, {"task", []string{"leader", "worker", "reviewer"}}}
	base.SpawnRules = []FlowSpawnRule{{"leader", []string{"worker", "reviewer"}}}
	base.AutoJoinRoles = []string{"leader"}
	base.CoreRoles = []string{"leader"}
	base.GrantRoles = []string{"leader"}
	base.RoleTextOverrides = map[string]string{
		"leader": councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nGeneral is the shared room for project announcements and coordination. Keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + compactLeadGuidance,
	}
	routed := TeamFlowTemplate{Key: "leader-dispatcher", Label: "Leader and dispatcher", Description: "The leader writes specs; the dispatcher runs workers and reviews.", Recommendation: "Recommended for large projects; the dispatcher handles routing so the leader's context stays lean."}
	routed.Rooms = []FlowRoom{{Key: "home", Title: "Home", Kind: "home"}, {Key: "routing", Title: "routing", Kind: "task", Restricted: true}, {Key: "general", Title: "general", Kind: "task"}}
	routed.Diagram.Rooms = []FlowDiagramRoom{{"home", "Home", []string{"leader"}}, {"routing", "Routing", []string{"leader", "dispatcher"}}, {"general", "General and tasks", []string{"leader", "dispatcher", "worker", "reviewer"}}}
	routed.Diagram.Edges = []FlowEdge{{"home", "routing"}, {"routing", "general"}}
	// A researcher (read-only, on demand) may be spawned by the leader and by the dispatcher, into general (where the leader can read its report)
	// or a task room.
	routed.JoinRules = []FlowJoinRule{{"home", []string{"leader"}}, {"routing", []string{"leader", "dispatcher"}}, {"general", []string{"leader", "dispatcher", "worker", "reviewer", "researcher"}}, {"research", []string{"leader", "dispatcher", "researcher"}}, {"task", []string{"dispatcher", "worker", "reviewer", "researcher"}}}
	routed.SpawnRules = []FlowSpawnRule{{"leader", []string{"dispatcher", "researcher"}}, {"dispatcher", []string{"worker", "reviewer", "researcher"}}}
	routed.AutoJoinRoles = []string{"leader", "dispatcher"}
	routed.CoreRoles = []string{"leader", "dispatcher"}
	routed.GrantRoles = []string{"leader", "dispatcher"}
	routed.RoleTextOverrides = map[string]string{
		"leader":     "You are the project leader. Talk with the human and write specifications with goal, acceptance criteria, constraints, base, priority, and the team: how many workers and whether a reviewer is needed. Hand each specification to the right track's routing room: one routing room per dispatcher, and a project may have several tracks (routing, routing-<name>). Do not spawn or manage workers and reviewers. " + dispatcherTrackLeaderRule + " Decide questions escalated by the dispatcher; each dispatcher works only in its own track and escalates to you in its own routing room. Report the outcome to the human in the home room. General is the shared room for project announcements and coordination; specs go through the right track's routing room and task work stays in task rooms.\n\n" + leadSafety + "\n\n" + roleCommunication + "\n\n" + researcherRuleLead + "\n\n" + compactLeadGuidance,
		"dispatcher": dispatcherTrackRoleIntro + " " + dispatcherMultiTrackRule + " " + dispatcherLeadChannelRule + " Spawn only the workers and reviewers called for by the specification or the leader. Add a reviewer only when the specification or leader asks for one; if the specification does not say, ask the leader in your own routing room before spawning a reviewer. General is the shared room for project announcements and coordination; specs go through the right track's routing room and task work stays in task rooms.\n\n" + roleSafety + "\n\n" + roleCommunication + "\n\n" + structuredApprovalRuleDispatcher + "\n\n" + councilDispatcherDuties + "\n\n" + resumeWorkerRule + "\n\n" + dispatcherPoolRule + "\n\n" + dispatcherReachRule + "\n\n" + compactDispatcherGuidance + "\n\n" + dispatcherSilentTurnRule,
	}
	custom := TeamFlowTemplate{Key: "custom", Label: "Custom", Description: "Keep the current rooms and role permissions.", Recommendation: "For setting up rooms and roles yourself."}
	custom.Rooms = []FlowRoom{}
	custom.Diagram.Rooms = []FlowDiagramRoom{}
	custom.Diagram.Edges = []FlowEdge{}
	custom.JoinRules = []FlowJoinRule{}
	custom.SpawnRules = []FlowSpawnRule{}
	custom.AutoJoinRoles = []string{"leader"}
	custom.CoreRoles = []string{"leader"}
	custom.GrantRoles = []string{"leader", "dispatcher"}
	custom.RoleTextOverrides = map[string]string{}
	advised := TeamFlowTemplate{Key: "leader-advisor", Label: "Leader and advisor", Description: "A fast leader runs the work and consults a stronger advisor for plans and decisions.", Recommendation: "Recommended when a fast, cheaper leader should get a stronger model's judgment on key decisions."}
	advised.Rooms = []FlowRoom{{Key: "home", Title: "Home", Kind: "home"}, {Key: "advice", Title: "advice", Kind: "task", Restricted: true}, {Key: "general", Title: "general", Kind: "task"}}
	advised.Diagram.Rooms = []FlowDiagramRoom{{"home", "Home", []string{"leader", "advisor"}}, {"advice", "Advice", []string{"leader", "advisor"}}, {"general", "General and tasks", []string{"leader", "advisor", "worker", "reviewer"}}}
	advised.Diagram.Edges = []FlowEdge{{"home", "advice"}, {"advice", "general"}}
	advised.JoinRules = []FlowJoinRule{{"home", []string{"leader", "advisor"}}, {"advice", []string{"leader", "advisor"}}, {"general", []string{"leader", "advisor", "worker", "reviewer"}}, {"task", []string{"leader", "worker", "reviewer"}}}
	advised.SpawnRules = []FlowSpawnRule{{"leader", []string{"worker", "reviewer"}}}
	advised.AutoJoinRoles = []string{"leader", "advisor"}
	advised.CoreRoles = []string{"leader", "advisor"}
	advised.GrantRoles = []string{"leader"}
	advised.RoleTextOverrides = map[string]string{
		"leader":  councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nConsult the advisor in advice before writing a plan for a non-trivial task, making a consequential decision about behavior, data, spend, or irreversible operations, after two failed attempts at the same problem, and before handing a large change to the human. Each consult must state the goal, current state, options considered, a concrete question, and relevant message IDs. Decide cosmetic and routine matters yourself. Report the advisor's input to the human only when it changed the plan. Ask for a review of the final handoff only when needed. General is the shared project room; keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + compactLeadGuidance,
		"advisor": advisorRoleBodyFor(advised) + "\n\n" + roleSafety + "\n\n" + roleCommunication,
	}
	combined := TeamFlowTemplate{Key: "leader-advisor-dispatcher", Label: "Leader, advisor and dispatcher", Description: "The leader writes specs and consults an advisor; the dispatcher runs workers and reviews.", Recommendation: "Recommended for large projects that also want a stronger model's judgment on plans and decisions."}
	combined.Rooms = []FlowRoom{{Key: "home", Title: "Home", Kind: "home"}, {Key: "routing", Title: "routing", Kind: "task", Restricted: true}, {Key: "advice", Title: "advice", Kind: "task", Restricted: true}, {Key: "general", Title: "general", Kind: "task"}}
	combined.Diagram.Rooms = []FlowDiagramRoom{{"home", "Home", []string{"leader"}}, {"routing", "Routing", []string{"leader", "dispatcher"}}, {"advice", "Advice", []string{"leader", "advisor"}}, {"general", "General and tasks", []string{"leader", "dispatcher", "worker", "reviewer"}}}
	combined.Diagram.Edges = []FlowEdge{{"home", "routing"}, {"home", "advice"}, {"routing", "general"}, {"advice", "general"}}
	combined.JoinRules = []FlowJoinRule{{"home", []string{"leader", "advisor"}}, {"routing", []string{"leader", "dispatcher"}}, {"advice", []string{"leader", "advisor"}}, {"general", []string{"leader", "dispatcher", "worker", "reviewer", "researcher"}}, {"research", []string{"leader", "dispatcher", "researcher"}}, {"task", []string{"dispatcher", "worker", "reviewer", "researcher"}}}
	combined.SpawnRules = []FlowSpawnRule{{"leader", []string{"dispatcher", "researcher"}}, {"dispatcher", []string{"worker", "reviewer", "researcher"}}}
	combined.AutoJoinRoles = []string{"leader", "dispatcher", "advisor"}
	combined.CoreRoles = []string{"leader", "dispatcher", "advisor"}
	combined.GrantRoles = []string{"leader", "dispatcher"}
	combined.RoleTextOverrides = map[string]string{
		"leader":     "You are the project leader. Talk with the human and write specifications with goal, acceptance criteria, constraints, base, priority, and the team: how many workers and whether a reviewer is needed. Hand each specification to the right track's routing room: one routing room per dispatcher, and a project may have several tracks (routing, routing-<name>). Do not spawn or manage workers and reviewers. " + dispatcherTrackLeaderRule + " Each dispatcher works only in its own track and escalates blockers and decisions to you in its own routing room; report the outcome to the human in the home room. Consult the advisor in advice before writing a plan for a non-trivial task, making a consequential decision about behavior, data, spend, or irreversible operations, after two failed attempts at the same problem, and before handing a large change to the human. Each consult must state the goal, current state, options considered, a concrete question, and relevant message IDs. Decide cosmetic and routine matters yourself. Report the advisor's input to the human only when it changed the plan. Ask for a review of the final handoff only when needed. Only you may consult the advisor; dispatchers and workers cannot. General is the shared room for project announcements and coordination; specs go through the right track's routing room and task work stays in task rooms.\n\n" + leadSafety + "\n\n" + roleCommunication + "\n\n" + researcherRuleLead + "\n\n" + compactLeadGuidance,
		"advisor":    advisorRoleBodyFor(combined) + " Only the leader consults you; dispatchers and workers cannot, and you stay out of routing, general and task rooms." + "\n\n" + roleSafety + "\n\n" + roleCommunication,
		"dispatcher": routed.RoleTextOverrides["dispatcher"],
	}
	return []TeamFlowTemplate{base, routed, advised, combined, custom}
}

func teamFlowTemplate(key string) (TeamFlowTemplate, bool) {
	for _, t := range TeamFlowTemplates() {
		if t.Key == key {
			return t, true
		}
	}
	return TeamFlowTemplate{}, false
}

func flowCoreRole(flowKey, roleKey string, lead bool, cardinality string) bool {
	if flowKey == "" || flowKey == "custom" {
		return lead && cardinality == "singleton"
	}
	flow, ok := teamFlowTemplate(flowKey)
	if !ok {
		return lead && cardinality == "singleton"
	}
	return flowAllows(flow.CoreRoles, roleKey)
}

// flowHasCoreRole reports whether a named template lists roleKey among its
// core roles. Unknown and custom flows have none of the flow-specific roles.
func flowHasCoreRole(flowKey, roleKey string) bool {
	flow, ok := teamFlowTemplate(flowKey)
	return ok && flowKey != "custom" && flowAllows(flow.CoreRoles, roleKey)
}

// meteredLiveAgents counts only roles that consume the project's worker and
// reviewer slots. The caller supplies the flow read in the same transaction.
func meteredLiveAgents(ctx context.Context, db rowQuerier, projectID, excludeID, flowKey string) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT r.role_key,r.cap_is_lead,r.cardinality FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.id<>? AND a.revoked_at IS NULL
		AND (a.desired!='stopped' OR a.observed!='stopped')`, projectID, excludeID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var roleKey, cardinality string
		var lead bool
		if err := rows.Scan(&roleKey, &lead, &cardinality); err != nil {
			return 0, err
		}
		if !flowCoreRole(flowKey, roleKey, lead, cardinality) {
			count++
		}
	}
	return count, rows.Err()
}

func flowAllows(roles []string, role string) bool {
	for _, allowed := range roles {
		if allowed == role || allowed == "reviewer" && (role == "sec-reviewer" || role == "test-reviewer" || role == "ux-reviewer") {
			return true
		}
	}
	return false
}

func flowActorRole(t TeamFlowTemplate, role string) bool {
	for _, rule := range t.SpawnRules {
		if rule.ActorRole == role {
			return true
		}
	}
	return false
}

func flowManages(key, role string, lead, spawn bool) bool {
	if key == "" || key == "custom" {
		return lead
	}
	t, ok := teamFlowTemplate(key)
	return ok && spawn && flowActorRole(t, role)
}

func (tx *Tx) flowAutoJoin(projectID, role string, lead bool, roomKind, roomKey string) (bool, error) {
	var key string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&key); err != nil {
		return false, err
	}
	if key == "" || key == "custom" {
		return lead, nil
	}
	t, ok := teamFlowTemplate(key)
	if !ok {
		return false, nil
	}
	hasDispatcher, hasAdvisor := flowAllows(t.CoreRoles, "dispatcher"), flowAllows(t.CoreRoles, "advisor")
	if role == "dispatcher" && hasDispatcher {
		// All dispatchers may share general; a routing room admits only the
		// dispatcher that owns it (autoJoinRoutingAllowed checks the owner).
		return roomKind == "routing" || isRoutingRoomKey(roomKey) || roomKey == "general", nil
	}
	if role == "advisor" && hasAdvisor {
		if hasDispatcher {
			return roomKey == "advice", nil
		}
		return roomKey == "advice" || roomKey == "general", nil
	}
	if role == "leader" && hasDispatcher && hasAdvisor {
		return roomKind == "home" || roomKind == "routing" || isRoutingRoomKey(roomKey) || roomKey == "advice" || roomKey == "general", nil
	}
	if role == "leader" && hasAdvisor {
		return roomKind == "home" || roomKey == "advice" || roomKey == "general", nil
	}
	return flowAllows(t.AutoJoinRoles, role), nil
}

// flowActionRuleDetail names the action refused by a non-spawn agent tool.
// The same spawn rules govern who may manage an existing target.
func flowActionRuleDetail(t TeamFlowTemplate, actorRole, targetRole, action string) string {
	roles := targetRole + "s"
	if targetRole == "" {
		roles = "agents"
	}
	detail := fmt.Sprintf("in the %s flow a %s may not %s %s", t.Key, actorRole, action, roles)
	var allowed []string
	for _, rule := range t.SpawnRules {
		if flowAllows(rule.AllowedRoles, targetRole) {
			allowed = append(allowed, rule.ActorRole)
		}
	}
	if len(allowed) == 0 {
		return detail + "; this flow does not allow that action for " + roles
	}
	var alternatives []string
	for _, role := range allowed {
		alternatives = append(alternatives, fmt.Sprintf("a %s may %s %s", role, action, roles))
	}
	return detail + "; " + strings.Join(alternatives, ", ")
}

func (tx *Tx) flowActorMayTarget(projectID, actorID, targetRole, action string) error {
	var key, actorRole string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT p.team_flow_key,r.role_key FROM project p JOIN agent a ON a.project_id=p.id JOIN role r ON r.id=a.role_id WHERE p.id=? AND a.id=?`, projectID, actorID).Scan(&key, &actorRole); err != nil {
		return err
	}
	if key == "" || key == "custom" {
		return nil
	}
	t, ok := teamFlowTemplate(key)
	if !ok {
		return ErrTeamFlowRule
	}
	for _, rule := range t.SpawnRules {
		if rule.ActorRole == actorRole && flowAllows(rule.AllowedRoles, targetRole) {
			return nil
		}
	}
	if action == "spawn" {
		return &TeamFlowRuleError{Detail: flowSpawnRuleDetail(t, actorRole, targetRole)}
	}
	return &TeamFlowRuleError{Detail: flowActionRuleDetail(t, actorRole, targetRole, action)}
}

// flowActorMayTargetAgent is flowActorMayTarget for an existing agent. An
// actor that may manage agents under the current flow also keeps authority
// over agents it spawned and agents whose home room it created, even when the
// flow's spawn rules would not let it target that role. This keeps a leader's
// pre-switch workers stoppable after a switch to the dispatcher flow, and lets
// a coordinator wind down the task rooms it opened.
func (tx *Tx) flowActorMayTargetAgent(projectID, actorID, targetID, targetRole, action string) error {
	err := tx.flowActorMayTarget(projectID, actorID, targetRole, action)
	if !errors.Is(err, ErrTeamFlowRule) {
		return err
	}
	owner, qerr := ownerOfAgent(tx.ctx, tx.tx, targetID)
	if qerr != nil {
		return qerr
	}
	if owner == actorID {
		return nil
	}
	var homeRoom string
	if qerr := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(home_room_id,'') FROM agent WHERE id=? AND project_id=?`, targetID, projectID).Scan(&homeRoom); qerr != nil {
		return qerr
	}
	if homeRoom != "" {
		roomOwner, qerr := ownerOfRoom(tx.ctx, tx.tx, homeRoom)
		if qerr != nil {
			return qerr
		}
		if roomOwner == actorID {
			return nil
		}
	}
	return err
}
func flowRoomKind(kind, key, title, purpose string) string {
	if kind == "home" {
		return "home"
	}
	if isRoutingRoomKey(key) {
		return "routing"
	}
	if key == "advice" {
		return "advice"
	}
	if key == "general" || title == GeneralRoomTitle {
		return "general"
	}
	if purpose == RoomPurposeResearch {
		return "research"
	}
	return "task"
}

// flowJoinRule is the template's join rule for a room kind. A research room
// follows the task rule in a flow that has no research rule of its own.
func flowJoinRule(t TeamFlowTemplate, roomKind string) (FlowJoinRule, bool) {
	for _, rule := range t.JoinRules {
		if rule.RoomKind == roomKind {
			return rule, true
		}
	}
	if roomKind == "research" {
		return flowJoinRule(t, "task")
	}
	return FlowJoinRule{}, false
}

// flowAdvisorInGeneral reports whether a template's join rules admit the
// advisor to general. Texts that name general for the advisor follow this
// rule, not the presence of a dispatcher role.
func flowAdvisorInGeneral(t TeamFlowTemplate) bool {
	rule, ok := flowJoinRule(t, "general")
	return ok && flowAllows(rule.AllowedRoles, "advisor")
}

// advisorRoleBodyFor keeps the advisor's wake clause aligned with the
// template's join rules: general appears only when the advisor may join it.
func advisorRoleBodyFor(t TeamFlowTemplate) string {
	if flowAdvisorInGeneral(t) {
		return advisorRoleBody
	}
	return strings.Replace(advisorRoleBody, advisorWakeGeneral, advisorWakeAdviceOnly, 1)
}

func (tx *Tx) flowJoinAllowed(projectID, roomKind, role string) (bool, error) {
	var key string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&key); err != nil {
		return false, err
	}
	t, ok := teamFlowTemplate(key)
	if !ok || key == "custom" || key == "" {
		return true, nil
	}
	if rule, ok := flowJoinRule(t, roomKind); ok {
		return flowAllows(rule.AllowedRoles, role), nil
	}
	return false, nil
}

func (s *Store) TeamFlowState(ctx context.Context, projectID, userID string) (TeamFlowState, error) {
	role, err := s.UserProjectRole(ctx, userID, projectID)
	if err != nil {
		return TeamFlowState{}, err
	}
	var out TeamFlowState
	err = s.db.QueryRowContext(ctx, `SELECT team_flow_key,team_flow_rev,team_flow_review_pending FROM project WHERE id=? AND system=0`, projectID).Scan(&out.Key, &out.Rev, &out.ReviewPending)
	if err != nil {
		return out, err
	}
	if out.Key != "" {
		out.Template, _ = teamFlowTemplate(out.Key)
	}
	out.Conflicts, err = flowConflicts(ctx, s.db, projectID, out.Template)
	if err != nil {
		return out, err
	}
	if role == "viewer" {
		visible := out.Conflicts[:0]
		for _, conflict := range out.Conflicts {
			if err := s.UserRoomAccess(ctx, userID, conflict.RoomID); err == nil {
				visible = append(visible, conflict)
			} else if !errors.Is(err, ErrForbidden) {
				return out, err
			}
		}
		out.Conflicts = visible
	}
	return out, nil
}

func (s *Store) PreviewTeamFlow(ctx context.Context, projectID, userID, key string, tracks ...string) (TeamFlowPreview, error) {
	role, err := s.UserProjectRole(ctx, userID, projectID)
	if err != nil {
		return TeamFlowPreview{}, err
	}
	if role == "viewer" {
		return TeamFlowPreview{}, ErrForbidden
	}
	if archived, err := s.ArchivedScope(ctx, userID, "project", projectID); err != nil {
		return TeamFlowPreview{}, err
	} else if archived {
		return TeamFlowPreview{}, ErrProjectArchived
	}
	t, ok := teamFlowTemplate(key)
	if !ok {
		return TeamFlowPreview{}, fmt.Errorf("unknown team flow %q", key)
	}
	out := TeamFlowPreview{Key: key, CreateRooms: []FlowRoom{}, PreservedRestrictedRooms: []FlowPreservedRestriction{}, RoleChanges: []any{}, Conflicts: []FlowConflict{}}
	conflicts, err := flowConflicts(ctx, s.db, projectID, t)
	if err != nil {
		return out, err
	}
	out.Conflicts = conflicts
	rows, err := s.db.QueryContext(ctx, `SELECT id,title FROM room WHERE project_id=? AND restricted=1 ORDER BY created_at,id`, projectID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var room FlowPreservedRestriction
		if err := rows.Scan(&room.RoomID, &room.Title); err != nil {
			rows.Close()
			return out, err
		}
		out.PreservedRestrictedRooms = append(out.PreservedRestrictedRooms, room)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	for _, room := range flowRoomSpecsForTracks(t, tracks) {
		if room.Key == "home" {
			continue
		}
		id, err := flowReuseRoomID(ctx, s.db, projectID, room)
		if err != nil {
			return out, err
		}
		if id == "" {
			out.CreateRooms = append(out.CreateRooms, room)
		}
	}
	return out, nil
}

// flowReuseRoomID chooses the same existing room for preview, conflicts, and
// apply. An explicit template key wins over a coincidental title match.
func flowReuseRoomID(ctx context.Context, db rowQuerier, projectID string, spec FlowRoom) (string, error) {
	var id string
	var err error
	if isRoutingRoomKey(spec.Key) {
		// A flow's routing spec reuses only the room with that exact key (or
		// its own title), never an arbitrary routing-* room of another
		// dispatcher's track: the bare routing key is not a wildcard.
		err = db.QueryRowContext(ctx, `SELECT id FROM room WHERE project_id=? AND lifecycle='open' AND kind<>'dm'
			AND (team_flow_room_key=? OR title=?)
			ORDER BY CASE WHEN team_flow_room_key=? THEN 0 ELSE 1 END,created_at,id LIMIT 1`,
			projectID, spec.Key, spec.Title, spec.Key).Scan(&id)
	} else {
		err = db.QueryRowContext(ctx, `SELECT id FROM room WHERE project_id=? AND lifecycle='open' AND kind<>'dm'
			AND (team_flow_room_key=? OR title=?)
			ORDER BY CASE WHEN team_flow_room_key=? THEN 0 ELSE 1 END,created_at,id LIMIT 1`,
			projectID, spec.Key, spec.Title, spec.Key).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func flowConflicts(ctx context.Context, db rowQuerier, projectID string, t TeamFlowTemplate) ([]FlowConflict, error) {
	out := []FlowConflict{}
	if t.Key == "custom" || t.Key == "" {
		return out, nil
	}
	selectedRooms := make(map[string]string, len(t.Rooms))
	for _, spec := range t.Rooms {
		if spec.Key == "home" {
			continue
		}
		id, err := flowReuseRoomID(ctx, db, projectID, spec)
		if err != nil {
			return out, err
		}
		selectedRooms[spec.Key] = id
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT a.id,a.slug,ro.role_key,ro.label,r.id,r.kind,r.team_flow_room_key,r.title,r.purpose FROM agent a
		JOIN role ro ON ro.id=a.role_id JOIN room_member m ON m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL
		JOIN room r ON r.id=m.room_id WHERE a.project_id=? AND r.lifecycle='open' AND r.kind<>'dm' AND a.revoked_at IS NULL ORDER BY a.slug,r.title,r.id`, projectID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, slug, role, roleLabel, roomID, kind, key, title, purpose string
		if err := rows.Scan(&id, &slug, &role, &roleLabel, &roomID, &kind, &key, &title, &purpose); err != nil {
			return out, err
		}
		selector := flowRoomKind(kind, key, title, purpose)
		if isRoutingRoomKey(key) {
			selector = "routing"
		}
		if kind != "home" {
			for _, spec := range t.Rooms {
				if spec.Key != "home" && roomID == selectedRooms[spec.Key] {
					selector = spec.Key
					break
				}
			}
		}
		allowed := false
		if rule, ok := flowJoinRule(t, selector); ok {
			allowed = flowAllows(rule.AllowedRoles, role)
		}
		if !allowed {
			out = append(out, FlowConflict{AgentID: id, Slug: slug, RoleKey: role, RoleLabel: roleLabel, RoomID: roomID, RoomTitle: title, Reason: "role " + role + " is not allowed in " + title, SuggestedAction: "Remove from this room when applying"})
		}
	}
	return out, rows.Err()
}

func (s *Store) ApplyTeamFlow(ctx context.Context, projectID, userID, key string, rev int64, removals []FlowRemoval) (TeamFlowApplied, error) {
	if _, ok := teamFlowTemplate(key); !ok {
		return TeamFlowApplied{}, fmt.Errorf("unknown team flow %q", key)
	}
	role, err := s.UserProjectRole(ctx, userID, projectID)
	if err != nil {
		return TeamFlowApplied{}, err
	}
	if role == "viewer" {
		return TeamFlowApplied{}, ErrForbidden
	}
	var out TeamFlowApplied
	err = s.Tx(ctx, func(tx *Tx) error {
		var err error
		var current string
		_ = tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&current)
		out, err = tx.applyTeamFlow(projectID, userID, key, rev, removals)
		if err != nil || current == key {
			return err
		}
		rooms := []string{}
		for _, room := range out.CreatedRooms {
			rooms = append(rooms, room.Title)
		}
		return tx.postFlowNotice(projectID, flowChangedBody(current, key, nil, nil, rooms))
	})
	return out, err
}

// applyTeamFlow runs inside the caller's transaction so initial setup can
// commit the flow, defaults, settings, and agents together. When it keys an
// ordinary existing room as a flow room, it applies the seat rule to the
// agents already seated there through reseatExistingFlowRoomSeats (below).

// reseatExistingFlowRoomSeats applies the seat rule (Tx.setFlowRoomHome) to every live agent of the project already actively seated in
// a room the flow just keyed: the seat already exists, so no join fires and the seat rule would otherwise never run for it. The same
// eligibility as migration 160: not revoked, not stopped. The home room itself is not keyed by the flow (its key is empty), so the seat
// rule's own checks decide whether a seat is a coordinator's flow seat.
func (tx *Tx) reseatExistingFlowRoomSeats(roomID, projectID string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.member_id FROM room_member m JOIN agent a ON a.id=m.member_id
		JOIN role ro ON ro.id=a.role_id
		WHERE m.room_id=? AND m.member_kind='agent' AND m.left_at IS NULL
			AND a.project_id=? AND a.revoked_at IS NULL AND a.desired<>'stopped'
			AND (ro.cap_is_lead=1 OR ro.role_key='dispatcher')`, roomID, projectID)
	if err != nil {
		return err
	}
	var seated []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		seated = append(seated, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var routing bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT `+routingRoomKeySQL("r.team_flow_room_key")+` FROM room r WHERE r.id=?`, roomID).Scan(&routing); err != nil {
		return err
	}
	if routing {
		for _, id := range seated {
			var dispatcher bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND r.role_key='dispatcher')`, id).Scan(&dispatcher); err != nil {
				return err
			}
			if dispatcher {
				if _, err := tx.claimUnownedRoutingRoom(roomID, projectID, id); err != nil {
					return err
				}
			}
		}
	}
	for _, id := range seated {
		if err := tx.setFlowRoomHome(roomID, id); err != nil {
			return err
		}
	}
	if routing {
		for _, id := range seated {
			var dispatcher bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND r.role_key='dispatcher')`, id).Scan(&dispatcher); err != nil {
				return err
			}
			if dispatcher {
				if err := tx.adoptUnownedTrack(projectID, id); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (tx *Tx) applyTeamFlow(projectID, userID, key string, rev int64, removals []FlowRemoval) (TeamFlowApplied, error) {
	return tx.applyTeamFlowTracks(projectID, userID, key, rev, removals, nil, true)
}

// applyTeamFlowTracks applies the flow's rooms (with tracks for a setup or a
// migration that adds dispatcher tracks). seatSoleDispatcher says whether the
// project's single dispatcher may take the single open routing room now: a
// flow switch seats an existing dispatcher, while a setup or migration whose
// dispatcher is spawned afterwards leaves the room unowned for its spawn's
// seat (and a migration with a live dispatcher must never hand the new track
// to the old one).
func (tx *Tx) applyTeamFlowTracks(projectID, userID, key string, rev int64, removals []FlowRemoval, tracks []string, seatSoleDispatcher bool) (TeamFlowApplied, error) {
	var out TeamFlowApplied
	err := func() error {
		if err := tx.refuseArchived(projectID); err != nil {
			return err
		}
		var current string
		var currentRev int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key,team_flow_rev FROM project WHERE id=? AND system=0`, projectID).Scan(&current, &currentRev); err != nil {
			return err
		}
		if currentRev != rev {
			return ErrTeamFlowRev
		}
		out = TeamFlowApplied{Key: key, Rev: rev + 1, CreatedRooms: []Room{}, Conflicts: []FlowConflict{}}
		if _, err := tx.Exec(`UPDATE project SET team_flow_key=?,team_flow_rev=?,team_flow_review_pending=0 WHERE id=?`, key, out.Rev, projectID); err != nil {
			return err
		}
		t, _ := teamFlowTemplate(key)
		conflicts, err := flowConflicts(tx.ctx, tx.tx, projectID, t)
		if err != nil {
			return err
		}
		available := make(map[FlowRemoval]bool, len(conflicts))
		for _, conflict := range conflicts {
			available[FlowRemoval{AgentID: conflict.AgentID, RoomID: conflict.RoomID}] = true
		}
		selected := make(map[FlowRemoval]bool, len(removals))
		for _, removal := range removals {
			if !available[removal] || selected[removal] {
				return ErrTeamFlowSelection
			}
			selected[removal] = true
			if _, err := tx.Exec(`UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, timestamp(), removal.RoomID, removal.AgentID); err != nil {
				return err
			}
		}
		for _, conflict := range conflicts {
			if !selected[FlowRemoval{AgentID: conflict.AgentID, RoomID: conflict.RoomID}] {
				out.Conflicts = append(out.Conflicts, conflict)
			}
		}
		for _, spec := range flowRoomSpecsForTracks(t, tracks) {
			if spec.Key == "home" {
				continue
			}
			id, err := flowReuseRoomID(tx.ctx, tx.tx, projectID, spec)
			if err != nil {
				return err
			}
			if id != "" {
				if _, err := tx.Exec(`UPDATE room SET team_flow_room_key=?,restricted=restricted OR ?,purpose=CASE WHEN ? THEN 'general' ELSE purpose END WHERE id=?`, spec.Key, spec.Restricted, flowRoomIsGeneral(spec.Key), id); err != nil {
					return err
				}
				// A routing room stays unowned until its own dispatcher takes
				// the seat: the flow apply never hands it to the project's
				// existing dispatcher, whose spawn for a new track would
				// otherwise die on the routing-room owner check. The seat
				// paths (spawn's seat, a dispatcher's join claim, the sole
				// dispatcher's adoption) assign the owner.
				// Keying an existing room makes it the flow room of the role it now belongs to: every live agent already seated there
				// applies the seat rule (Tx.setFlowRoomHome), so a dispatcher seated in a room the apply turns into the keyed routing
				// room is re-homed there instead of keeping a task-room home that bulk control would miss.
				if err := tx.reseatExistingFlowRoomSeats(id, projectID); err != nil {
					return err
				}
				continue
			}
			var homeID string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' ORDER BY created_at,id LIMIT 1`, projectID).Scan(&homeID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			purpose := RoomPurposeTask
			if flowRoomIsGeneral(spec.Key) {
				purpose = RoomPurposeGeneral
			}
			room, err := tx.CreateRoom(Room{ProjectID: projectID, ParentID: homeID, Kind: spec.Kind, Title: spec.Title, CreatedBy: userID, Purpose: purpose})
			if err != nil {
				return err
			}
			flowOwner := ""
			if purpose != RoomPurposeGeneral && !isRoutingRoomKey(spec.Key) {
				flowOwner, err = tx.inferTaskRoomOwner(projectID, userID, spec.Kind, purpose, spec.Title)
				if err != nil {
					return err
				}
			}
			if err := tx.bumpAssignerChangedSeq("room", `id=?`, room.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE room SET team_flow_room_key=?,restricted=?,assigner_agent_id=? WHERE id=?`, spec.Key, spec.Restricted, nullableString(flowOwner), room.ID); err != nil {
				return err
			}
			room.TeamFlowRoomKey = spec.Key
			room.Restricted = spec.Restricted
			out.CreatedRooms = append(out.CreatedRooms, room)
		}
		if key != "custom" {
			rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind<>'dm'`, projectID)
			if err != nil {
				return err
			}
			var rooms []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				rooms = append(rooms, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			if seatSoleDispatcher {
				// A flow switch seats the dispatcher it already has: the sole
				// dispatcher takes the single open routing room before the
				// joins below, so its own auto-join admits it.
				if err := tx.ensureRoutingRoomOwnerFor(projectID); err != nil {
					return err
				}
			}
			for _, roomID := range rooms {
				if err := tx.joinLeadsToRoom(roomID, projectID); err != nil {
					return err
				}
			}
		}
		_, err = tx.AppendEvent(Event{Kind: "project_updated", ProjectID: projectID, PayloadJSON: payloadJSON(map[string]string{"project_id": projectID, "actor_id": userID})})
		return err
	}()
	return out, err
}

// flowRoomIsGeneral says whether a team flow's room key names a project-wide or coordination room (general, routing or advice), which has
// the general purpose rather than being a task room.
func flowRoomIsGeneral(key string) bool {
	return key == "general" || isRoutingRoomKey(key) || key == "advice"
}
