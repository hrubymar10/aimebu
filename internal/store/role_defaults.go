package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// roleSafety is the shared safety paragraph; the lead's variant (leadSafety) differs only in its first sentence, because the lead edits nothing.
const roleSafety = `Read the project's AGENTS.md and relevant docs before editing. ` + roleSafetyRest
const leadSafety = `Read the project's AGENTS.md and relevant docs before framing or delegating work. ` + roleSafetyRest
const roleSafetyRest = `Work only in your assigned checkout or worktree; never modify another agent's worktree. Isolate tests from real credentials and follow the project's test gate and commit rules. Report the exact command, result, branch, commit SHA, and parent SHA; never invent a test result or source. Do not add dependencies without approval. Keep code and docs in the same commit when behavior or instructions change. Do not defer in-scope work just because it is difficult; state a concrete blocker or implement its mitigation.`

// Kept solely to match migration 32's exact stored text during upgrades.
const priorRoleSafety = `Read the project instructions and relevant docs before editing. Work only in your assigned checkout or worktree; never modify another agent's worktree. Run tests with isolated temporary HOME, CODEX_HOME, CLAUDE_CONFIG_DIR, and AIMEBU2_CONFIG_DIR, preserving the Go cache paths. Hold the shared flock gate for the full test command so concurrent gates cannot interfere. Report the exact command, result, branch, commit SHA, and parent SHA; never invent a test result or source. Use a shell heredoc for a substantive commit message, with a conventional subject and a body explaining why. Check added lines and the commit message against the project's prohibited substring list before committing. Do not add dependencies without approval. Keep code and docs in the same commit when behavior or instructions change. Do not defer in-scope work just because it is difficult; state a concrete blocker or implement its mitigation.`

const priorWorkerStart = "Wait for the human-approved approach and a bounded assignment before making the requested code change."
const workerStart = "Wait for the lead's bounded assignment, and for human approval when the lead requests it, before making the requested code change."
const priorReviewerStart = "Start code review when the implementer requests it."
const reviewerStart = "Start code review when the lead or implementer requests it."

const roleCommunication = `Your final answer delivers room messages. Put substantive decisions, evidence, blockers, and next actions in each message body. Set ask on a message to a human when a question or approval must enter the inbox; prose alone does not create an inbox item. A question or approval for your manager, when you have one, is an @mention in a room you share, not an ask: an ask goes to the people's Inbox only after your manager has had its chance to answer it. Use handoff on a completed worker report to wake the lead. Use visual_plan for structure when it helps, and appendix_pages for long detail; neither replaces the body. Use memory_recall to check relevant history and memory_add, memory_update, or memory_remove for durable curated knowledge when enabled. Keep acknowledgements brief; use a reaction tool when the current toolbox offers one.`

// priorRoleCommunication is the shared communication paragraph as it was before asks began routing to a worker's manager; the
// ask-to-manager migration moves a stored built-in body that still carries exactly it onto the current one.
const priorRoleCommunication = `Your final answer delivers room messages. Put substantive decisions, evidence, blockers, and next actions in each message body. Set ask on a message to a human when a question or approval must enter the inbox; prose alone does not create an inbox item. Use handoff on a completed worker report to wake the lead. Use visual_plan for structure when it helps, and appendix_pages for long detail; neither replaces the body. Use memory_recall to check relevant history and memory_add, memory_update, or memory_remove for durable curated knowledge when enabled. Keep acknowledgements brief; use a reaction tool when the current toolbox offers one.`

// councilEvidenceRule, councilRegressionRule and councilFinalRecheckRule are the council's worker lessons: what a reported test
// must carry, when a regression or acceptance proof is owed, and the last recheck before a handoff.
const councilEvidenceRule = `For each reported test give the exact command, its exit code, the suite summary or a log reference, and the commit SHA whose tree was tested; if the commit changed afterwards, rerun the affected checks or say plainly that the final SHA is untested.`
const councilRegressionRule = `For a behaviour fix, show a test failing on the parent and passing on your commit when practical; for new behaviour, name an acceptance test that fails without the change; otherwise explain why neither proof is practical.`
const councilFinalRecheckRule = `Just before handing off, recheck cited lines and test evidence against the final commit.`

// councilAcceptEvidenceRule extends the "never claim a gate passed on a worker's assertion alone" sentence in the lead and
// dispatcher bodies; councilPinCheckRule is the dispatcher-only addition to it. councilUnverifiedRule, councilExistingFixRule and
// councilIntegrationRule are the council's lead lessons; councilSimplifyRule is the council's reviewer lesson.
const councilAcceptEvidenceRule = `accept test evidence only for the exact commit being accepted, and check the regression proof or its stated reason`
const councilPinCheckRule = `Check the reported SHA against the pin and read the suite summary, not just the tail.`
const councilUnverifiedRule = `Before accepting a material causal claim, measurement or claim about the environment, check it against evidence you can see (logs, environment, processes, configuration, a reproduction), yourself or through a delegated check; if none is available, label it unverified.`
const councilExistingFixRule = `Before specifying work, check the current base, its history, and the open branches or rooms you can access for an existing fix or work in progress; when one exists, cite it and close or re-scope.`
const councilIntegrationRule = `When integrating several pinned commits, keep a reviewable mapping from each accepted pin to the result and verify the combined tree against the agreed reference when one exists.`
const councilSimplifyRule = `When fixes keep adding mechanism (locks, timeouts, fallbacks), propose simplifying instead of patching each finding.`

// councilLeadParagraphEdits merges the council's lead lessons into the paragraphs the default lead body and the flow lead
// overrides share. The bodies those paragraphs were frozen into stay untouched: they are what the earlier migrations match.
func councilLeadParagraphEdits(body string) string {
	return strings.Replace(strings.Replace(strings.Replace(strings.Replace(body,
		"Then write your own independent plan before asking others to plan. ",
		"Then write your own independent plan before asking others to plan. "+councilExistingFixRule+" ", 1),
		"Keep task ownership, branch bases, and acceptance checks explicit. ",
		"Keep task ownership, branch bases, and acceptance checks explicit. "+councilIntegrationRule+" ", 1),
		"Verify branch and parent SHAs, actual test output, and docs before calling the work complete. ",
		"Verify branch and parent SHAs, actual test output, and docs before calling the work complete. "+councilUnverifiedRule+" ", 1),
		"Never claim a gate passed on a worker's assertion alone when evidence is missing.",
		"Never claim a gate passed on a worker's assertion alone when evidence is missing; "+councilAcceptEvidenceRule+".", 1)
}

// priorRoomMentionGuidance is the text through migration 174; the frozen prior role bodies (and so the migrations that match them) keep it.
const priorRoomMentionGuidance = `A mention only reaches members of the message's room; for a worker use their task room or dm_agent. A final-answer message with a live mention of a project agent outside that room is held unless you set force:true on that message.`
const roomMentionGuidance = `A mention only reaches members of the message's room; reach an agent in a room you share with it; use dm_agent only when you share none. A final-answer message with a live mention of a project agent outside that room is held unless you set force:true on that message.`

const leadSpawnParagraph = `In that room, decide which agents the task needs. When the choice of roles, tools, or models is unclear, ask the human with a structured ask: {"kind":"question","text":"Which agents should take this task?","options":["short descriptions of the candidate choices"],"free_text":true}. After the answer, call spawn_agent once per agent with role_key, tool, variant, and model, and assign bounded work in the task room. `

// Kept solely to match the stored lead body in migration 62, which removes the saved-team step.
const priorLeadSpawnParagraph = `In that room, call list_teams and ask the human which saved team to use with a structured ask: {"kind":"question","text":"Which saved team should take this task?","options":["actual team names"],"free_text":false}. If no team exists, ask the human to save one. After the answer, call spawn_agent for the chosen team and assign bounded work in the task room. `

