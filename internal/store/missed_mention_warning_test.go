package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const missedMentionTestPrefix = "Your message mentioned an agent who received nothing: "

func missedMentionTestAgent(t *testing.T, s *Store, projectID, slug, key string) Agent {
	t.Helper()
	agent, err := s.CreateAgent(context.Background(), Agent{Slug: slug, ProjectID: projectID, RoleID: "role_test",
		Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test",
		KeyHash: key, CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func missedMentionWarningsForTest(t *testing.T, s *Store, agentID string) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT n.delivery_body FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND n.wake_reason='missed_mention' AND m.author_kind='system' ORDER BY n.created_at,n.id`, agentID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		out = append(out, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestForceMentionWarnsSenderPrivately(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	observer := missedMentionTestAgent(t, s, f.project.ID, "observer", "hash-observer")
	if err := s.AddMember(ctx, f.room.ID, "agent", observer.ID); err != nil {
		t.Fatal(err)
	}
	peer := missedMentionTestAgent(t, s, f.project.ID, "peer", "hash-peer")
	routing, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "routing", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET team_flow_room_key='routing' WHERE id=?`, routing.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.agent.ID, peer.ID} {
		if _, err := s.db.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,?,?,?)`, routing.ID, "agent", id, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@peer please review","force":true}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("answer=%+v err=%v", receipt, err)
	}
	var no int64
	if err := s.db.QueryRow(`SELECT no FROM message WHERE id=?`, receipt.MessageIDs[0]).Scan(&no); err != nil {
		t.Fatal(err)
	}
	messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil || len(messages) != 3 {
		t.Fatalf("room messages=%+v err=%v", messages, err)
	}
	placeholder := messages[2]
	if placeholder.Body != "Private delivery notice" || placeholder.AuthorKind != "system" {
		t.Fatalf("visible warning carries details or is missing: %+v", placeholder)
	}
	for _, leaked := range []string{peer.Slug, peer.ID, routing.ID, fmt.Sprintf("#%d", no), "please review"} {
		if strings.Contains(placeholder.Body, leaked) {
			t.Fatalf("visible warning leaked %q: %q", leaked, placeholder.Body)
		}
	}
	for _, message := range messages {
		if strings.HasPrefix(message.Body, "Your message woke nobody: ") {
			t.Fatalf("private warning also raised a generic woke-nobody note: %q", message.Body)
		}
	}
	warnings := missedMentionWarningsForTest(t, s, f.agent.ID)
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], missedMentionTestPrefix) {
		t.Fatalf("private warning notes=%q", warnings)
	}
	for _, want := range []string{fmt.Sprintf("#%d", no), "@" + peer.Slug, peer.ID, routing.ID} {
		if !strings.Contains(warnings[0], want) {
			t.Fatalf("private warning %q lacks %q", warnings[0], want)
		}
	}
	if strings.Contains(warnings[0], "please review") || strings.Contains(warnings[0], "dm_agent") {
		t.Fatalf("private warning quoted the body or ignored the shared room: %q", warnings[0])
	}
	note, err := s.NoteForAgentMessage(ctx, f.agent.ID, placeholder.ID)
	if err != nil || note.WakeReason != "missed_mention" {
		t.Fatalf("sender note=%+v err=%v", note, err)
	}
	if _, err := s.NoteForAgentMessage(ctx, observer.ID, placeholder.ID); err == nil {
		t.Fatal("another room member was woken by the private warning")
	}
	if pointers, err := s.ListMessagesAfter(ctx, routing.ID, 0); err != nil || len(pointers) != 0 {
		t.Fatalf("force must not forward a pointer: %+v err=%v", pointers, err)
	}
	// Delivery to the sender carries the private body and reason, not the visible placeholder.
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, timestamp(), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch=%+v ready=%t err=%v", delivery, ready, err)
	}
	foundPrivate := false
	for _, note := range delivery.Notes {
		if note.Body == warnings[0] && strings.Contains(note.Why, "private delivery notice") {
			foundPrivate = true
		}
	}
	if !foundPrivate {
		t.Fatalf("dispatch=%+v, want private body %q", delivery, warnings[0])
	}
	// A replay of the same answer adds neither another warning nor another message.
	if replay, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw); err != nil || replay.Result != "committed" {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	if again := missedMentionWarningsForTest(t, s, f.agent.ID); len(again) != 1 {
		t.Fatalf("replay created another warning: %q", again)
	}
	if again, _ := s.ListMessagesAfter(ctx, f.room.ID, 0); len(again) != len(messages) {
		t.Fatalf("replay created another message: %+v", again)
	}
}

func TestForceMentionWithoutSharedRoomAndExclusions(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	observer := missedMentionTestAgent(t, s, f.project.ID, "observer", "hash-observer")
	if err := s.AddMember(ctx, f.room.ID, "agent", observer.ID); err != nil {
		t.Fatal(err)
	}
	peer := missedMentionTestAgent(t, s, f.project.ID, "peer", "hash-peer")
	revoked := missedMentionTestAgent(t, s, f.project.ID, "revokedpeer", "hash-revoked")
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at=? WHERE id=?`, timestamp(), revoked.ID); err != nil {
		t.Fatal(err)
	}
	body := "@observer done; @peer please check @worker @revokedpeer @all @nobody `@peer` \\@peer"
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":%q,"force":true}]}`, f.room.ID, body)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("answer=%+v err=%v", receipt, err)
	}
	var no int64
	if err := s.db.QueryRow(`SELECT no FROM message WHERE id=?`, receipt.MessageIDs[0]).Scan(&no); err != nil {
		t.Fatal(err)
	}
	// The present recipient still gets its ordinary mention note.
	got := wakeReasons(t, s, receipt.MessageIDs[0])
	if !sameWakes(got, map[string]string{"observer": "mention"}) {
		t.Fatalf("mixed force recipients=%v, want observer mention and no wake for absent peer", got)
	}
	warnings := missedMentionWarningsForTest(t, s, f.agent.ID)
	if len(warnings) != 1 {
		t.Fatalf("private warnings=%q", warnings)
	}
	w := warnings[0]
	for _, want := range []string{fmt.Sprintf("#%d", no), "@" + peer.Slug, peer.ID, "dm_agent", "relay", "short pointer"} {
		if !strings.Contains(w, want) {
			t.Fatalf("private warning %q lacks %q", w, want)
		}
	}
	for _, unwanted := range []string{observer.ID, peer.Slug + " please check", revoked.ID, "@revokedpeer", "@all", "@nobody", "@worker"} {
		if strings.Contains(w, unwanted) {
			t.Fatalf("private warning %q included excluded token or body text %q", w, unwanted)
		}
	}
	if strings.Contains(w, "post a short pointer in #") {
		t.Fatalf("warning recommended a shared room where none exists: %q", w)
	}
	if n := strings.Count(w, "@"+peer.Slug); n != 1 {
		t.Fatalf("repeated mention produced %d entries for peer: %q", n, w)
	}
	messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil || len(messages) != 3 {
		t.Fatalf("room messages=%+v err=%v", messages, err)
	}
	for _, message := range messages {
		for _, leaked := range []string{peer.Slug, peer.ID, revoked.ID, "please check", "dm_agent"} {
			if strings.Contains(message.Body, leaked) && message.AuthorKind != "agent" {
				t.Fatalf("visible system message leaked %q: %q", leaked, message.Body)
			}
		}
		if strings.HasPrefix(message.Body, "Your message woke nobody: ") {
			t.Fatalf("warning message raised a generic woke-nobody note too: %q", message.Body)
		}
	}
}

