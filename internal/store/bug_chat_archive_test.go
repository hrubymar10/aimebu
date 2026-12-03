package store

import (
	"context"
	"testing"
)

// Bug-report chats must be findable in the archive search: the person's search over closed/archived rooms. A bug chat belongs to the agent-chat
// project (no project of its own), so the search gains one branch: a bug chat is searchable by whoever has a footing in it (agentChatPeopleSQL,
// chatRead), which is the instance owner alone. The search of a project never crosses into one (the query stays project-scoped); the owner
// searches bug chats through the instance-wide route, like the agent-chat list it already reads.
func TestArchiveSearchFindsBugChats(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "the scheduler drops Thursday runs", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
		t.Fatal(err)
	}
	// Archive the chat the way the search reads closed rooms.
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(tx.ctx, `UPDATE room SET lifecycle='closed' WHERE id=?`, room)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The project-scoped searches of p1 and p2 never see the bug chat (it belongs to no project).
	for _, person := range []struct{ name, id, project string }{{"alice (p1 owner)", f.alice, f.p1.ID}, {"bob (p2 operator)", f.bob, f.p2.ID}} {
		hits, err := f.s.ArchiveSearch(ctx, person.project, person.id, "Thursday", 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range hits {
			if hit.RoomID == room {
				t.Errorf("%s's project search finds the bug chat", person.name)
			}
		}
	}
	// The owner's bug-chat search finds it.
	hits, err := f.s.ArchiveSearchBugChats(ctx, f.owner, "Thursday", 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, hit := range hits {
		found = found || hit.RoomID == room
	}
	if !found {
		t.Fatalf("the owner's bug-chat search misses the report; hits=%+v", hits)
	}
	// A non-owner gets nothing: no project membership gives a footing in a bug chat.
	for _, person := range []struct{ name, id string }{{"alice", f.alice}, {"bob", f.bob}, {"vera", f.vera}} {
		hits, err := f.s.ArchiveSearchBugChats(ctx, person.id, "Thursday", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 0 {
			t.Errorf("%s's bug-chat search returns %d hits, want 0", person.name, len(hits))
		}
	}
}

// The project-scoped search must never return a bug chat even if a room's project_id no longer excluded one on its own: the dm_key NOT LIKE
// 'bugreport:%' guard in ArchiveSearch's WHERE (archive_search.go) holds the boundary by itself, so a bug chat whose room row is placed in the
// searched project is still not a hit.
func TestArchiveSearchExcludesABugChatPlacedInTheSearchedProject(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "the scheduler drops Thursday runs", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
		t.Fatal(err)
	}
	// Force the bug chat's room into p1 and close it, so only the dm_key guard keeps it out of p1's project search.
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		if _, err := tx.tx.ExecContext(tx.ctx, `UPDATE room SET project_id=?, lifecycle='closed' WHERE id=?`, f.p1.ID, room); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	hits, err := f.s.ArchiveSearch(ctx, f.p1.ID, f.alice, "Thursday", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range hits {
		if hit.RoomID == room {
			t.Fatalf("the project-scoped search returns the bug chat placed in the searched project")
		}
	}
	// A bug chat moved out of the agent-chat project is out of the bug-chat form's scope too (that form keys on the agent-chat project),
	// so the move is undone before the form check.
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(tx.ctx, `UPDATE room SET project_id=? WHERE id=?`, AgentDMProjectID, room)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ownerHits, err := f.s.ArchiveSearchBugChats(ctx, f.owner, "Thursday", 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, hit := range ownerHits {
		found = found || hit.RoomID == room
	}
	if !found {
		t.Fatalf("the owner's bug-chat search misses the report; hits=%+v", ownerHits)
	}
}

// An `@name` in the bug-chat search names agents of whatever project they belong to: the agents of a bug chat are not in the agent-chat
// project, and a mention is stored by id, so resolving the name only inside that project finds nothing.
func TestArchiveSearchBugChatsResolvesAnAgentNameAcrossProjects(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "ping @boss, the scheduler drops Thursday runs", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room, body string
	if err := f.s.db.QueryRow(`SELECT room_id,body FROM message WHERE id=?`, result.MessageID).Scan(&room, &body); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(tx.ctx, `UPDATE room SET lifecycle='closed' WHERE id=?`, room)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hits, err := f.s.ArchiveSearchBugChats(ctx, f.owner, "@boss", 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, hit := range hits {
		found = found || hit.RoomID == room
	}
	if !found {
		t.Fatalf("searching @boss misses the bug chat that mentions that agent (stored body %q); hits=%+v", body, hits)
	}
}
