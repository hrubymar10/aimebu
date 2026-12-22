package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// An agent's final answer that mentions an id-shaped token naming no member of
// the room and no known entity is held, and the rejection lists the tokens and
// the members the room's mentions may name.
func TestUnresolvedIDMentionHoldsTheAnswer(t *testing.T) {
	s, f := answerFixture(t, false)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @usr_nosuch and @agt_nosuch here"}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "correction_unavailable" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	for _, want := range []string{"@usr_nosuch", "@agt_nosuch", "do not name members of this room", "valid mentions", "@" + f.agent.ID + " (worker)", "@usr_answers (owner)"} {
		if !strings.Contains(receipt.Error, want) {
			t.Fatalf("rejection %q lacks %q", receipt.Error, want)
		}
	}
	// The wake note repeats the rejection, so the agent can fix the tokens
	// without hunting for the receipt.
	messages, err := s.ListMessagesAfter(context.Background(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[1].AuthorKind != "system" || !strings.Contains(messages[1].Body, "do not name members of this room") || !strings.Contains(messages[1].Body, "valid mentions") || strings.Contains(messages[1].Body, "dm_agent") {
		t.Fatalf("wake note: %+v", messages)
	}
}

// A known person outside the room follows the same rule when named by ID.
func TestKnownPersonIDOutsideRoomIsHeld(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at,disabled_at) VALUES ('usr_ghost','ghost','hash','{}','now','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'operator')`, f.project.ID, "usr_ghost"); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, Project{Name: "elsewhere", Folder: "/tmp/elsewhere"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_other','host2','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_other',?,'mch_other','/tmp/elsewhere/checkout')`, other.ID); err != nil {
		t.Fatal(err)
	}
	foreign, err := s.CreateAgent(ctx, Agent{Slug: "visitor", ProjectID: other.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_other", CheckoutID: "chk_other", KeyHash: "hash", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		miss, warning, err := tx.missedAnswerMention(f.room.ID, f.project.ID, f.agent.ID, "@"+foreign.ID)
		if miss != "" || warning != "" {
			t.Errorf("known foreign agent ID should pass: miss=%q warning=%q", miss, warning)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@usr_ghost is away, @%s works elsewhere"}]}`, f.room.ID, foreign.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || !strings.Contains(receipt.Error, "@usr_ghost names a person who cannot read this room") {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
}

// A person from another project is known to the server but is not a person
// this project can address. Its ID and login must have the same outcome.
func TestForeignPersonIDAndLoginArePlainText(t *testing.T) {
	for _, mention := range []string{"@usr_foreign", "@foreign"} {
		t.Run(mention, func(t *testing.T) {
			s, f := answerFixture(t, false)
			if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at,disabled_at) VALUES ('usr_foreign','foreign','hash','{}','now',NULL)`); err != nil {
				t.Fatal(err)
			}
			raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":%q}]}`, f.room.ID, mention+" has no membership here")
			receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
			if err != nil || receipt.Result != "committed" || len(receipt.Warnings) != 0 {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
		})
	}
}