func TestMissedMentionWarningDoesNotChain(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	peer := missedMentionTestAgent(t, s, f.project.ID, "peer", "hash-peer")
	first := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@peer one","force":true}]}`, f.room.ID)
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, first); err != nil || receipt.Result != "committed" {
		t.Fatalf("first receipt=%+v err=%v", receipt, err)
	}
	warnings := missedMentionWarningsForTest(t, s, f.agent.ID)
	if len(warnings) != 1 {
		t.Fatalf("first warnings=%q", warnings)
	}
	messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil || len(messages) != 3 {
		t.Fatalf("messages=%+v err=%v", messages, err)
	}
	warningNote, err := s.NoteForAgentMessage(ctx, f.agent.ID, messages[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`, timestamp(), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(ctx, Turn{AgentID: f.agent.ID, SessionID: "ses_test", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, warningNote.ID); err != nil {
		t.Fatal(err)
	}
	second := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@peer again","force":true}]}`, f.room.ID)
	if receipt, err := applyCandidate(t, s, turn, f.agent.ID, 0, second); err != nil || receipt.Result != "committed" {
		t.Fatalf("second receipt=%+v err=%v", receipt, err)
	}
	if after := missedMentionWarningsForTest(t, s, f.agent.ID); len(after) != 1 {
		t.Fatalf("a turn woken by the warning emitted another: %q", after)
	}
	_ = peer
}