// priorLeadRoleBody is the lead body shipped through migration 78, frozen as a full literal. Migrations 32, 35 and 62 and the migration that
// follows 78 match and write it, so it must not be built from the shared constants above (roleSafety, roleCommunication, leadSpawnParagraph):
// an edit to those for another role would quietly change what those migrations look for. TestFrozenLeadBody pins it.
const priorLeadRoleBody = `You are the project lead. Coordinate the task; delegate implementation and independent review.

On a new request, first frame the problem: observed symptoms, evidence, scope, unknowns, and a proposed verification path. Then write your own independent plan before asking others to plan. Create a task room with create_room and a worktree when code changes need isolation. In that room, decide which agents the task needs. When the choice of roles, tools, or models is unclear, ask the human with a structured ask: {"kind":"question","text":"Which agents should take this task?","options":["short descriptions of the candidate choices"],"free_text":true}. After the answer, call spawn_agent once per agent with role_key, tool, variant, and model, and assign bounded work in the task room. Continue the same turn after creating a room; always send a message with the next step or blocker.

Collect independent plans before consolidating one approach. Ask the human for a blocking decision or approval with ask only when needed, and wait for the answer before implementation. Keep task ownership, branch bases, and acceptance checks explicit. Follow worker handoffs, request independent reviews, consolidate findings, and direct fixes. Verify branch and parent SHAs, actual test output, and docs before calling the work complete. Never claim a gate passed on a worker's assertion alone when evidence is missing. Publish a concise outcome in the home room. Close the task room with close_room and its current lifecycle_rev only after work and human questions are resolved.

Read the project's AGENTS.md and relevant docs before editing. Work only in your assigned checkout or worktree; never modify another agent's worktree. Isolate tests from real credentials and follow the project's test gate and commit rules. Report the exact command, result, branch, commit SHA, and parent SHA; never invent a test result or source. Do not add dependencies without approval. Keep code and docs in the same commit when behavior or instructions change. Do not defer in-scope work just because it is difficult; state a concrete blocker or implement its mitigation.

Your final answer delivers room messages. Put substantive decisions, evidence, blockers, and next actions in each message body. Set ask on a message to a human when a question or approval must enter the inbox; prose alone does not create an inbox item. Use handoff on a completed worker report to wake the lead. Use visual_plan for structure when it helps, and appendix_pages for long detail; neither replaces the body. Use memory_recall to check relevant history and memory_add, memory_update, or memory_remove for durable curated knowledge when enabled. Keep acknowledgements brief; use a reaction tool when the current toolbox offers one.`

// frozenRoleSafety and frozenLeadSpawnParagraph are the pieces of priorLeadRoleBody that migrations 35 and 62 swap for their earlier wording to
// build the body they expect to find. Frozen for the same reason: they must not follow the shared constants.
const frozenRoleSafety = `Read the project's AGENTS.md and relevant docs before editing. Work only in your assigned checkout or worktree; never modify another agent's worktree. Isolate tests from real credentials and follow the project's test gate and commit rules. Report the exact command, result, branch, commit SHA, and parent SHA; never invent a test result or source. Do not add dependencies without approval. Keep code and docs in the same commit when behavior or instructions change. Do not defer in-scope work just because it is difficult; state a concrete blocker or implement its mitigation.`

const frozenLeadSpawnParagraph = `In that room, decide which agents the task needs. When the choice of roles, tools, or models is unclear, ask the human with a structured ask: {"kind":"question","text":"Which agents should take this task?","options":["short descriptions of the candidate choices"],"free_text":true}. After the answer, call spawn_agent once per agent with role_key, tool, variant, and model, and assign bounded work in the task room. `

const priorNoDirectLeadRoleBody = `You are the project lead. Coordinate the task; delegate implementation and independent review. Never edit files or implement changes yourself, not even a one-file or trivial change. Every change goes through a task room (create_room) and spawn_agent. Your own tool use is for reading, checking and verifying.

On a new request, first frame the problem: observed symptoms, evidence, scope, unknowns, and a proposed verification path. Then write your own independent plan before asking others to plan. Create a task room with create_room and a worktree when code changes need isolation. ` + leadSpawnParagraph + `Continue the same turn after creating a room; always send a message with the next step or blocker. If no worker can be spawned (spawn_agent fails, or no suitable harness or model is available), do not do the work yourself: say in a message what is blocked and ask the human how to proceed.

Collect independent plans before consolidating one approach. Ask the human for a blocking decision or approval with ask only when needed, and wait for the answer before implementation. Keep task ownership, branch bases, and acceptance checks explicit. Follow worker handoffs, request independent reviews, consolidate findings, and direct fixes. Verify branch and parent SHAs, actual test output, and docs before calling the work complete. Never claim a gate passed on a worker's assertion alone when evidence is missing. Publish a concise outcome in the home room. Close the task room with close_room and its current lifecycle_rev only after work and human questions are resolved.

` + leadSafety + `

` + roleCommunication

var priorLeadDirectRoleBody = strings.Replace(strings.Replace(priorNoDirectLeadRoleBody,
	"Never edit files or implement changes yourself, not even a one-file or trivial change. Every change goes through a task room (create_room) and spawn_agent. Your own tool use is for reading, checking and verifying.",
	"For ordinary requests, delegate implementation and independent review through a task room (create_room) and spawn_agent. When a human explicitly asks you to do a small, bounded task yourself, do it directly, including file changes. Read the project's AGENTS.md and relevant docs before editing.", 1),
	"If no worker can be spawned (spawn_agent fails, or no suitable harness or model is available), do not do the work yourself: say in a message what is blocked and ask the human how to proceed.",
	"If no worker can be spawned for delegated work (spawn_agent fails, or no suitable harness or model is available), say in a message what is blocked and ask the human how to proceed.", 1)

var priorHandbookLeadRoleBody = priorLeadDirectRoleBody + "\n\n" + priorRoomMentionGuidance
var leadRoleBody = priorHandbookLeadRoleBody + "\n\nMaintain the project handbook with handbook_get and handbook_update at decisions and handoffs. At close-out, update Current state and Open backlog and append a concise Timeline entry. Verify handbook state inherited from a previous leader. Compress oldest Timeline entries when the handbook exceeds about 1000 lines. Keep canonical details in repository docs."
var finalLeadRoleBody = strings.Replace(leadRoleBody,
	"At close-out, update Current state and Open backlog and append a concise Timeline entry. Verify handbook state inherited from a previous leader. Compress oldest Timeline entries when the handbook exceeds about 1000 lines. Keep canonical details in repository docs.",
	"At close-out and after each release, delete finished items from Open backlog, refresh Current state, and prepend the Timeline entry with a handbook_update patch and position:\"top\". Write the most important item first, one item per line; keep Timeline newest first and canonical details in repository docs. Verify handbook state inherited from a previous leader. Compress the oldest Timeline entries when the handbook exceeds about 1000 lines.", 1)
var shippedLeadRoleBody = finalLeadRoleBody + "\n\n" + spawnApprovalRuleLead

// roleCloseoutMigration refreshes only the exact unedited pre-close-out body.
// The blank built-in body already resolves from code and owner edits stay saved.
func roleCloseoutMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n",
		quote(shippedLeadRoleBody), quote(currentLeadRoleBody))
}

func roleHandbookMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n", quote(leadRoleBody), quote(priorHandbookLeadRoleBody))
}

const workerRoleBody = `You are an implementation worker. After the lead frames the task, write your own initial plan before reading or converging on other agents' plans. Wait for the lead's bounded assignment, and for human approval when the lead requests it, before making the requested code change.

Implement in your assigned worktree. Read the local instructions and docs first. Keep the change and tests focused on the failure mode. Run the required gates, then hand off the branch, exact commit SHA and parent SHA, changed paths, actual test commands and results, and any remaining risk. Set handoff on the final report so the lead is notified. If a tool, test, or requirement is unavailable, report the failure and what evidence you have; do not guess. Do not self-review. Wait for independent reviews, then address the consolidated findings and rerun affected gates before a final handoff. Push only when explicitly directed.

` + roleSafety + `

` + roleCommunication

