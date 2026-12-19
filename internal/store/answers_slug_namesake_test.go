package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// createStoppedNamesake creates an agent that no longer holds its name under
// the name-free rule (desired stopped, stopped before the cutoff, home room
// closed), first under a unique provisional slug, then renamed to the shared
// slug by SQL (migration 137 dropped the per-project slug UNIQUE).
func createStoppedNamesake(t *testing.T, s *Store, projectID, provisional, slug string) string {
	t.Helper()
	agent, err := s.CreateAgent(context.Background(), Agent{Slug: provisional, ProjectID: projectID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-" + provisional, CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	home, err := s.CreateRoom(context.Background(), Room{ProjectID: projectID, Kind: "task", Title: "closed-home-" + provisional, CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, home.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET slug=?, desired='stopped', observed='stopped', stopped_at=?, home_room_id=? WHERE id=?`, slug, nameFreeCutoff(), home.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	return agent.ID
}

// A live agent holding a slug that stopped namesakes also hold is found by an
// unqualified @slug mention when it is a current member of the target room:
// the answer is delivered and addressed to the live member, never held on a
// stopped namesake's row.
func TestSlugMentionResolvesCurrentMemberOverStoppedNamesakes(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	var stoppedIDs []string
	for i := 0; i < 10; i++ {
		stoppedIDs = append(stoppedIDs, createStoppedNamesake(t, s, f.project.ID, fmt.Sprintf("nate3-old%d", i), "nate3"))
	}
	live, err := s.CreateAgent(ctx, Agent{Slug: "nate3-live", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-nate3-live", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET slug='nate3' WHERE id=?`, live.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", live.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@nate3 please look"}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Result != "committed" {
		t.Fatalf("the live member must be delivered to, not held: receipt=%+v stopped=%v", receipt, stoppedIDs)
	}
	for _, stopped := range stoppedIDs {
		if strings.Contains(receipt.Error, stopped) {
			t.Fatalf("the hold named a stopped namesake %s: %+v", stopped, receipt)
		}
	}
	var delivered string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE room_id=? AND author_kind='agent' ORDER BY no DESC LIMIT 1`, f.room.ID).Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(delivered, live.ID) {
		t.Fatalf("the stored mention must name the live member %s: %q", live.ID, delivered)
	}
}

// A live agent that is not a member of the target room is still a real absent
// addressee: the answer stays held with the existing detail, naming the live
// agent and never a stopped namesake.
func TestSlugMentionStillHoldsRealNonMemberDespiteNamesakes(t *testing.T) {
	s, f := answerFixture(t, false)
	var stoppedIDs []string
	for i := 0; i < 10; i++ {
		stoppedIDs = append(stoppedIDs, createStoppedNamesake(t, s, f.project.ID, fmt.Sprintf("nate4-old%d", i), "nate4"))
	}
	nonMember, err := s.CreateAgent(context.Background(), Agent{Slug: "nate4-live", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-nate4-live", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET slug='nate4' WHERE id=?`, nonMember.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@nate4 please look"}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Result != "held" {
		t.Fatalf("a real non-member must still be held: receipt=%+v", receipt)
	}
	if !strings.Contains(receipt.Error, nonMember.ID) {
		t.Fatalf("the hold must name the live non-member %s: %+v", nonMember.ID, receipt)
	}
	for _, stopped := range stoppedIDs {
		if strings.Contains(receipt.Error, stopped) {
			t.Fatalf("the hold named a stopped namesake %s: %+v", stopped, receipt)
		}
	}
	if !strings.Contains(receipt.Error, "use dm_agent or retry with force:true") {
		t.Fatalf("the held detail must be preserved: %+v", receipt)
	}
}

// A project-qualified token keeps its original lookup exactly: with a stopped
// namesake inserted first and a live same-slug agent last, the hold names the
// stopped row the unordered parent query picked, and the member/live ordering
// must never move a qualified token's resolution.
func TestQualifiedSlugTokenBehaviorUnchanged(t *testing.T) {
	s, f := answerFixture(t, false)
	stopped := createStoppedNamesake(t, s, f.project.ID, "qualname-old", "qualname")
	live, err := s.CreateAgent(context.Background(), Agent{Slug: "qualname-live", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-qualname-live", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET slug='qualname' WHERE id=?`, live.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@qualname@%s please look"}]}`, f.room.ID, strings.ToLower(f.project.Name))
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Result != "held" {
		t.Fatalf("the qualified token must behave exactly as on the parent (held, no shared room): receipt=%+v", receipt)
	}
	if !strings.Contains(receipt.Error, stopped) || strings.Contains(receipt.Error, live.ID) {
		t.Fatalf("the qualified token must still resolve to the row the parent picked (%s, not %s): %+v", stopped, live.ID, receipt)
	}
	if !strings.Contains(receipt.Error, "use dm_agent or retry with force:true") {
		t.Fatalf("the held detail must be preserved: %+v", receipt)
	}
}
