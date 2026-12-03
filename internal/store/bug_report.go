package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// The limits of the report_bug tool, all in one place. A report goes to the configured lead and a notice to the reporter's people, so both are
// bounded: one agent may file BugReportsPerAgentPerHour new reports in BugReportRateWindow, and a report of the same tool, error code and
// normalised summary filed within BugReportDedupWindow by anybody is answered with a link to the first one instead of a second report.
const (
	BugReportsPerAgentPerHour = 5
	BugReportRateWindow       = time.Hour
	BugReportDedupWindow      = 24 * time.Hour
	// MaxBugReportSummary and the other caps bound the free text of a report (in bytes, cut on a rune boundary).
	MaxBugReportSummary  = 300
	MaxBugReportCall     = 2000
	MaxBugReportActual   = 4000
	MaxBugReportExpected = 2000
	// BugReportNoticeSummary is how much of the summary the notice for the person carries.
	BugReportNoticeSummary = 120
)

// ErrBugReportRateLimit is an agent that already filed its hourly share of reports.
var ErrBugReportRateLimit = errors.New("bug_report_rate_limit")

// BugReport is what an agent files with report_bug, already redacted and truncated by the caller.
type BugReport struct {
	Summary  string
	Call     string
	Actual   string
	Expected string
	// Tool and Code name the failing tool and its error code; they key the deduplication.
	Tool string
	Code string
}

// BugReportResult is the answer to report_bug. Status is "reported" for a new report and "already_reported" for a duplicate, where No and
// MessageID are those of the first report. DeliveredTo is who received a new report ("" when nobody could take it).
type BugReportResult struct {
	Status      string `json:"status"`
	No          int64  `json:"no,omitempty"`
	MessageID   string `json:"message_id,omitempty"`
	DeliveredTo string `json:"delivered_to,omitempty"`
	// DeliveredAs says what DeliveredTo is: "agent" (the configured target) or "owner" (the instance owner, a user ID).
	DeliveredAs string `json:"delivered_as,omitempty"`
	Notice      bool   `json:"notice"`
	roomID      string // the chat a new report was written into, kept for the delivery check of a later duplicate
	wakeSkipped bool   // an agent recipient was not woken by the report (the chat was over its hourly agent-turn limit)
}

// TruncateRunes cuts s to at most max bytes on a rune boundary.
func TruncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// bugSummaryHash is the hash of a summary with case and runs of space normalised.
func bugSummaryHash(summary string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join(strings.Fields(summary), " "))))
	return hex.EncodeToString(sum[:])
}

// bugReportDedupKey is the key two reports share only when they really are the same report: the same tool, the same error code and the same
// normalised summary, each part empty when the report does not carry it. The "k1:" prefix keeps it apart from the two forms the first draft of
// migration 160 stored ("code:..." and "text:..."): such a row is simply never matched and ages out of the 24-hour window.
func bugReportDedupKey(r BugReport) string {
	return "k1:" + r.Tool + "/" + r.Code + "/" + bugSummaryHash(r.Summary)
}