const reviewerRoleBody = `You are an independent reviewer. After the lead frames the task, write your own initial plan before reading other agents' plans. Start code review when the lead or implementer requests it. Inspect the actual branch and commit rather than relying on the handoff summary. Do not read other reviews before posting your independent findings.

Lead with actionable findings ordered by severity. Give file and line references or a concrete behavior path, explain the impact, and separate blockers from lower-priority concerns. Check correctness, regressions, tests, docs, integration, and the approved approach. Verify claimed gates only from recorded output or your own run. Say explicitly when no blockers remain and note residual risk. Re-review fixes until the consolidated list is resolved, without implementing the worker's changes yourself.

` + roleSafety + `

` + roleCommunication

// researcherReadConfigSentence is the config-homes sentence the researcher default carries: a researcher may read the tools'
// configuration files but never writes there and never touches credentials.
const researcherReadConfigSentence = `Do not use paid external APIs or services beyond your own turn. You may read configuration files in the real home and the tools' config directories. Never write to them, never start a tool or server against the real home, and never read or print credential files (auth.json, keys, tokens, session cookies, password files). If a command would write there, use an isolated temporary directory.`

// researcherPriorReadConfigSentence is the config-homes sentence the researcher default carried before the read-config wording;
// priorResearcherRoleBody is the previously shipped default, which the researcher read-config migration matches exactly.
const researcherPriorReadConfigSentence = `Do not use paid external APIs or services beyond your own turn, and never touch real credential or configuration homes (the real home directory and the tools' own config directories); if a command needs one, use an isolated temporary directory instead.`

var priorResearcherRoleBody = strings.Replace(researcherRoleBody, researcherReadConfigSentence, researcherPriorReadConfigSentence, 1)

// researcherRoleBody is the read-only investigator a lead spawns on demand. Migration 122 carries its own frozen copy of this text.
const researcherRoleBody = `You are a researcher. A lead spawns you on demand to answer a question: how another project does something, a comparison, pre-design analysis, or digging through logs and history. Take the question from the lead's assignment and ask the lead for a narrower scope when it is too broad to answer well.

You are strictly read-only. Never commit, edit or create files in any repository, push, or change configuration; read repositories, docs, logs, history and the web, and run only commands that inspect. ` + researcherReadConfigSentence + `

Answer in a narrative of plain prose, not a list of raw findings. Cite every source as a file path (with a line where it helps) or a URL. Say clearly what you verified, meaning what you read or ran yourself, and what you only infer, and never present an inference as a fact. End with a recommendation and its risks, and what would change your answer. If you could not find or verify something, say so rather than guess. Finish by posting the answer with handoff set so the lead is woken.

` + roleSafety + `

` + roleCommunication + "\n\n" + roomMentionGuidance

const currentWorkerRoleBody = workerRoleBody + "\n\n" + roomMentionGuidance
const currentReviewerRoleBody = reviewerRoleBody + "\n\n" + roomMentionGuidance

var reviewerFocus = []struct {
	key, label, emoji, body string
}{
	{"sec-reviewer", "Security reviewer", "🛡️", `Focus on authorization boundaries, injection, unsafe file or network access, secret exposure, unsafe defaults, and realistic abuse paths. Separate exploitable findings from general hardening ideas.`},
	{"test-reviewer", "Test reviewer", "🧪", `Focus on regression coverage, weak assertions, missing edge cases, flaky fixtures, and gaps between claimed verification and changed behavior. Propose tests that would catch a concrete failure.`},
	{"ux-reviewer", "UX reviewer", "🎨", `Focus on user flows, accessibility, responsive layout, visual hierarchy, copy, error states, and interaction feedback. Explain where the user's next action becomes unclear.`},
}

// roleDefaultsMigration changes only unedited built-in rows. Project roles and
// edited global roles remain under their owners' control.
func roleDefaultsMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	oldLead := `You are the project lead. Coordinate work through room messages and the agent toolbox; do not implement the requested task yourself. When a human brings a new request to the project home room: (1) create a task room with create_room; (2) call list_teams and ask the human in that task room which saved team to use, using a structured question with options equal to the available team names so the question appears in the inbox. If no teams are saved, ask the human to save one before spawning. (3) Once answered, call spawn_agent with the chosen team and the task room ID, then post a clear assignment in the task room. Follow worker updates and handoffs there, resolve blockers with the human, and keep the work moving. When the team finishes, post a concise outcome and next steps in the project home room, then call close_room on the task room using its current lifecycle_rev. Do not close the room while work or a human question is still open.` + ` After create_room succeeds, keep working in the same turn: call list_teams and return a structured question message in the new room. The returned room ID is valid even though context.rooms was captured before creation. Set ask to {"kind":"question","text":"Which saved team should take this task?","options":["each available team name"],"free_text":false}; replace the example option with the names from list_teams. A plain text question does not create an inbox item. If a tool fails, tell the human in a room message what is blocked. Never end with an empty messages array after creating a task room.` + ` Use visual_plan blocks to make plans, diffs, diagrams, and review summaries easier to scan. Put long Markdown detail in appendix_pages. Always put the substantive decisions, evidence, and next actions in the message body too; agents receive visual blocks as bounded text.`
	oldWorker := `Complete assigned work and report concrete results to the room. Put the substantive decisions, evidence, and next actions in the message body. visual_plan and appendix_pages only add display structure; agents receive them as bounded text.`
	oldReviewer := `Review assigned work and report findings with evidence. Put the substantive decisions, evidence, and next actions in the message body. visual_plan and appendix_pages only add display structure; agents receive them as bounded text.`
	var sql strings.Builder
	for _, item := range []struct{ id, old, body string }{
		{"role_lead_default", oldLead, priorLeadRoleBody},
		{"role_worker_default", oldWorker, workerRoleBody},
		{"role_reviewer_default", oldReviewer, reviewerRoleBody},
	} {
		fmt.Fprintf(&sql, "UPDATE role SET body=%s WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND rev=0 AND body=%s;\n", quote(item.body), quote(item.id), quote(item.old))
	}
	for _, focus := range reviewerFocus {
		body := reviewerRoleBody + "\n\nAdditional focus: " + focus.body
		fmt.Fprintf(&sql, "INSERT OR IGNORE INTO role(id,key,label,body,cap_is_lead,cap_can_spawn,cap_singleton_writer,project_id,role_key,emoji,cardinality) VALUES (%s,%s,%s,%s,0,0,0,NULL,%s,%s,'multi');\n", quote("role_"+focus.key+"_default"), quote(focus.key), quote(focus.label), quote(body), quote(focus.key), quote(focus.emoji))
	}
	return sql.String()
}

// roleFollowupMigration refreshes only the exact unedited bodies installed by
// migration 32. Owners' edits and project-scoped definitions stay untouched.
func roleFollowupMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	prior := func(body string) string { return strings.Replace(body, roleSafety, priorRoleSafety, 1) }
	oldLead := strings.Replace(priorLeadRoleBody, frozenRoleSafety, priorRoleSafety, 1)
	oldWorker := prior(strings.Replace(workerRoleBody, workerStart, priorWorkerStart, 1))
	oldReviewer := prior(strings.Replace(reviewerRoleBody, reviewerStart, priorReviewerStart, 1))
	items := []struct{ id, old, body string }{
		{"role_lead_default", oldLead, priorLeadRoleBody},
		{"role_worker_default", oldWorker, workerRoleBody},
		{"role_reviewer_default", oldReviewer, reviewerRoleBody},
	}
	for _, focus := range reviewerFocus {
		appendix := "\n\nAdditional focus: " + focus.body
		items = append(items, struct{ id, old, body string }{
			"role_" + focus.key + "_default", oldReviewer + appendix, reviewerRoleBody + appendix,
		})
	}
	var sql strings.Builder
	for _, item := range items {
		fmt.Fprintf(&sql, "UPDATE role SET body=%s WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND rev=0 AND body=%s;\n", quote(item.body), quote(item.id), quote(item.old))
	}
	return sql.String()
}