func TestNormalMixedMentionWarnsOnlyUnsharedAbsentAgent(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	present := missedMentionTestAgent(t, s, f.project.ID, "presentpeer", "hash-present")
	if err := s.AddMember(ctx, f.room.ID, "agent", present.ID); err != nil {
		t.Fatal(err)
	}
	sharedPeer := missedMentionTestAgent(t, s, f.project.ID, "sharedpeer", "hash-shared")
	unshared := missedMentionTestAgent(t, s, f.project.ID, "unsharedpeer", "hash-unshared")
	shared, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "shared", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.agent.ID, sharedPeer.ID} {
		if err := s.AddMember(ctx, shared.ID, "agent", id); err != nil {
			t.Fatal(err)
		}
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@presentpeer done; @sharedpeer and @unsharedpeer please check"}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("answer=%+v err=%v", receipt, err)
	}
	var no int64
	if err := s.db.QueryRow(`SELECT no FROM message WHERE id=?`, receipt.MessageIDs[0]).Scan(&no); err != nil {
		t.Fatal(err)
	}
	warnings := missedMentionWarningsForTest(t, s, f.agent.ID)
	if len(warnings) != 1 {
		t.Fatalf("warnings=%q", warnings)
	}
	for _, want := range []string{fmt.Sprintf("#%d", no), "@" + unshared.Slug, unshared.ID, "dm_agent"} {
		if !strings.Contains(warnings[0], want) {
			t.Fatalf("warning %q lacks %q", warnings[0], want)
		}
	}
	for _, unwanted := range []string{sharedPeer.ID, shared.ID, "please check"} {
		if strings.Contains(warnings[0], unwanted) {
			t.Fatalf("warning %q included shared/forwarded agent or body %q", warnings[0], unwanted)
		}
	}
	pointers, err := s.ListMessagesAfter(ctx, shared.ID, 0)
	if err != nil || len(pointers) != 1 || !strings.Contains(pointers[0].Body, "#"+fmt.Sprint(no)) || !strings.Contains(pointers[0].Body, "mentioned you in #"+f.room.ID) {
		t.Fatalf("shared pointer=%+v err=%v", pointers, err)
	}
	if got := wakeReasons(t, s, receipt.MessageIDs[0]); !sameWakes(got, map[string]string{"presentpeer": "mention"}) {
		t.Fatalf("original message wakes=%v", got)
	}
	if n, err := s.NoteForAgentMessage(ctx, sharedPeer.ID, pointers[0].ID); err != nil || n.WakeReason == "" {
		t.Fatalf("shared peer pointer note=%+v err=%v", n, err)
	}
	messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil || len(messages) != 3 {
		t.Fatalf("room messages=%+v err=%v", messages, err)
	}
	for _, message := range messages {
		if strings.Contains(message.Body, unshared.ID) || strings.Contains(message.Body, "@"+unshared.Slug) {
			if message.ID != receipt.MessageIDs[0] {
				t.Fatalf("visible system message leaked the missed agent: %q", message.Body)
			}
		}
	}
}