func TestPresentPersonLoginSharedWithAbsentAgent(t *testing.T) {
	s, f := answerFixture(t, false)
	peer, err := s.CreateAgent(context.Background(), Agent{Slug: "alias", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-alias", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET slug='owner' WHERE id=?`, peer.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@owner please look"}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.Warnings) != 1 || !strings.Contains(receipt.Warnings[0], "@owner is outside the target room") {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
}

// Code, an @ that a preceding word character claims (an email address), a
// package-style name and a role key are never rejected: they are not mentions.
func TestUnresolvedMentionExemptions(t *testing.T) {
	for _, item := range []struct{ name, body string }{
		{"inline code", "see `@usr_nosuch` first"},
		{"fenced code", "```\n@agt_nosuch\n```"},
		{"email", "write to a@b.c about it"},
		{"glued", "check x@usr_nosuch first"},
		{"packages", "@types/node and @scope/pkg ship today"},
	} {
		t.Run(item.name, func(t *testing.T) {
			s, f := answerFixture(t, false)
			raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":%q}]}`, f.room.ID, item.body)
			receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
			if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
		})
	}
	t.Run("role key", func(t *testing.T) {
		s, f := answerFixture(t, false)
		ctx := context.Background()
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_review','reviewer','Reviewer','body','reviewer')`); err != nil {
			t.Fatal(err)
		}
		reviewer, err := s.CreateAgent(ctx, Agent{Slug: "second", ProjectID: f.project.ID, RoleID: "role_review", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash", CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, f.room.ID, "agent", reviewer.ID); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@reviewer thanks for the pass"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
}

// A word that names a known person who cannot read the room follows the
// absent-agent rule: held alone, a warning beside a present addressee, and
// force publishes as before.
func TestOutsidePersonMentionFollowsTheAbsentAgentRule(t *testing.T) {
	seedGhost := func(t *testing.T, s *Store, projectID string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at,disabled_at) VALUES ('usr_ghost','ghost','hash','{}','now','now')`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'operator')`, projectID, "usr_ghost"); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("held", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedGhost(t, s, f.project.ID)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@ghost please look"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || !strings.Contains(receipt.Error, "@ghost names a person who cannot read this room") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("warning beside a present addressee", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedGhost(t, s, f.project.ID)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@owner done; @ghost helped"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.Warnings) != 1 || !strings.Contains(receipt.Warnings[0], "@ghost is outside the target room") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("known ID warns beside a present addressee", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedGhost(t, s, f.project.ID)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@owner done; @usr_ghost helped"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.Warnings) != 1 || !strings.Contains(receipt.Warnings[0], "@usr_ghost is outside the target room") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("force publishes", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedGhost(t, s, f.project.ID)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@ghost please look","force":true}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
}

// A role key may itself begin with usr_ or agt_ (roleKeyPattern admits it):
// such a token is still a role key of the room. The role-key lookup runs
// after the stored-id lookups (a real id that exists wins over a same-named
// role) and before the project-login fallthrough, so the role resolves and
// the answer publishes; an addressed role beside an outside person publishes
// with the warning instead of holding the whole answer.
func TestPrefixedRoleKeyMentionsResolve(t *testing.T) {
	seedRoleAgent := func(t *testing.T, s *Store, projectID, roomID, roleKey, slug string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES (?,?,'Worker','body',?)`, "role_"+roleKey, roleKey, roleKey); err != nil {
			t.Fatal(err)
		}
		agent, err := s.CreateAgent(context.Background(), Agent{Slug: slug, ProjectID: projectID, RoleID: "role_" + roleKey, Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-" + roleKey, CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(context.Background(), roomID, "agent", agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	seedGhost := func(t *testing.T, s *Store, projectID string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at,disabled_at) VALUES ('usr_ghost','ghost','hash','{}','now','now')`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'operator')`, projectID, "usr_ghost"); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a role key that begins with agt_", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedRoleAgent(t, s, f.project.ID, f.room.ID, "agt_reviewer", "checks")
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@agt_reviewer thanks for the pass"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("a role key that begins with usr_", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedRoleAgent(t, s, f.project.ID, f.room.ID, "usr_ops", "checks")
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@usr_ops thanks for the pass"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("a role in the room beside an outside person publishes with the warning", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedRoleAgent(t, s, f.project.ID, f.room.ID, "reviewer", "checks")
		seedGhost(t, s, f.project.ID)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@reviewer thanks; @ghost helped"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		if len(receipt.Warnings) != 1 || !strings.Contains(receipt.Warnings[0], "@ghost is outside the target room") {
			t.Fatalf("warnings=%+v", receipt.Warnings)
		}
	})
	// A stored id that exists keeps winning over a role of the same name: the
	// disabled user usr_ops is a known entity, so the token is read as that
	// id (outside the room like any known-but-unaddressable entity) and never
	// reaches the role-key lookup that would have addressed the role.
	t.Run("a real id wins over a same-named role", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedRoleAgent(t, s, f.project.ID, f.room.ID, "usr_ops", "checks")
		seedGhost(t, s, f.project.ID)
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at,disabled_at) VALUES ('usr_ops','ops','hash','{}','now','now')`); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@usr_ops and @ghost please look"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || !strings.Contains(receipt.Error, "cannot read this room") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	// Guards for the shape of the hold itself: a truly unknown prefixed token
	// is still held, and force:true still publishes it.
	t.Run("an unknown prefixed token is still held", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedRoleAgent(t, s, f.project.ID, f.room.ID, "agt_reviewer", "checks")
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @agt_nosuch"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || !strings.Contains(receipt.Error, "@agt_nosuch does not name a member of this room") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("force publishes an unresolved prefixed token", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedRoleAgent(t, s, f.project.ID, f.room.ID, "agt_reviewer", "checks")
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @agt_nosuch","force":true}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
}

// A person's message is never held for its mentions: the rejection lives in
// the agent final-answer path alone.
func TestPersonMessageKeepsItsMentionBehavior(t *testing.T) {
	s, f := answerFixture(t, false)
	message, err := s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: "@usr_nosuch @ghost @types/node hello"})
	if err != nil {
		t.Fatal(err)
	}
	if stored := storedBody(t, s, message.ID); stored != "@usr_nosuch @ghost @types/node hello" {
		t.Fatalf("a person's message was rewritten: %q", stored)
	}
}

// A login that itself begins with usr_ or agt_ resolves like the unprefixed
// word it is: an id miss falls through to the project's login lookup, a
// disabled such login follows the outside-the-room rule, and only a truly
// unknown id is held.
func TestPrefixedLoginMentionsResolve(t *testing.T) {
	seedLogin := func(t *testing.T, s *Store, projectID, id, login string, disabled bool) {
		t.Helper()
		disabledAt := "NULL"
		if disabled {
			disabledAt = "'now'"
		}
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at,disabled_at) VALUES (?,?,'hash','{}','now',`+disabledAt+`)`, id, login); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'operator')`, projectID, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a login that begins with usr_", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedLogin(t, s, f.project.ID, "usr_stranger", "usr_alice", false)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@usr_alice thanks for the pass"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("a login that begins with agt_", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedLogin(t, s, f.project.ID, "usr_stranger", "agt_bot", false)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@agt_bot thanks for the pass"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("a disabled prefixed login follows the outside rule", func(t *testing.T) {
		s, f := answerFixture(t, false)
		seedLogin(t, s, f.project.ID, "usr_stranger", "usr_alice", true)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@usr_alice please look"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || !strings.Contains(receipt.Error, "@usr_alice names a person who cannot read this room") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	t.Run("a truly unknown id is still held", func(t *testing.T) {
		s, f := answerFixture(t, false)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @usr_nosuch"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || !strings.Contains(receipt.Error, "@usr_nosuch does not name a member of this room") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
	// force:true covers the unresolved-mention hold: the message commits with
	// the token as plain text (docs/contract.md, docs/adapter.md).
	t.Run("force publishes an unresolved id", func(t *testing.T) {
		s, f := answerFixture(t, false)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @usr_nosuch","force":true}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
	})
}

// nearMissPeer creates a room member and a one-character miss of its id whose
// only near match among the fixture agent and the owner is that member. Two
// ids minted in the same millisecond can share all but their last character,
// which would leave the miss within edit distance two of another member too
// and rob it of its single suggestion, so a candidate whose miss would be
// ambiguous is created but left out of the room and the next slug is tried.
// The same-race miss can also land on the fixture agent's id exactly, which
// resolves instead of suggesting (mentionIDNearMatch returns false for equal
// ids), so an exact id is skipped too.
func nearMissPeer(t *testing.T, s *Store, f executionFixture, slug string) (Agent, string) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		peer, err := s.CreateAgent(ctx, Agent{Slug: fmt.Sprintf("%s%d", slug, i), ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-" + slug, CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		bad := []byte(peer.ID)
		last := len(bad) - 1
		if bad[last] == 'J' {
			bad[last] = 'G'
		} else {
			bad[last] = 'J'
		}
		if strings.EqualFold(string(bad), f.agent.ID) || mentionIDNearMatch(string(bad), f.agent.ID) ||
			strings.EqualFold(string(bad), "usr_answers") || mentionIDNearMatch(string(bad), "usr_answers") {
			continue
		}
		if err := s.AddMember(ctx, f.room.ID, "agent", peer.ID); err != nil {
			t.Fatal(err)
		}
		return peer, string(bad)
	}
	t.Fatalf("no %s id whose one-character miss stays unambiguous within 20 tries", slug)
	return Agent{}, ""
}

// A one-character typo in an id-shaped mention (the 2026-12-20 incident: a J
// where a G belonged) is answered with the member the writer meant: the
// rejection says the token matches nobody and names the one member id within
// edit distance two — the exact one-character case the guard exists for: the
// held token differs from the member's id in a single J/G character. The
// token is echoed as written and no answer is rewritten; the agent corrects it.
func TestUnresolvedMentionSuggestsTheNearbyMember(t *testing.T) {
	s, f := answerFixture(t, false)
	peer, badToken := nearMissPeer(t, s, f, "hal")
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @%s please"}]}`, f.room.ID, badToken)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "correction_unavailable" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	for _, want := range []string{"@" + badToken + " matches nobody", "did you mean @" + peer.ID + " (" + peer.Slug + ")?"} {
		if !strings.Contains(receipt.Error, want) {
			t.Fatalf("rejection %q lacks %q", receipt.Error, want)
		}
	}
	if strings.Contains(receipt.Error, "does not name a member of this room") {
		t.Fatalf("rejection keeps the plain list beside the suggestion: %q", receipt.Error)
	}
	if strings.Contains(receipt.Error, strings.ToLower(badToken)) {
		t.Fatalf("rejection echoes the token lowercased instead of as written: %q", receipt.Error)
	}
	messages, err := s.ListMessagesAfter(context.Background(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The wake note renders a resolved mention as its name, so the suggestion
	// reads with the member's slug there; the receipt carries the id.
	if len(messages) != 2 || messages[1].AuthorKind != "system" || !strings.Contains(messages[1].Body, badToken+" matches nobody") || !strings.Contains(messages[1].Body, "did you mean @"+peer.Slug+" ("+peer.Slug+")?") || !strings.Contains(messages[1].Body, "valid mentions") {
		t.Fatalf("wake note: %+v", messages)
	}
}

// Zero or several near matches leave their token unsuggested, but the other
// tokens' suggestions stand: the phrasing is per token, not all-or-nothing. A
// token equal to a member's id is resolved, not a near miss of another one.
func TestUnresolvedMentionSuggestionsNeedASingleNearMatch(t *testing.T) {
	members := []roomRecipient{
		{id: "agt_aaa1", slug: "one", kind: "agent"},
		{id: "agt_qqq2", slug: "two", kind: "agent"},
		{id: "usr_plain", slug: "carol", kind: "user"},
	}
	plain, got := unresolvedMentionSuggestions(members, []string{"@agt_aaq2", "@agt_aaa9", "@agt_zzzz", "@agt_aaa1"})
	if len(got) != 1 || !strings.Contains(got[0], "@agt_aaa9 matches nobody; did you mean @agt_aaa1 (one)?") {
		t.Fatalf("suggestions=%q, want only the single-near-match token's", got)
	}
	if len(plain) != 3 {
		t.Fatalf("plain=%q, want the several-near-match, no-match and resolved tokens unsuggested", plain)
	}
}

// Mixed tokens in one hold: the token with a single near match gets its
// suggestion, the one without a near match is named without one, and the
// member list follows either way.
func TestUnresolvedMentionMixedTokensKeepTheList(t *testing.T) {
	s, f := answerFixture(t, false)
	peer, badToken := nearMissPeer(t, s, f, "hal")
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @%s and @agt_totally_unknown please"}]}`, f.room.ID, badToken)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "correction_unavailable" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if !strings.Contains(receipt.Error, "@"+badToken+" matches nobody; did you mean @"+peer.ID+" ("+peer.Slug+")?") {
		t.Fatalf("rejection lacks the near-match suggestion: %q", receipt.Error)
	}
	if !strings.Contains(receipt.Error, "@agt_totally_unknown does not name a member of this room") {
		t.Fatalf("rejection lacks the plain phrasing for the unmatched token: %q", receipt.Error)
	}
	if !strings.Contains(receipt.Error, "valid mentions") {
		t.Fatalf("rejection lacks the member list: %q", receipt.Error)
	}
}

// The echo of an unresolved token stays bounded and note-safe the way every
// other token echo is: an id-shaped token longer than SafeToken's cap is cut
// to it, and a character a note cannot carry (the inner @ of an email-shaped
// token) renders as '?'. The suggestion sentence bounds its echo the same way.
func TestUnresolvedMentionEchoStaysBounded(t *testing.T) {
	s, f := answerFixture(t, false)
	long := "agt_" + strings.Repeat("a", 200)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"ping @%s and @usr_x@host.example please"}]}`, f.room.ID, long)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "correction_unavailable" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	bounded := "@" + long[:128]
	if !strings.Contains(receipt.Error, bounded) {
		t.Fatalf("rejection lacks the bounded echo %q: %q", bounded, receipt.Error)
	}
	if strings.Contains(receipt.Error, long) {
		t.Fatalf("rejection echoes the over-long token whole: %q", receipt.Error)
	}
	if !strings.Contains(receipt.Error, "@usr_x?host.example") {
		t.Fatalf("rejection lacks the note-safe email-shaped echo: %q", receipt.Error)
	}
	if strings.Contains(receipt.Error, "@usr_x@host.example") {
		t.Fatalf("rejection echoes the raw inner @: %q", receipt.Error)
	}
}