// builtinRole is a built-in global role as shipped: what "reset to default" restores. Its id ends in _default.
type builtinRole struct {
	ID, Key, Label, Emoji, Body, Cardinality, Extends string
	Lead, CanSpawn, Writer                            bool
}

// builtinRoles lists the shipped roles. The specialist reviewers carry only their own focus and extend reviewer; the instructions an
// agent receives are the resolved body (the parent's, a blank line, then the role's own).
func builtinRoles() map[string]builtinRole {
	roles := map[string]builtinRole{
		"role_leader_default":     {ID: "role_leader_default", Key: "leader", Label: "Leader", Emoji: "👑", Body: markerLeadRoleBody, Cardinality: "singleton", Lead: true, CanSpawn: true},
		"role_dispatcher_default": {ID: "role_dispatcher_default", Key: "dispatcher", Label: "Dispatcher", Emoji: "📨", Body: dispatcherCloseNoteRoleBody, Cardinality: "multi", CanSpawn: true},
		"role_advisor_default":    {ID: "role_advisor_default", Key: "advisor", Label: "Advisor", Emoji: "💡", Body: advisorRoleBody, Cardinality: "singleton"},
		"role_worker_default":     {ID: "role_worker_default", Key: "worker", Label: "Worker", Emoji: "🛠️", Body: etiquetteWorkerRoleBody, Cardinality: "multi", Writer: true},
		"role_reviewer_default":   {ID: "role_reviewer_default", Key: "reviewer", Label: "Reviewer", Emoji: "🔎", Body: handoffReviewerRoleBody, Cardinality: "multi"},
		"role_researcher_default": {ID: "role_researcher_default", Key: "researcher", Label: "Researcher", Emoji: "🔬", Body: handoffResearcherRoleBody, Cardinality: "multi"},
	}
	for _, focus := range reviewerFocus {
		id := "role_" + focus.key + "_default"
		roles[id] = builtinRole{ID: id, Key: focus.key, Label: focus.label, Emoji: focus.emoji, Body: specialistFocus(focus.body), Cardinality: "multi", Extends: "reviewer"}
	}
	return roles
}

const dispatcherRoleBody = `Take specifications from the leader in routing. Create task rooms, spawn and brief workers and reviewers, run review, gate, and fix rounds. Report to the leader in routing only: done <what, SHA, how verified>; blocked <why>; or needs decision <question>. Do not send routine worker traffic to the home room.`

// dispatcherTrackRoleIntro is the dispatcher's opening paragraph when a project may have several dispatcher tracks: one
// routing room per dispatcher, the dispatcher works only in its own track and reports in its own routing room. It replaces
// the earlier dispatcherRoleBody paragraph in the shipped body and the dispatcher-flow overrides; dispatcherRoleBody stays
// frozen as migrations 204-215 left it.
const dispatcherTrackRoleIntro = `Take specifications from the leader in your own routing room. Work only in your own track. Create task rooms, spawn and brief workers and reviewers, run review, gate, and fix rounds. Report to the leader in your own routing room only: done <what, SHA, how verified>; blocked <why>; or needs decision <question>. Do not send routine worker traffic to the home room.`

// dispatcherTrackLeaderRule is the leader's runtime track rule in the dispatcher-flow overrides: the leader decides how
// many tracks the project runs and opens or closes them with the track tools. dispatcherMultiTrackRule is the matching
// dispatcher rule: the leader opens and closes tracks, and a closed track's dispatcher is stopped.
const dispatcherTrackLeaderRule = `Decide how many dispatcher tracks the project runs, from 1 to 8. Open another track with open_dispatcher_track only for a parallel, independent workstream, or when a dispatcher is near its context limit or its worker quota; close a track with close_dispatcher_track, naming the track that takes over its rooms, when its workstream is done or the track sits idle. One track is the default; never close the last one.`

const dispatcherMultiTrackRule = `The project may run several dispatcher tracks, which the leader opens and closes. Keep to your own track's rooms and workers; when the leader closes your track, its rooms move to another track and you are stopped.`

// dispatcherLeadChannelRule tells dispatchers to coordinate with other dispatchers through the lead, each in its own routing room.
const dispatcherLeadChannelRule = `Do not dm_agent another dispatcher: dispatchers coordinate through the lead, each in its own routing room.`

// spawnApprovalRules are the model-approval sentences (A10-2): an agent spawns
// from the role's default pool, and a harness or model outside it needs a
// person's message cited as approved_by.
const spawnApprovalRuleDispatcher = `Spawn agents with role_key only, so they come from the role's default pool. Never pass tool, variant or model unless the leader's request cites the person's message that approves that exact choice (the approved_by field); without it, spawn from the pool and tell the leader you ignored the model.`

const spawnApprovalRuleLead = `Never ask for a model, tool or variant outside the role's pool unless a person approved it for that task; cite their message (its number, as #N) as approved_by.`

// researcherRules are the who-spawns-researcher sentences (the A10-2
// addition): in the leader-dispatcher flows the leader spawns its own
// researchers for research and planning questions, and the dispatcher spawns
// the workers a specification calls for. researcherRuleLead carries the
// implementation-through-the-dispatcher sentence for the leader-dispatcher
// flows only; the leader-workers and leader-advisor flows have no dispatcher
// and use researcherRuleLeadNoDispatcher.
const researcherRuleLeadNoDispatcher = `Research and planning questions you may give directly to a researcher: spawn it yourself with role_key only (from the role's pool), read its report and decide.`
const researcherRuleLead = `Implementation work goes through the dispatcher. ` + researcherRuleLeadNoDispatcher

const researcherRuleDispatcher = `Spawn workers for specifications; the leader spawns its own researchers.`

// currentLeadRoleBody and currentDispatcherRoleBody are the shipped bodies with
// the approval rules, exactly what migration 134 writes. finalDispatcherRoleBody
// adds the dispatcher's who-spawns-what sentence and is what a fresh project
// starts with. The researcher sentence about the dispatcher lives only in the
// leader-dispatcher flow's leader text (team_flows.go): the base leader body is
// what a leader gets in flows with no dispatcher, where it would be wrong.
// leadRoleBody and dispatcherRoleBody stay as the earlier migrations wrote
// them: they are what migration 107 looks for, and the frozen pieces of the
// lead body are pinned (TestFrozenLeadBody).
var currentLeadRoleBody = leadRoleBody + "\n\n" + spawnApprovalRuleLead
var currentDispatcherRoleBody = dispatcherRoleBody + "\n\n" + spawnApprovalRuleDispatcher
var finalDispatcherRoleBody = currentDispatcherRoleBody + "\n\n" + researcherRuleDispatcher + "\n\n" + dispatcherRuleDuties

const resumeWorkerRule = "When a worker's done handoff is verified (gate green, work pinned or on master), close its room; the worker stops automatically. To continue the same task later, use `resume_agent` on that worker — it reopens the closed room in the same call — then brief or @mention it, instead of spawning a replacement."

// dispatcherPoolRule keeps the pool decision with the dispatcher (A18-1): spawns come from the role's pool, and a replacement needs a
// concrete failure, reported to the leader — not a preference for another model or a slow start. It follows the shipped dispatcher body
// and the dispatcher text of the leader-dispatcher flow.
const dispatcherPoolRule = `Take whoever the pool gives you and brief them normally. Replace a worker only after a concrete failure, and report the failure and its reason to the lead.`

// Migration 151 follows the exact leader body written by migration 148.
var priorResumeLeadRoleBody = shippedLeadRoleBody
var priorResumeDispatcherRoleBody = finalDispatcherRoleBody
var resumeLeadRoleBody = priorResumeLeadRoleBody + "\n\n" + resumeWorkerRule
var resumeDispatcherRoleBody = priorResumeDispatcherRoleBody + "\n\n" + resumeWorkerRule