func TestCorrectionTurnForceWarning(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, true)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	peer := missedMentionTestAgent(t, s, f.project.ID, "peer", "hash-peer")
	first, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, `{"messages":[`)
	if err != nil || first.Result != "correction_requested" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 0, true, false); err != nil {
		t.Fatal(err)
	}
	correction, err := s.CorrectionTurn(ctx, f.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if correction.Mode != "correction" {
		t.Fatalf("correction turn mode=%q", correction.Mode)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@peer corrected","force":true}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, correction, f.agent.ID, 1, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
		t.Fatalf("correction=%+v err=%v", receipt, err)
	}
	warnings := missedMentionWarningsForTest(t, s, f.agent.ID)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "@"+peer.Slug) || !strings.Contains(warnings[0], peer.ID) {
		t.Fatalf("correction warnings=%q", warnings)
	}
	var no int64
	if err := s.db.QueryRow(`SELECT no FROM message WHERE id=?`, receipt.MessageIDs[0]).Scan(&no); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warnings[0], fmt.Sprintf("#%d", no)) {
		t.Fatalf("warning %q lacks correction message number %d", warnings[0], no)
	}
}

func TestForceMentionWarningListsMultipleMessagesAndRecipients(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET kind='task' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	sharedPeer := missedMentionTestAgent(t, s, f.project.ID, "sharedpeer", "hash-shared")
	unsharedPeer := missedMentionTestAgent(t, s, f.project.ID, "unsharedpeer", "hash-unshared")
	shared, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "shared", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.agent.ID, sharedPeer.ID} {
		if err := s.AddMember(ctx, shared.ID, "agent", id); err != nil {
			t.Fatal(err)
		}
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@sharedpeer @unsharedpeer @sharedpeer first","force":true},{"room":%q,"body":"@sharedpeer @unsharedpeer second","force":true}]}`, f.room.ID, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 2 {
		t.Fatalf("answer=%+v err=%v", receipt, err)
	}
	var no1, no2 int64
	if err := s.db.QueryRow(`SELECT no FROM message WHERE id=?`, receipt.MessageIDs[0]).Scan(&no1); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT no FROM message WHERE id=?`, receipt.MessageIDs[1]).Scan(&no2); err != nil {
		t.Fatal(err)
	}
	warnings := missedMentionWarningsForTest(t, s, f.agent.ID)
	if len(warnings) != 1 {
		t.Fatalf("want one warning note per answer, got %q", warnings)
	}
	w := warnings[0]
	if strings.Count(w, "@sharedpeer") != 2 || strings.Count(w, sharedPeer.ID) != 2 || strings.Count(w, "@unsharedpeer") != 2 || strings.Count(w, unsharedPeer.ID) != 2 {
		t.Fatalf("want one entry per recipient per message, got %q", w)
	}
	for _, want := range []string{fmt.Sprintf("#%d @sharedpeer", no1), fmt.Sprintf("#%d @sharedpeer", no2), fmt.Sprintf("#%d @unsharedpeer", no1), fmt.Sprintf("#%d @unsharedpeer", no2), "post a short pointer in #" + shared.ID, "dm_agent"} {
		if !strings.Contains(w, want) {
			t.Fatalf("warning %q lacks %q", w, want)
		}
	}
	messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil || len(messages) != 4 || messages[3].Body != "Private delivery notice" {
		t.Fatalf("room messages=%+v err=%v", messages, err)
	}
	if pointers, err := s.ListMessagesAfter(ctx, shared.ID, 0); err != nil || len(pointers) != 0 {
		t.Fatalf("force forwarded a pointer: %+v err=%v", pointers, err)
	}
}