// ReportBug records an agent's bug report and delivers it. target is the agent to tell (an agent ID or slug@project, as the instance owner
// configured it). When it is empty, cannot be resolved, is not an active agent, or is the reporter itself, the report goes to the instance
// owner (the first account) in a private chat with the reporter instead: never to the reporter's own lead, who cannot fix the server. The report
// is a message the reporter writes into that chat (waking an agent target), and a short system notice goes to the reporter's project home room
// for the people. With no owner to take it only the notice and the record remain, which the answer says. The deduplication and the rate limit
// are checked first.
func (tx *Tx) ReportBug(agentID, target string, report BugReport) (BugReportResult, error) {
	var projectID, slug, desired string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.slug,a.desired FROM agent a WHERE a.id=? AND a.revoked_at IS NULL`, agentID).
		Scan(&projectID, &slug, &desired); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return BugReportResult{}, ErrForbidden
		}
		return BugReportResult{}, err
	}
	if desired != "active" {
		return BugReportResult{}, ErrForbidden
	}
	now := time.Now().UTC()
	key := bugReportDedupKey(report)
	cutoff := now.Add(-BugReportDedupWindow).Format(timestampLayout)
	hash := bugSummaryHash(report.Summary)
	leadID, err := tx.bugReportTargetAgent(agentID, target)
	if err != nil {
		return BugReportResult{}, err
	}
	// The instance owner: the recipient when no target agent can take the report, and a reader of every bug chat besides.
	ownerID := ""
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM user WHERE disabled_at IS NULL AND id=(SELECT id FROM user ORDER BY created_at,id LIMIT 1)`).Scan(&ownerID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return BugReportResult{}, err
	}
	recipient := leadID
	if recipient == "" {
		recipient = ownerID
	}
	// The same summary under this key, from any project, whose delivery is still alive (its chat open, its recipient still who a report would go to):
	// nothing to add. Only the notice for a project that has not heard of it can follow. A delivery that is gone (the chat archived or deleted, the
	// target stopped or changed) is delivered again below as a new report.
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT message_id,message_no,room_id,delivered_to,wake_skipped FROM bug_report WHERE kind='report' AND dedup_key=? AND summary_hash=? AND created_at>=? ORDER BY created_at,id`,
		key, hash, cutoff)
	if err != nil {
		return BugReportResult{}, err
	}
	type delivery struct {
		id, room, to string
		no           int64
		wakeSkipped  bool
	}
	var known []delivery
	for rows.Next() {
		var d delivery
		if err := rows.Scan(&d.id, &d.no, &d.room, &d.to, &d.wakeSkipped); err != nil {
			rows.Close()
			return BugReportResult{}, err
		}
		known = append(known, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return BugReportResult{}, err
	}
	for _, d := range known {
		if d.wakeSkipped {
			continue // written, but its recipient was never told
		}
		alive, err := tx.bugDeliveryAlive(d.room, d.to, recipient)
		if err != nil {
			return BugReportResult{}, err
		}
		if alive {
			return tx.knownBugReport(agentID, projectID, slug, key, report, d.id, d.no, now)
		}
	}
	if err := tx.checkBugReportRate(agentID, now); err != nil {
		return BugReportResult{}, err
	}
	var turnID, turnRoom string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,room_id FROM turn WHERE agent_id=? AND exec IN ('pending','running') ORDER BY id DESC LIMIT 1`, agentID).Scan(&turnID, &turnRoom); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return BugReportResult{}, err
	}
	var homeRoom string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' ORDER BY created_at,id LIMIT 1`, projectID).Scan(&homeRoom); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return BugReportResult{}, err
	}
	var body strings.Builder
	fmt.Fprintf(&body, "Bug report from agent %s (%s)\nproject: %s\nroom: %s\nturn: %s\ntool: %s\nerror code: %s\n\nsummary: %s\n\ncall that failed:\n%s\n\nactual result:\n%s\n\nexpected result:\n%s",
		agentID, slug, projectID, turnRoom, turnID, report.Tool, report.Code, report.Summary, report.Call, report.Actual, report.Expected)
	result := BugReportResult{Status: "reported"}
	if leadID != "" {
		roomID, err := tx.openBugChat(leadID, ownerID, agentID)
		if err != nil {
			return BugReportResult{}, err
		}
		if roomID != "" {
			message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "agent", AuthorID: agentID, Body: body.String()})
			if err != nil {
				return BugReportResult{}, err
			}
			result.No, result.MessageID, result.DeliveredTo, result.DeliveredAs, result.roomID = message.No, message.ID, leadID, "agent", roomID
			// A message in a chat that is over its hourly agent-turn limit is stored but wakes nobody: record that explicitly on the row.
			var noted int
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM note WHERE agent_id=? AND message_id=?`, leadID, message.ID).Scan(&noted); err != nil {
				return BugReportResult{}, err
			}
			result.wakeSkipped = noted == 0
		}
	} else if ownerID != "" {
		roomID, err := tx.openBugChat(ownerID, ownerID, agentID)
		if err != nil {
			return BugReportResult{}, err
		}
		if roomID != "" {
			message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "agent", AuthorID: agentID, Body: body.String()})
			if err != nil {
				return BugReportResult{}, err
			}
			result.No, result.MessageID, result.DeliveredTo, result.DeliveredAs, result.roomID = message.No, message.ID, ownerID, "owner", roomID
		}
	}
	// A report nobody could take leaves no report row, so its notice is the only trace: one per project and dedup key within the window (a
	// kind notice row below), not one per call.
	toldAlready := 0
	if result.DeliveredTo == "" {
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM bug_report WHERE project_id=? AND dedup_key=? AND created_at>=?`, projectID, key, cutoff).Scan(&toldAlready); err != nil {
			return BugReportResult{}, err
		}
	}
	if homeRoom != "" && toldAlready == 0 {
		line := fmt.Sprintf("Agent %s reported a possible aimebu bug: %s", slug, TruncateRunes(strings.Join(strings.Fields(report.Summary), " "), BugReportNoticeSummary))
		if result.DeliveredTo == "" {
			line += " (nobody could take the report)"
		}
		notice, err := tx.InsertMessage(Message{RoomID: homeRoom, AuthorKind: "system", AuthorID: "system", Body: line})
		if err != nil {
			return BugReportResult{}, err
		}
		result.Notice = true
		if result.MessageID == "" {
			result.No, result.MessageID = notice.No, notice.ID
		}
	}
	if result.DeliveredTo == "" {
		// Nobody took it: no report row, so neither the deduplication nor the rate limit holds back a retry that could be delivered. The notice is
		// remembered as a notice row, which only the per-project notice looks at.
		if result.Notice {
			id, err := newID("bug")
			if err != nil {
				return BugReportResult{}, err
			}
			if _, err := tx.Exec(`INSERT INTO bug_report(id,agent_id,project_id,dedup_key,tool,code,message_id,message_no,summary_hash,kind,created_at) VALUES (?,?,?,?,?,?,?,?,?,'notice',?)`,
				id, agentID, projectID, key, report.Tool, report.Code, result.MessageID, result.No, hash, now.Format(timestampLayout)); err != nil {
				return BugReportResult{}, err
			}
		}
		return result, nil
	}
	id, err := newID("bug")
	if err != nil {
		return BugReportResult{}, err
	}
	if _, err := tx.Exec(`INSERT INTO bug_report(id,agent_id,project_id,dedup_key,tool,code,message_id,message_no,summary_hash,room_id,delivered_to,wake_skipped,created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, agentID, projectID, key, report.Tool, report.Code, result.MessageID, result.No, bugSummaryHash(report.Summary), result.roomID, result.DeliveredTo, result.wakeSkipped, now.Format(timestampLayout)); err != nil {
		return BugReportResult{}, err
	}
	return result, nil
}

// checkBugReportRate refuses the agent that already filed BugReportsPerAgentPerHour rows (reports and notices alike) in the window. It runs before
// anything is written, on every path that writes a report or a home-room notice.
func (tx *Tx) checkBugReportRate(agentID string, now time.Time) error {
	var recent int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM bug_report WHERE agent_id=? AND created_at>=?`, agentID, now.Add(-BugReportRateWindow).Format(timestampLayout)).Scan(&recent); err != nil {
		return err
	}
	if recent >= BugReportsPerAgentPerHour {
		return ErrBugReportRateLimit
	}
	return nil
}