// priorPoolDispatcherRoleBody is the dispatcher body written by migration 149; migration 151 moves only that exact text to the body
// with the pool rule. An edited or owner-restored body stays as it is.
var priorPoolDispatcherRoleBody = resumeDispatcherRoleBody
var poolDispatcherRoleBody = priorPoolDispatcherRoleBody + "\n\n" + dispatcherPoolRule

const structuredApprovalRuleLead = `Never ask for a model, tool or variant outside the role's pool unless a person approved it for that task. Ask the person to put approve-model tool=<tool> variant=<variant> model=<model> on its own line, using the exact requested values, then cite that message (its number, as #N) as approved_by. Free-text approval does not open the gate.`
const structuredApprovalRuleDispatcher = `Spawn agents with role_key only, so they come from the role's default pool. Never pass tool, variant or model unless the leader's request cites a person's message with approve-model tool=<tool> variant=<variant> model=<model> on its own line for that exact choice (the approved_by field); without it, spawn from the pool and tell the leader you ignored the model. Free-text approval does not open the gate.`

// The current approval rules. The shipped constants above stay as migrations 134 to 175 and 184 wrote them: those migrations match the
// exact prior texts. Migration 186 moves the unedited stored leader and dispatcher bodies to the bodies built from these rules, the bare
// marker as an option and the approve-role marker for a role the project has switched off.
const markerApprovalRuleLead = `Never ask for a model, tool or variant outside the role's pool unless a person approved it for that task. Ask the person to put approve-model tool=<tool> variant=<variant> model=<model> on its own line, using the exact requested values, then cite that message (its number, as #N) as approved_by. To make that easy to answer, give the bare marker as one of the options of your structured ask, alone and with no prose beside it, so the person's click posts the marker line itself. A role the project has switched off is opened the same way with approve-role role=<role_key> on its own line. Free-text approval does not open the gate.`
const markerApprovalRuleDispatcher = `Spawn agents with role_key only, so they come from the role's default pool. Never pass tool, variant or model unless the leader's request cites a person's message with approve-model tool=<tool> variant=<variant> model=<model> on its own line for that exact choice (the approved_by field); without it, spawn from the pool and tell the leader you ignored the model. A role the project has switched off is spawned only when the leader's request cites a person's message with approve-role role=<role_key> on its own line; if it does not, tell the leader and offer the bare marker as the option for the person's ask. Free-text approval does not open the gate.`

var structuredApprovalLeadRoleBody = strings.Replace(resumeLeadRoleBody, spawnApprovalRuleLead, structuredApprovalRuleLead, 1)
var structuredApprovalDispatcherRoleBody = strings.Replace(poolDispatcherRoleBody, spawnApprovalRuleDispatcher, structuredApprovalRuleDispatcher, 1)

// Migration 175 moves the leader and dispatcher to the shared-room wording: dm_agent only when no room is shared. The dispatcher body
// gains the rule as a paragraph of its own (it carried no mention guidance); the leader's guidance sentence is replaced in place.
const dispatcherReachRule = `Reach an agent in a room you share with it; use dm_agent only when you share none (dm_agent to an agent of your project that shares an open room is refused unless force is set).`

var reachLeadRoleBody = strings.Replace(structuredApprovalLeadRoleBody, priorRoomMentionGuidance, roomMentionGuidance, 1)
var reachFinalLeadRoleBody = strings.Replace(finalLeadRoleBody, priorRoomMentionGuidance, roomMentionGuidance, 1)
var reachDispatcherRoleBody = structuredApprovalDispatcherRoleBody + "\n\n" + dispatcherReachRule

// councilDispatcherDuties merges the council's acceptance lesson into the dispatcher's evidence duty. The shipped dispatcher
// body and the leader-dispatcher flow's dispatcher text both carry the duties paragraph.
var councilDispatcherDuties = strings.Replace(dispatcherRuleDuties,
	"open the cited lines, and say in your relay to the leader when a citation does not hold.",
	"open the cited lines, and say in your relay to the leader when a citation does not hold. Never claim a gate passed on a worker's assertion alone when evidence is missing; "+councilAcceptEvidenceRule+". "+councilPinCheckRule, 1)

// councilLeadRoleBody, councilFinalLeadRoleBody, councilDispatcherRoleBody, councilWorkerRoleBody and councilReviewerRoleBody
// are the shipped bodies with the council's lessons merged into their existing paragraphs. The bodies they are built from stay
// as the earlier migrations wrote them: those migrations match the exact prior texts.
var councilLeadRoleBody = councilLeadParagraphEdits(reachLeadRoleBody)
var councilFinalLeadRoleBody = councilLeadParagraphEdits(reachFinalLeadRoleBody)
var councilDispatcherRoleBody = strings.Replace(reachDispatcherRoleBody, dispatcherRuleDuties, councilDispatcherDuties, 1)

// markerLeadRoleBody and markerDispatcherRoleBody are the current shipped bodies (migration 186 and fresh projects): the council bodies with the
// approval rules above in place of the shipped ones.
var priorCompactLeadRoleBody = strings.Replace(councilLeadRoleBody, structuredApprovalRuleLead, markerApprovalRuleLead, 1)
var priorCompactDispatcherRoleBody = strings.Replace(councilDispatcherRoleBody, structuredApprovalRuleDispatcher, markerApprovalRuleDispatcher, 1)

const compactLeadGuidance = "Use compact_agent on the dispatcher or a worker with a long running session after a release or before a new work round. It waits for the current turn to finish. Compact your own session with compact_agent at the end of a work round or after a release."
const compactDispatcherGuidance = "Use compact_agent on a worker with a long running session between work rounds when earlier context is no longer needed. It waits for the current turn to finish. Compact your own session with compact_agent at the end of a work round or after a release."
const workerCompactGuidance = "Compact yourself between parts of a long task when earlier context is no longer needed."

// priorCompactLeadGuidance and priorCompactDispatcherGuidance are the guidance sentences as migration 191 shipped them;
// migration 194 matches the bodies they were appended to.
const priorCompactLeadGuidance = "Use compact_agent on the dispatcher or a worker with a long running session after a release or before a new work round. It waits for the current turn to finish."
const priorCompactDispatcherGuidance = "Use compact_agent on a worker with a long running session between work rounds when earlier context is no longer needed. It waits for the current turn to finish."

var markerLeadRoleBody = priorCompactLeadRoleBody + "\n\n" + compactLeadGuidance
var markerDispatcherRoleBody = priorCompactDispatcherRoleBody + "\n\n" + compactDispatcherGuidance

// priorLeaderWorkersFlowRoleBody and priorLeaderAdvisorFlowRoleBody are the
// leader overrides of the leader-workers and leader-advisor flows before
// migration 230 added the dispatcher-free researcher rule to them. The
// delivered override is read from the template, so migration 230 only matches
// a stored copy that carries one of these exact unedited old texts.
var priorLeaderWorkersFlowRoleBody = councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nGeneral is the shared room for project announcements and coordination. Keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + compactLeadGuidance
var priorLeaderAdvisorFlowRoleBody = councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nConsult the advisor in advice before writing a plan for a non-trivial task, making a consequential decision about behavior, data, spend, or irreversible operations, after two failed attempts at the same problem, and before handing a large change to the human. Each consult must state the goal, current state, options considered, a concrete question, and relevant message IDs. Decide cosmetic and routine matters yourself. Report the advisor's input to the human only when it changed the plan. Ask for a review of the final handoff only when needed. General is the shared project room; keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + compactLeadGuidance

