package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func (f dmFixture) lifecycle(t *testing.T, roomID string) string {
	t.Helper()
	var lifecycle string
	if err := f.s.db.QueryRow(`SELECT lifecycle FROM room WHERE id=?`, roomID).Scan(&lifecycle); err != nil {
		t.Fatal(err)
	}
	return lifecycle
}

func (f dmFixture) stop(t *testing.T, agent Agent) {
	t.Helper()
	var rev int64
	if err := f.s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, agent.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(context.Background(), func(tx *Tx) error {
		_, err := tx.setAgentDesiredTrusted(agent.ID, f.owner, "stopped", rev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f dmFixture) resume(t *testing.T, agent Agent) {
	t.Helper()
	var rev int64
	if err := f.s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, agent.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(context.Background(), func(tx *Tx) error {
		_, err := tx.setAgentDesiredTrusted(agent.ID, f.owner, "active", rev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f dmFixture) systemLines(t *testing.T, roomID, body string) int {
	t.Helper()
	var n int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body=?`, roomID, body).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStoppingAnAgentArchivesItsAgentChatsOnly(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	chat := f.open(t, f.lead1, f.worker2)
	other := f.open(t, f.lead1, f.lead2)
	if _, err := f.s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_pal','pal','h','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_pal','owner')`, f.p1.ID); err != nil {
		t.Fatal(err)
	}
	human, err := f.s.OpenDM(ctx, "usr_pal", f.worker1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.InsertMessage(Message{RoomID: chat.ID, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "hello"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.stop(t, f.worker2)
	if got := f.lifecycle(t, chat.ID); got != "closed" {
		t.Fatalf("chat with the stopped agent is %q", got)
	}
	if got := f.lifecycle(t, other.ID); got != "open" {
		t.Fatalf("a chat without the stopped agent is %q", got)
	}
	if n := f.systemLines(t, chat.ID, agentChatStoppedLine); n != 1 {
		t.Fatalf("stop notices=%d", n)
	}
	var messages int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='agent'`, chat.ID).Scan(&messages); err != nil || messages != 1 {
		t.Fatalf("history kept=%d %v", messages, err)
	}
	// A person's chat with the agent that stops is untouched.
	f.stop(t, f.worker1)
	if got := f.lifecycle(t, human.ID); got != "open" {
		t.Fatalf("human chat is %q", got)
	}
	// The owner's list of chats to join shows only the open ones.
	offers, err := f.s.AgentDMOffers(ctx, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, offer := range offers {
		if offer.ID == chat.ID {
			t.Fatal("an archived chat is still offered")
		}
	}
	if len(offers) != 1 || offers[0].ID != other.ID {
		t.Fatalf("offers=%+v", offers)
	}
}

func TestResumingAnAgentReopensItsArchivedAgentChats(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	chat := f.open(t, f.lead1, f.worker2)
	pair := f.open(t, f.worker1, f.worker2)
	f.stop(t, f.worker2)
	f.stop(t, f.worker1)
	// The other agent of the pair is still stopped, so only a chat without a stopped agent reopens.
	f.resume(t, f.worker2)
	if got := f.lifecycle(t, chat.ID); got != "open" {
		t.Fatalf("chat with a live pair is %q", got)
	}
	if got := f.lifecycle(t, pair.ID); got != "closed" {
		t.Fatalf("chat with a stopped agent left is %q", got)
	}
	f.resume(t, f.worker1)
	if got := f.lifecycle(t, pair.ID); got != "open" {
		t.Fatalf("pair is %q", got)
	}
	if n := f.systemLines(t, chat.ID, agentChatResumedLine); n != 1 {
		t.Fatalf("resume notices=%d", n)
	}
	// A chat archived by hand stays archived through a stop and a resume.
	manual := f.open(t, f.lead1, f.lead2)
	if _, err := f.s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, manual.ID); err != nil {
		t.Fatal(err)
	}
	f.stop(t, f.lead2)
	f.resume(t, f.lead2)
	if got := f.lifecycle(t, manual.ID); got != "closed" {
		t.Fatalf("manually archived chat is %q", got)
	}
}

func TestMigrationArchivesChatsOfStoppedAgents(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	stopped := f.open(t, f.lead1, f.worker2)
	live := f.open(t, f.lead1, f.lead2)
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, f.worker2.ID); err != nil {
		t.Fatal(err)
	}
	// The migration runner starts after the highest applied version, so replay this migration and its later neighbours together.
	if _, err := f.s.db.Exec(`DELETE FROM schema_version WHERE version>=153`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, f.s.db, 0); err != nil {
		t.Fatal(err)
	}
	if got := f.lifecycle(t, stopped.ID); got != "closed" {
		t.Fatalf("chat of a stopped agent is %q", got)
	}
	if got := f.lifecycle(t, live.ID); got != "open" {
		t.Fatalf("chat of live agents is %q", got)
	}
	if n := f.systemLines(t, stopped.ID, agentChatStoppedLine); n != 1 {
		t.Fatalf("notices=%d", n)
	}
	// Resuming the agent brings the cleaned-up chat back.
	f.resume(t, f.worker2)
	if got := f.lifecycle(t, stopped.ID); got != "open" {
		t.Fatalf("after resume %q", got)
	}
}

// Migration 153 replays on a database that has not yet seen migration 155: the chat cleanup must withdraw pending work using the event
// columns that exist at 153, so the later migrations can add raw_hash to rows it wrote.
func TestMigration153WithdrawsPendingWorkOnPreRawHashDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "v152.sqlite"), 152)
	defer db.Close()
	hasRawHash := func() bool {
		rows, err := db.Query(`PRAGMA table_info(event)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var cid int
			var name, ctype string
			var notnull, pk int
			var dflt any
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			if name == "raw_hash" {
				return true
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return false
	}
	if hasRawHash() {
		t.Fatal("a database at 152 must not have event.raw_hash yet")
	}
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','main','/tmp/main','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','p1','m1','/tmp/main')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,desired,observed,created_by,created_at)
		 SELECT 'a1','stopped','p1',id,'fake','test','test','test','m1','c1','kh1','stopped','stopped','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,desired,observed,created_by,created_at)
		 SELECT 'a2','live','p1',id,'fake','test','test','test','m1','c1','kh2','active','idle','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses1','a1',0,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses2','a2',0,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO room(id,project_id,depth,kind,dm_key,lifecycle,title,created_by,created_at) VALUES ('chat1','` + AgentDMProjectID + `',1,'dm','agents:a1:a2','open','chat','a1','2026-01-01T00:00:00Z')`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES ('chat1','agent','a1','2026-01-01T00:00:00Z')`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES ('chat1','agent','a2','2026-01-01T00:00:00Z')`,
		`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at) VALUES ('msg1',10,'chat1','agent','a2','hello','[]','2026-01-01T00:00:00Z')`,
		`INSERT INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at) VALUES ('note1','a2','msg1','chat1','dispatched','worker','2026-01-01T00:00:00Z')`,
		`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('turn1','a2','ses2',0,'chat1',1,'normal','pending')`,
		`INSERT INTO turn_note(turn_id,note_id) VALUES ('turn1','note1')`,
		`INSERT INTO inbox_item(id,project_id,room_id,agent_id,kind,options_json,state,requester_kind,requester_id,created_at) VALUES ('card_q','` + AgentDMProjectID + `','chat1','a2','question','{"text":"q","options":["yes","no"]}','open','agent','a2','2026-01-01T00:00:00Z')`,
		`INSERT INTO inbox_item(id,project_id,room_id,agent_id,kind,state,requester_kind,requester_id,created_at) VALUES ('card_a','` + AgentDMProjectID + `','chat1','a2','approval','open','agent','a2','2026-01-01T00:00:00Z')`,
		`INSERT INTO boundary_pending(inbox_id,agent_id,machine_id,canonical_path,operation,requested_by_kind,requested_by_id,created_at) VALUES ('card_q','a2','m1','/tmp/main','spawn','agent','a2','2026-01-01T00:00:00Z')`,
		`INSERT INTO inbox_item(id,project_id,room_id,turn_id,agent_id,kind,state,requester_kind,requester_id,created_at) VALUES ('card_r','` + AgentDMProjectID + `','chat1','turn1','a1','recovery','open','system','system','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	if err := migrateUpTo(ctx, db, 153); err != nil {
		t.Fatal(err)
	}
	if hasRawHash() {
		t.Fatal("migration 153 must not need event.raw_hash, added by 155")
	}
	var lifecycle string
	if err := db.QueryRow(`SELECT lifecycle FROM room WHERE id='chat1'`).Scan(&lifecycle); err != nil || lifecycle != "closed" {
		t.Fatalf("chat lifecycle=%q err=%v", lifecycle, err)
	}
	var noticed int
	if err := db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id='chat1' AND author_kind='system' AND body=?`, agentChatStoppedLine).Scan(&noticed); err != nil || noticed != 1 {
		t.Fatalf("stop notice count=%d err=%v", noticed, err)
	}
	var exec, outcome, settle string
	if err := db.QueryRow(`SELECT exec,outcome,settle FROM turn WHERE id='turn1'`).Scan(&exec, &outcome, &settle); err != nil || exec != "killed" || outcome != "cancelled" || settle != "settled" {
		t.Fatalf("turn exec=%q outcome=%q settle=%q err=%v", exec, outcome, settle, err)
	}
	var noteState string
	if err := db.QueryRow(`SELECT state FROM note WHERE id='note1'`).Scan(&noteState); err != nil || noteState != "queued" {
		t.Fatalf("note state=%q err=%v", noteState, err)
	}
	var withdrawn int
	if err := db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE id IN ('card_q','card_a') AND state='withdrawn' AND resolved_by='system (chat archived)'`).Scan(&withdrawn); err != nil || withdrawn != 2 {
		t.Fatalf("withdrawn cards=%d err=%v", withdrawn, err)
	}
	var boundary string
	if err := db.QueryRow(`SELECT state FROM boundary_pending WHERE inbox_id='card_q'`).Scan(&boundary); err != nil || boundary != "withdrawn" {
		t.Fatalf("boundary state=%q err=%v", boundary, err)
	}
	var recovery string
	if err := db.QueryRow(`SELECT state FROM inbox_item WHERE id='card_r'`).Scan(&recovery); err != nil || recovery != "resolved" {
		t.Fatalf("recovery state=%q err=%v", recovery, err)
	}
	var closed, cancelled, resolved int
	if err := db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM event WHERE kind='room_closed' AND room_id='chat1'),
		(SELECT COUNT(*) FROM event WHERE kind='turn_dispatch_cancelled' AND turn_id='turn1'),
		(SELECT COUNT(*) FROM event WHERE kind='inbox_item_resolved' AND room_id='chat1')`).Scan(&closed, &cancelled, &resolved); err != nil || closed != 1 || cancelled != 1 || resolved < 3 {
		t.Fatalf("events closed=%d cancelled=%d resolved=%d err=%v", closed, cancelled, resolved, err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	var total, missing int
	if err := db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(raw_hash IS NULL),0) FROM event`).Scan(&total, &missing); err != nil || total == 0 || total != missing {
		t.Fatalf("after later migrations events=%d with null raw_hash=%d err=%v", total, missing, err)
	}
}

func TestAgentMemberMayArchiveAnAgentChat(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	chat := f.open(t, f.lead1, f.lead2)
	if err := f.s.Tx(context.Background(), func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(chat.ID, f.worker1.ID, chat.LifecycleRev, false, "")
		return err
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent outside the chat: %v", err)
	}
	var closed Room
	if err := f.s.Tx(context.Background(), func(tx *Tx) (err error) {
		closed, _, err = tx.CloseTaskRoomAsTool(chat.ID, f.lead1.ID, chat.LifecycleRev, false, "")
		return err
	}); err != nil {
		t.Fatalf("a member agent: %v", err)
	}
	if closed.Lifecycle == "open" {
		t.Fatalf("room is %q", closed.Lifecycle)
	}
}

func TestDMAgentReopensAnArchivedChat(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	chat := f.open(t, f.lead1, f.lead2)
	if _, err := f.s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, chat.ID); err != nil {
		t.Fatal(err)
	}
	f.leadTurn(t, f.lead1, f.bob)
	result, err := f.dm(t, f.lead1, f.lead2, "back again")
	if err != nil {
		t.Fatal(err)
	}
	if result.RoomID != chat.ID {
		t.Fatalf("a new chat %q was made beside the archived one %q", result.RoomID, chat.ID)
	}
	if got := f.lifecycle(t, chat.ID); got != "open" {
		t.Fatalf("chat is %q", got)
	}
	if n := f.systemLines(t, chat.ID, agentChatDMReopenedLine); n != 1 {
		t.Fatalf("reopen notices=%d", n)
	}
	var reason string
	if err := f.s.db.QueryRow(`SELECT json_extract(payload_json,'$.reason') FROM event WHERE room_id=? AND kind='room_reopened' ORDER BY seq DESC LIMIT 1`, chat.ID).Scan(&reason); err != nil || reason != "dm_agent" {
		t.Fatalf("reopen reason=%q %v", reason, err)
	}
}

func TestArchivingAnAgentChatWithdrawsItsPendingWork(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	chat := f.open(t, f.lead1, f.worker2)
	other := f.open(t, f.lead2, f.worker1)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.db.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	// Undispatched pending turn of the agent that stays, in the chat: withdrawn. Its note goes back to queued.
	exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('trn_wait',?,'ses_lead',0,?,1,'normal','pending')`, f.lead1.ID, chat.ID)
	// A running turn is left alone; a pending turn in another chat is untouched.
	exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('trn_run',?,'ses_boss2',0,?,1,'normal','running')`, f.lead2.ID, chat.ID)
	exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) SELECT 'trn_other',?,id,0,?,1,'normal','pending' FROM session WHERE agent_id=? LIMIT 1`, f.worker1.ID, other.ID, f.worker1.ID)
	for _, room := range []string{chat.ID, other.ID} {
		exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,created_at) VALUES (?,?,?,?,'agent',?,'question',?)`,
			"inb_"+room, AgentDMProjectID, room, f.lead1.ID, f.lead1.ID, timestamp())
	}
	f.stop(t, f.worker2)
	state := func(query, id string) string {
		t.Helper()
		var v string
		if err := f.s.db.QueryRow(query, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := state(`SELECT exec FROM turn WHERE id=?`, "trn_wait"); got != "killed" {
		t.Fatalf("pending turn of the archived chat is %q", got)
	}
	if got := state(`SELECT exec FROM turn WHERE id=?`, "trn_other"); got != "pending" {
		t.Fatalf("pending turn of another chat is %q", got)
	}
	if got := state(`SELECT exec FROM turn WHERE id=?`, "trn_run"); got != "running" {
		t.Fatalf("running turn %q", got)
	}
	if got := state(`SELECT state FROM inbox_item WHERE id=?`, "inb_"+chat.ID); got != "withdrawn" {
		t.Fatalf("inbox item of the archived chat is %q", got)
	}
	if got := state(`SELECT state FROM inbox_item WHERE id=?`, "inb_"+other.ID); got != "open" {
		t.Fatalf("inbox item of another chat is %q", got)
	}
	// Resume still reopens the chat.
	f.resume(t, f.worker2)
	if got := f.lifecycle(t, chat.ID); got != "open" {
		t.Fatalf("after resume %q", got)
	}
}