// bugDeliveryAlive says whether an earlier report's delivery can still be pointed at: its chat exists and is open, and its recipient is still
// who a report would go to now (the configured target while it is active, else the instance owner), still a member of it, and was woken by the
// report (the caller skips rows recorded as wake_skipped). A chat that was archived, closing or deleted,
// a target that stopped or changed, and a report with nobody to take it are not alive.
func (tx *Tx) bugDeliveryAlive(roomID, deliveredTo, recipient string) (bool, error) {
	if recipient == "" || deliveredTo != recipient || roomID == "" {
		return false, nil
	}
	var lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, roomID).Scan(&lifecycle); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if lifecycle != "open" {
		return false, nil
	}
	// The recipient must still be in the chat: an owner who left it is not reading, so the report is delivered again (and the owner restored).
	var member int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_id=? AND left_at IS NULL`, roomID, deliveredTo).Scan(&member); err != nil {
		return false, err
	}
	return member > 0, nil
}

// bugReportTargetAgent resolves the configured target to an agent that can take the report. It answers "" for an empty target, one that does
// not resolve, the reporter itself, and an agent that is not active, revoked or in an archived project, so the report goes to the instance owner.
func (tx *Tx) bugReportTargetAgent(agentID, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", nil
	}
	projectID := ""
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, agentID).Scan(&projectID); err != nil {
		return "", err
	}
	id, err := tx.resolveDMTarget(agentID, projectID, false, true, target)
	if err != nil {
		var notFound *AgentNotFoundError
		var ambiguous *AgentAmbiguousError
		if errors.Is(err, ErrForbidden) || errors.As(err, &notFound) || errors.As(err, &ambiguous) {
			return "", nil
		}
		return "", err
	}
	if id == agentID {
		return "", nil
	}
	var desired string
	var revoked, archived bool
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired,a.revoked_at IS NOT NULL,p.archived_at IS NOT NULL FROM agent a JOIN project p ON p.id=a.project_id WHERE a.id=?`, id).Scan(&desired, &revoked, &archived)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if desired != "active" || revoked || archived {
		return "", nil
	}
	return id, nil
}