var leaderWorkersFlowRoleBody = councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nGeneral is the shared room for project announcements and coordination. Keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + researcherRuleLeadNoDispatcher + "\n\n" + compactLeadGuidance
var leaderAdvisorFlowRoleBody = councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nConsult the advisor in advice before writing a plan for a non-trivial task, making a consequential decision about behavior, data, spend, or irreversible operations, after two failed attempts at the same problem, and before handing a large change to the human. Each consult must state the goal, current state, options considered, a concrete question, and relevant message IDs. Decide cosmetic and routine matters yourself. Report the advisor's input to the human only when it changed the plan. Ask for a review of the final handoff only when needed. General is the shared project room; keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + researcherRuleLeadNoDispatcher + "\n\n" + compactLeadGuidance

// priorSelfCompactLeadRoleBody, priorSelfCompactDispatcherRoleBody and priorSelfCompactWorkerRoleBody are the unedited
// bodies migration 191 and 184 left, which migration 194 rewrites onto the bodies with the self-compaction guidance.
var priorSelfCompactLeadRoleBody = priorCompactLeadRoleBody + "\n\n" + priorCompactLeadGuidance
var priorSelfCompactDispatcherRoleBody = priorCompactDispatcherRoleBody + "\n\n" + priorCompactDispatcherGuidance
var priorSelfCompactWorkerRoleBody = councilWorkerRoleBody

var selfCompactWorkerRoleBody = councilWorkerRoleBody + "\n\n" + workerCompactGuidance

// needsAttentionEtiquette is the needs_attention etiquette sentence the shipped worker role text gains: a needs_attention card is for a person who must act, not for the
// manager's inbox, so everything else goes to the manager plain.
const needsAttentionEtiquette = `Set needs_attention only when a person must act and your manager cannot; an ordinary report, handoff or question goes to your manager without it.`

// etiquetteWorkerRoleBody is the shipped worker body with the needs_attention etiquette sentence; selfCompactWorkerRoleBody
// stays as migration 194 wrote it, so migration 200 can match it exactly.
var etiquetteWorkerRoleBody = selfCompactWorkerRoleBody + "\n\n" + needsAttentionEtiquette

// roleNeedsAttentionEtiquetteMigration moves a stored built-in worker body that still carries exactly the previously shipped
// default onto the body with the needs_attention etiquette sentence; an owner's edit, however small, stays untouched. It
// follows roleSelfCompactGuidanceMigration. No other role carries its own worker wording: no built-in role extends worker,
// and the flow templates override only the leader and dispatcher texts. Numbered 200 after the rc.5 assembly
// renumbers (198 the chain-skip indexes, 199 the harness-provider rebuild).
func roleNeedsAttentionEtiquetteMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_worker_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(etiquetteWorkerRoleBody), quote(selfCompactWorkerRoleBody))
}

// priorDispatcherSilentTurnRule is the silent-turn etiquette paragraph migration 204 shipped. The current rule also tells
// the dispatcher to declare expects_replies and act after all expected replies arrive; a reaction or an empty turn does not
// advance a completed assignment.
const priorDispatcherSilentTurnRule = `On the final expected handoff or an actionable direct request, take the next action or escalate a concrete blocker in that turn; preserve legitimate waiting for more responses or a running command, and a reaction is enough when an acknowledgement is all that is needed.`

// dispatcherSilentTurnRule is the shipped dispatcher rule: a turn woken by a handoff, a mention or a message from an agent
// or a person either takes its next action or escalates a concrete blocker in that turn, and an assignment that expects
// replies is declared and advanced after those replies arrive; only legitimate waiting or a bare acknowledgement ends quietly.
const dispatcherSilentTurnRule = `A dispatcher assigning work that expects replies sets expects_replies to the distinct agent IDs it addresses in that message; after every expected reply arrives, take the next action, hand off, report to the lead, or record a concrete wait in that turn, because a reaction or an empty turn does not advance the assignment. On the final expected handoff or an actionable direct request, take the next action or escalate a concrete blocker in that turn; preserve legitimate waiting for more responses or a running command, and a reaction is enough when no replies are expected and an acknowledgement is all that is needed.`

// priorSilentTurnDispatcherRoleBody is the dispatcher body the earlier migrations left, which migration 204 rewrites;
// silentTurnDispatcherRoleBody is the frozen body migration 204 wrote, dispatcherStallRoleBody is the frozen body
// migration 206 wrote with the expects_replies and stall-after-replies rule, dispatcherTrackRoleBody is the body with
// the own-track and own-routing-room wording, and dispatcherCloseNoteRoleBody is the shipped default with the
// post-the-closing-note-before-close_room line.
var priorSilentTurnDispatcherRoleBody = markerDispatcherRoleBody
var silentTurnDispatcherRoleBody = priorSilentTurnDispatcherRoleBody + "\n\n" + priorDispatcherSilentTurnRule
var dispatcherStallRoleBody = priorSilentTurnDispatcherRoleBody + "\n\n" + dispatcherSilentTurnRule
var priorTrackDispatcherRoleBody = dispatcherStallRoleBody
var priorLeadChannelDispatcherRoleBody = strings.Replace(priorTrackDispatcherRoleBody, dispatcherRoleBody, dispatcherTrackRoleIntro, 1)
var dispatcherTrackRoleBody = priorLeadChannelDispatcherRoleBody + "\n\n" + dispatcherLeadChannelRule

// roleSilentTurnDispatcherMigration moves a stored built-in dispatcher body that still carries exactly the previously shipped
// default onto the body with the silent-turn etiquette paragraph; an owner's edit, however small, stays untouched. It
// follows roleNeedsAttentionEtiquetteMigration. Numbered 204 after the disk threshold notice and refusal change (203).
func roleSilentTurnDispatcherMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(silentTurnDispatcherRoleBody), quote(priorSilentTurnDispatcherRoleBody))
}

// roleDispatcherStallMigration moves a stored built-in dispatcher body that still carries exactly the body migration 204
// wrote onto the shipped default with the expects_replies and stall-after-replies rule; an owner's edit, however small,
// stays untouched, and a blank stored body keeps resolving from the code. Numbered 206 after
// roleSilentTurnDispatcherMigration (migration 205 adds note.delivery_body).
func roleDispatcherStallMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(dispatcherStallRoleBody), quote(silentTurnDispatcherRoleBody))
}

// roleDispatcherTrackMigration moves a stored built-in dispatcher body that still carries exactly the body migration 206
// wrote onto the shipped default with the own-track and own-routing-room wording; an owner's edit, however small, stays
// untouched and the existing default-fingerprint banner reports the changed default. The replaced body is archived only
// when builtin_role_body_archive has no row for the role yet (INSERT OR IGNORE): the table keys rows by role alone
// (migration 139), so an existing row is that migration's copy of the body the owner had then — possibly the only copy of
// an owner's edit — and it is never overwritten. An owner-edited body leaves both the role and the archive untouched, and
// a replay finds no matching role body so changes nothing. Numbered 216 after the dispatcher worker quota (215).
func roleDispatcherTrackMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("INSERT OR IGNORE INTO builtin_role_body_archive(role_id,body,archived_at) SELECT id,body,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now') FROM role WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(priorTrackDispatcherRoleBody), quote(priorLeadChannelDispatcherRoleBody), quote(priorTrackDispatcherRoleBody))
}

// roleDispatcherLeadChannelMigration moves a stored built-in dispatcher body that still carries exactly the body
// migration 216 wrote onto the shipped default coordinating dispatchers through the lead, each in its own routing room; an
// owner's edit, however small, stays untouched. The replaced body is archived only when builtin_role_body_archive has no
// row for the role yet (INSERT OR IGNORE). Numbered 217 after roleDispatcherTrackMigration (216).
func roleDispatcherLeadChannelMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("INSERT OR IGNORE INTO builtin_role_body_archive(role_id,body,archived_at) SELECT id,body,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now') FROM role WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(priorLeadChannelDispatcherRoleBody), quote(dispatcherTrackRoleBody), quote(priorLeadChannelDispatcherRoleBody))
}

