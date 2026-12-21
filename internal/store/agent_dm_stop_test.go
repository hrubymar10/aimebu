package store

import (
	"context"
	"errors"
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