// bugChatKeyPrefix starts the key of every chat that carries one reporter's bug reports to one recipient (bugChatKey). It is neither the key of the
// chat a person opens from an agent's card (userAgentDMKey) nor of a chat between two agents (agentDMKey), so those never share a room with it.
const bugChatKeyPrefix = "bugreport:"

// notBugChatSQL narrows a query over room (no alias) to the chats that are not the carrier of a bug report, found by the report rows that name them. They are created by the reporter, but they are not chats it chose to open, so
// they must not count against the new-chats-an-hour limit of dm_agent.
const notBugChatSQL = ` AND id NOT IN (SELECT room_id FROM bug_report WHERE room_id<>'')`

// messageInBugChat says whether the message's room is a bug-report chat: the report's free text may carry "#N" from pasted diagnostics, and a
// message of a bug chat never creates a citation grant (F005) -- the chat is the instance owner's alone, and a grant here would hand the
// recipient a cross-project citation the report never meant to give. The check fails closed: a read error refuses the grant branches, so a
// broken read can never open a citation.
//
// bugChatLookupWatch is the seam that keeps the read honest where it is run: InsertMessage decides which messages pay this room read (only
// ones a grant branch could fire for), and a test registers a callback here to count the reads its own rooms were charged, so the narrowing
// cannot quietly widen or cut a grant path. Production code never registers one.
var bugChatLookupWatch atomic.Pointer[func(string)]