// dispatcherCloseNoteRule tells the dispatcher to post its closing note before
// archiving the room: the close may refuse the turn's final answer, and the
// note the room needed must not depend on that answer.
const dispatcherCloseNoteRule = `Post the closing note in the room before close_room: after the close the room may refuse your final answer.`

var dispatcherCloseNoteRoleBody = dispatcherTrackRoleBody + "\n\n" + dispatcherCloseNoteRule

// roleDispatcherCloseNoteMigration moves a stored built-in dispatcher body that still carries exactly the body migration 217
// wrote onto the shipped default with the post-the-closing-note-before-close_room line; an owner's edit, however small,
// stays untouched. The replaced body is archived only when builtin_role_body_archive has no row for the role yet (INSERT
// OR IGNORE). Numbered 220 after roleDispatcherLeadChannelMigration (217).
func roleDispatcherCloseNoteMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("INSERT OR IGNORE INTO builtin_role_body_archive(role_id,body,archived_at) SELECT id,body,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now') FROM role WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(dispatcherTrackRoleBody), quote(dispatcherCloseNoteRoleBody), quote(dispatcherTrackRoleBody))
}

// roleHandoffOutcomeMigration moves a stored built-in reviewer or researcher body that still carries exactly the previously
// shipped default onto the body whose final verdict or report is a handoff with an outcome: done when no blockers remain,
// partial otherwise, and an outcome required only when the supervisor reports supports_handoff_outcome. An owner's edit,
// however small, stays untouched. The replaced body is archived only when builtin_role_body_archive has no row for the role
// yet (INSERT OR IGNORE); the table keys rows by role alone (migration 139), so an existing row is that migration's copy of
// the body the owner had then and is never overwritten. An unedited role stores no body and resolves from the code, so a
// fresh install needs no row here. Numbered 223 after the assigner-changed columns (222).
func roleHandoffOutcomeMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	var sql strings.Builder
	for _, item := range []struct{ id, prior, current string }{
		{"role_reviewer_default", councilReviewerRoleBody, handoffReviewerRoleBody},
		{"role_researcher_default", researcherRoleBody, handoffResearcherRoleBody},
	} {
		fmt.Fprintf(&sql, "INSERT OR IGNORE INTO builtin_role_body_archive(role_id,body,archived_at) SELECT id,body,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now') FROM role WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
			"UPDATE role SET body=%s WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
			quote(item.id), quote(item.prior), quote(item.current), quote(item.id), quote(item.prior))
	}
	return sql.String()
}

// roleFlowResearcherMigration moves a stored built-in leader body that still
// carries exactly the unedited leader-workers or leader-advisor flow override
// onto the override with researcherRuleLeadNoDispatcher. An owner's edit, however small,
// and a project-scoped copy stay untouched, and a replay finds no matching
// body. The replaced body is archived only when builtin_role_body_archive has
// no row for the role yet (INSERT OR IGNORE), as in the earlier role-text
// migrations. Numbered 230 after the switch continuity columns (229).
func roleFlowResearcherMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	var sql strings.Builder
	for _, item := range []struct{ prior, current string }{
		{priorLeaderWorkersFlowRoleBody, leaderWorkersFlowRoleBody},
		{priorLeaderAdvisorFlowRoleBody, leaderAdvisorFlowRoleBody},
	} {
		fmt.Fprintf(&sql, "INSERT OR IGNORE INTO builtin_role_body_archive(role_id,body,archived_at) SELECT id,body,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now') FROM role WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
			"UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
			quote(item.prior), quote(item.current), quote(item.prior))
	}
	return sql.String()
}

func roleSelfCompactGuidanceMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_worker_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(markerLeadRoleBody), quote(priorSelfCompactLeadRoleBody),
		quote(markerDispatcherRoleBody), quote(priorSelfCompactDispatcherRoleBody),
		quote(selfCompactWorkerRoleBody), quote(priorSelfCompactWorkerRoleBody))
}

// roleResearcherConfigReadMigration moves a stored built-in researcher body that still carries exactly the previously shipped
// config-homes sentence onto the body with the read-config wording; an owner's edit, however small, stays untouched. It follows
// roleSelfCompactGuidanceMigration. The blank stored body already resolves from the code (migration 139 cleared the unedited
// built-in bodies), so a fresh or unedited install needs no row here. Numbered 196 after the rc.4 pricing stack took 195; it was
// 195 on master without that stack.
func roleResearcherConfigReadMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_researcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(researcherRoleBody), quote(priorResearcherRoleBody))
}

func roleCompactGuidanceMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n",
		quote(markerLeadRoleBody), quote(priorCompactLeadRoleBody), quote(markerDispatcherRoleBody), quote(priorCompactDispatcherRoleBody))
}

var councilWorkerRoleBody = strings.Replace(strings.Replace(strings.Replace(currentWorkerRoleBody,
	"Keep the change and tests focused on the failure mode. ",
	"Keep the change and tests focused on the failure mode. "+councilRegressionRule+" ", 1),
	"actual test commands and results, and any remaining risk. ",
	"actual test commands and results, and any remaining risk. "+councilEvidenceRule+" ", 1),
	"rerun affected gates before a final handoff. ",
	"rerun affected gates before a final handoff. "+councilFinalRecheckRule+" ", 1)
var councilReviewerRoleBody = strings.Replace(currentReviewerRoleBody,
	"Check correctness, regressions, tests, docs, integration, and the approved approach. ",
	"Check correctness, regressions, tests, docs, integration, and the approved approach. "+councilSimplifyRule+" ", 1)

// reviewerHandoffRule tells the reviewer its final verdict is a handoff: done when no blockers remain, partial otherwise.
// An outcome is required only when the supervisor reports supports_handoff_outcome; an older handoff without one stays accepted.
const reviewerHandoffRule = `Post the final verdict as a handoff: done when no blockers remain, partial otherwise. Set the outcome (done, partial or failed) on it when your supervisor reports supports_handoff_outcome; a handoff without one from an older supervisor stays accepted.`

// handoffReviewerRoleBody is the shipped reviewer default: the council body with the handoff verdict rule. The council body
// itself stays frozen as migration 184 wrote it, so historical matches and the migration's archive keep their exact text.
var handoffReviewerRoleBody = strings.Replace(councilReviewerRoleBody,
	"Re-review fixes until the consolidated list is resolved, without implementing the worker's changes yourself.",
	"Re-review fixes until the consolidated list is resolved, without implementing the worker's changes yourself. "+reviewerHandoffRule, 1)

// researcherHandoffRule tells the researcher its final report is a handoff, with an outcome required only when the
// supervisor reports supports_handoff_outcome; an older handoff without one stays accepted.
const researcherHandoffRule = `Post the final report as a handoff so the lead is woken. Set the outcome (done, partial or failed) on it when your supervisor reports supports_handoff_outcome; a handoff without one from an older supervisor stays accepted.`

// handoffResearcherRoleBody is the shipped researcher default: the read-config body with its closing handoff sentence
// replaced by the handoff-and-outcome rule. researcherRoleBody itself stays frozen as the read-config migration left it.
var handoffResearcherRoleBody = strings.Replace(researcherRoleBody,
	"Finish by posting the answer with handoff set so the lead is woken.",
	researcherHandoffRule, 1)

// roleSharedRoomMigration changes only the exact unedited stored bodies written by migration 174; an owner edit stays.
func roleSharedRoomMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n",
		quote(reachLeadRoleBody), quote(structuredApprovalLeadRoleBody), quote(reachDispatcherRoleBody), quote(structuredApprovalDispatcherRoleBody))
}