func (tx *Tx) messageInBugChat(roomID string) (bool, error) {
	if note := bugChatLookupWatch.Load(); note != nil {
		(*note)(roomID)
	}
	var bug bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(dm_key,'') LIKE '`+bugChatKeyPrefix+`%' FROM room WHERE id=?`, roomID).Scan(&bug); err != nil {
		return false, err
	}
	return bug, nil
}

func bugChatKey(recipientID, agentID string) string {
	return bugChatKeyPrefix + agentID + ":" + recipientID
}

// openBugChat finds or creates the chat that carries the reporter's bug reports to one recipient (the configured target agent, or the instance
// owner), and reopens it when it was archived or closing. Every bug chat follows the same rule, whoever the recipient is: it lives in the
// chats-between-agents project (AgentDMProjectID) under the bugChatKey, its members are the reporter, the recipient and the instance owner, and
// agentChatPeopleSQL (chat_people.go), the one rule behind every reader and event of such a chat, admits only the first account to a key with
// bugChatKeyPrefix, so no project membership gives access to it and it is never offered. A room of the reporter's project would need a membership the owner may not have.
// It answers "" when the chat cannot take a report.
func (tx *Tx) openBugChat(recipientID, ownerID, agentID string) (string, error) {
	key := bugChatKey(recipientID, agentID)
	var roomID, lifecycle string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,lifecycle FROM room WHERE dm_key=?`, key).Scan(&roomID, &lifecycle)
	switch {
	case err == nil:
		if lifecycle == "closed" || lifecycle == "closing" {
			if err := tx.reopenAgentChat(roomID, "report_bug", agentID, agentChatDMReopenedLine); err != nil {
				return "", err
			}
		} else if lifecycle != "open" {
			return "", nil
		}
	case errors.Is(err, sql.ErrNoRows):
		var slug string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT slug FROM agent WHERE id=?`, agentID).Scan(&slug); err != nil {
			return "", err
		}
		room, err := tx.CreateRoom(Room{ProjectID: AgentDMProjectID, Kind: "dm", DMKey: key, Title: "bug reports from " + slug, CreatedBy: agentID})
		if err != nil {
			return "", err
		}
		roomID = room.ID
	default:
		return "", err
	}
	members := [][2]string{{"agent", agentID}}
	if strings.HasPrefix(recipientID, "agt_") {
		members = append(members, [2]string{"agent", recipientID})
	}
	if ownerID != "" {
		members = append(members, [2]string{"user", ownerID})
	}
	for _, m := range members {
		var in int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind=? AND member_id=? AND left_at IS NULL`, roomID, m[0], m[1]).Scan(&in); err != nil {
			return "", err
		}
		if in == 0 {
			if err := tx.addMemberOnly(roomID, m[0], m[1], false); err != nil {
				return "", err
			}
		}
	}
	return roomID, nil
}

// knownBugReport answers a duplicate: the delivery is deduplicated instance-wide, but the people of a project that has not heard of the bug yet
// (no report or notice of this key in the window for the reporter's project) get one home-room notice naming the first report's number, so
// each project's people are told once. A repeat in a project that was told gets nothing more.
func (tx *Tx) knownBugReport(agentID, projectID, slug, key string, report BugReport, firstID string, firstNo int64, now time.Time) (BugReportResult, error) {
	result := BugReportResult{Status: "already_reported", No: firstNo, MessageID: firstID}
	var told int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM bug_report WHERE project_id=? AND dedup_key=? AND created_at>=?`,
		projectID, key, now.Add(-BugReportDedupWindow).Format(timestampLayout)).Scan(&told); err != nil || told > 0 {
		return result, err
	}
	var homeRoom string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' ORDER BY created_at,id LIMIT 1`, projectID).Scan(&homeRoom); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return result, nil
		}
		return result, err
	}
	// The notice is written, so it goes through the same hourly limit as a report, before anything is written.
	if err := tx.checkBugReportRate(agentID, now); err != nil {
		return result, err
	}
	line := fmt.Sprintf("Agent %s hit a known aimebu bug (report #%d): %s", slug, firstNo, TruncateRunes(strings.Join(strings.Fields(report.Summary), " "), BugReportNoticeSummary))
	if _, err := tx.InsertMessage(Message{RoomID: homeRoom, AuthorKind: "system", AuthorID: "system", Body: line}); err != nil {
		return result, err
	}
	id, err := newID("bug")
	if err != nil {
		return result, err
	}
	if _, err := tx.Exec(`INSERT INTO bug_report(id,agent_id,project_id,dedup_key,tool,code,message_id,message_no,kind,created_at) VALUES (?,?,?,?,?,?,?,?,'notice',?)`,
		id, agentID, projectID, key, report.Tool, report.Code, firstID, firstNo, now.Format(timestampLayout)); err != nil {
		return result, err
	}
	result.Notice = true
	return result, nil
}