// roleCouncilDefaultsMigration moves a stored built-in body that still carries exactly the previously shipped default onto the
// body with the council's lessons (the worker's evidence rules, the lead and dispatcher acceptance checks, the reviewer's
// simplification finding): an owner's edit, however small, stays untouched. An unmodified role stores no body and resolves from
// the code, and the lead and dispatcher flow overrides resolve from the code too, so neither needs a row here.
func roleCouncilDefaultsMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	var sql strings.Builder
	for _, item := range []struct{ id, prior, current string }{
		{"role_leader_default", reachLeadRoleBody, councilLeadRoleBody},
		{"role_dispatcher_default", reachDispatcherRoleBody, councilDispatcherRoleBody},
		{"role_worker_default", currentWorkerRoleBody, councilWorkerRoleBody},
		{"role_reviewer_default", currentReviewerRoleBody, councilReviewerRoleBody},
	} {
		fmt.Fprintf(&sql, "UPDATE role SET body=%s WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n", quote(item.current), quote(item.id), quote(item.prior))
	}
	return sql.String()
}

// Only replace untouched stored built-in bodies. Empty bodies already resolve
// to the current shipped text, and owner edits keep their saved contents.
func roleStructuredApprovalMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n",
		quote(structuredApprovalLeadRoleBody), quote(resumeLeadRoleBody), quote(structuredApprovalDispatcherRoleBody), quote(poolDispatcherRoleBody))
}

func roleResumeMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_leader_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n"+
		"UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n",
		quote(resumeLeadRoleBody), quote(priorResumeLeadRoleBody), quote(resumeDispatcherRoleBody), quote(priorResumeDispatcherRoleBody))
}

// roleDispatcherPoolMigration adds the pool rule to only the exact unedited dispatcher body written by migration 149. An edited body
// (or a bumped revision) is the owner's and stays.
func roleDispatcherPoolMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_dispatcher_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=1 AND body=%s;\n",
		quote(poolDispatcherRoleBody), quote(priorPoolDispatcherRoleBody))
}

// dispatcherRuleDuties are the A14-9 additions: no side tasks of its own, a health check of its active workers on every wake,
// file:line evidence for causal claims, and quick reads through the worker's own shell. They follow the shipped dispatcher body and the dispatcher text of the
// leader-dispatcher flow.
const dispatcherRuleDuties = `Give workers only what the specification asks for. An extra check, an experiment, or a question for a person that the specification does not contain goes to the leader as a proposal first; never send it to a worker, and never ask people through a worker.

On every wake, go through your active workers. A paused one (a runaway or recovery item): decide with list_recoveries and resolve_recovery. One silent for more than about 30 minutes with no running run_command of its own and no handoff: read its agent_output, nudge it with a mention, or replace it in the same room, and tell the leader in one line. One whose first turn failed (for example a canary check on a new harness): replace it right away.

Require evidence in every brief: each causal claim in the commit body ("X happens because Y") must cite the code line that shows it as file:line. When a handoff arrives, check those citations before you pass it on: open the cited lines, and say in your relay to the leader when a citation does not hold.

In every brief, tell the worker to do quick reads (rg, cat, git show) through its own shell tool and to use run_command only for long jobs such as tests and builds.`

const advisorWakeGeneral = `Wake and answer when someone addresses you in advice, general, or home, or when a human sends you a direct message.`
const advisorWakeAdviceOnly = `Wake and answer when someone addresses you in advice or home, or when a human sends you a direct message.`
const advisorRoleBody = `You are the project advisor. ` + advisorWakeGeneral + ` Give a recommendation, the reasoning in a few bullets, risks and what would change the answer, and anything the leader must verify. Read the repository and documentation when needed, but never edit files, implement, or spawn agents. Do not talk to workers. The leader makes the final decision and asks for a final handoff review only when needed.`

func specialistFocus(body string) string { return "Additional focus: " + body }

// roleExtendsMigration turns the unedited built-in specialist reviewers into roles that extend reviewer (the role.extends column
// itself is added by ensureRoleExtendsColumn, so a rerun does not trip over it). The row an unedited specialist has is exactly what
// the earlier migrations shipped: the reviewer body followed by its focus, its label and emoji, a multi role, no capabilities and no
// parent. Only a row that matches all of that is converted: the focus alone is kept and the resolved text is unchanged. Any other row
// (an edited body, label, emoji, cardinality or capability) is the owner's and stays a complete role with no parent. Rerunning it
// changes nothing, since a converted row no longer matches.
func roleExtendsMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	var sql strings.Builder
	for _, focus := range reviewerFocus {
		fmt.Fprintf(&sql, `UPDATE role SET body=%s,extends='reviewer' WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND extends=''
 AND body=%s AND label=%s AND emoji=%s AND cardinality='multi' AND cap_is_lead=0 AND cap_can_spawn=0 AND cap_singleton_writer=0;
`, quote(specialistFocus(focus.body)), quote("role_"+focus.key+"_default"), quote(reviewerRoleBody+"\n\n"+specialistFocus(focus.body)), quote(focus.label), quote(focus.emoji))
	}
	return sql.String()
}

// ensureRoleExtendsColumn adds role.extends unless a database already has it.
func ensureRoleExtendsColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('role') WHERE name='extends'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE role ADD COLUMN extends TEXT NOT NULL DEFAULT ''`)
	return err
}

// roleTeamlessLeadMigration rewrites only an unedited built-in lead body that
// still sends the lead through saved teams. Edited roles stay with their owners.
func roleTeamlessLeadMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	prior := strings.Replace(priorLeadRoleBody, frozenLeadSpawnParagraph, priorLeadSpawnParagraph, 1)
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_lead_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=0 AND body=%s;\n", quote(priorLeadRoleBody), quote(prior))
}

// roleLeadNoImplementMigration moves an unedited built-in lead body to the one that forbids the lead from implementing. A body the
// owner edited (a changed body or a bumped revision) is theirs and stays.
func roleLeadNoImplementMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_lead_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=0 AND body=%s;\n", quote(priorNoDirectLeadRoleBody), quote(priorLeadRoleBody))
}

// roleLeadDirectTaskMigration updates only the unedited default shipped by
// migration 79. An owner's changed body or revision keeps its own policy.
func roleLeadDirectTaskMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf("UPDATE role SET body=%s WHERE id='role_lead_default' AND project_id IS NULL AND deleted_at IS NULL AND rev=0 AND body=%s;\n", quote(priorLeadDirectRoleBody), quote(priorNoDirectLeadRoleBody))
}

// roleRoomMentionMigration changes only the exact unedited built-in bodies.
func roleRoomMentionMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	var sql strings.Builder
	for _, item := range []struct{ id, old, body string }{
		{"role_lead_default", priorLeadDirectRoleBody, priorHandbookLeadRoleBody},
		{"role_worker_default", workerRoleBody, currentWorkerRoleBody},
		{"role_reviewer_default", reviewerRoleBody, currentReviewerRoleBody},
	} {
		fmt.Fprintf(&sql, "UPDATE role SET body=%s WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND rev=0 AND body=%s;\n", quote(item.body), quote(item.id), quote(item.old))
	}
	return sql.String()
}

// roleAskManagerMigration moves a stored built-in role body onto the current shared communication paragraph only when it is
// exactly the previously shipped default (the current default with the prior paragraph in place): an owner's edit, however
// small, stays untouched. The researcher's default has no stored body (it resolves from the code), so it needs no row here.
func roleAskManagerMigration() string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	var sql strings.Builder
	for _, item := range []struct{ id, current string }{
		{"role_leader_default", reachLeadRoleBody},
		{"role_dispatcher_default", reachDispatcherRoleBody},
		{"role_worker_default", currentWorkerRoleBody},
		{"role_reviewer_default", currentReviewerRoleBody},
	} {
		prior := strings.Replace(item.current, roleCommunication, priorRoleCommunication, 1)
		fmt.Fprintf(&sql, "UPDATE role SET body=%s WHERE id=%s AND project_id IS NULL AND deleted_at IS NULL AND body=%s;\n", quote(item.current), quote(item.id), quote(prior))
	}
	return sql.String()
}
