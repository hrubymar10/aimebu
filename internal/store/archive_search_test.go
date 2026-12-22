package store

import (
	"context"
	"strings"
	"testing"
)

func TestArchiveSearchScopesRoomsAndEscapesWildcards(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "archive", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, Project{Name: "other", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	makeRoom := func(projectID, kind, title string) Room {
		t.Helper()
		key := ""
		if kind == "dm" {
			key = title
		}
		r, err := s.CreateRoom(ctx, Room{ProjectID: projectID, Kind: kind, Title: title, CreatedBy: "usr_peer", DMKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	archived := makeRoom(project.ID, "task", "Archived work")
	open := makeRoom(project.ID, "task", "Open work")
	dm := makeRoom(project.ID, "dm", "Private")
	foreign := makeRoom(other.ID, "task", "Other project")
	for _, user := range []string{"usr_peer", "usr_other"} {
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,?,'hash','{}','now')`, user, user); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddMember(ctx, dm.ID, "user", "usr_peer"); err != nil {
		t.Fatal(err)
	}
	for _, room := range []Room{archived, dm, foreign} {
		if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range []struct {
		room Room
		body string
	}{
		{archived, "literal 100%_ match"}, {open, "literal 100%_ match"},
		{dm, "literal 100%_ secret"}, {foreign, "literal 100%_ remote"},
	} {
		if _, err := s.InsertMessage(ctx, Message{RoomID: entry.room.ID, AuthorKind: "system", AuthorID: "system", Body: entry.body}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.ArchiveSearch(ctx, project.ID, "usr_other", "100%_", 50)
	if err != nil || len(hits) != 1 || hits[0].RoomID != archived.ID || hits[0].RoomName != archived.Title || !strings.Contains(hits[0].Snippet, "100%_") {
		t.Fatalf("literal search: %+v %v", hits, err)
	}
	hits, err = s.ArchiveSearch(ctx, project.ID, "usr_peer", "100%_", 50)
	if err != nil || len(hits) != 2 {
		t.Fatalf("peer results: %+v %v", hits, err)
	}
	for i := 0; i < 55; i++ {
		if _, err := s.InsertMessage(ctx, Message{RoomID: archived.ID, AuthorKind: "system", AuthorID: "system", Body: "needle"}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err = s.ArchiveSearch(ctx, project.ID, "usr_other", "needle", 100)
	if err != nil || len(hits) != 50 {
		t.Fatalf("limit: %d %v", len(hits), err)
	}
}

func TestArchiveSearchSnippetIsRuneSafe(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("č", 100) + "needle" + strings.Repeat("ž", 100)
	snippet := snippetAround(body, "needle")
	if !strings.Contains(snippet, "needle") || !strings.HasPrefix(snippet, "…") || !strings.HasSuffix(snippet, "…") || len([]rune(snippet)) > 130 {
		t.Fatalf("snippet %q", snippet)
	}
}

func TestArchiveSearchRespectsRestrictedRoomAccess(t *testing.T) {
	f := newMembersFixture(t)
	ctx := context.Background()
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.other.ID, AuthorKind: "system", AuthorID: "system", Body: "private routing needle"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE room SET lifecycle='closed',restricted=1 WHERE id=?`, f.other.ID); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{f.alice, f.carol} {
		hits, err := f.s.ArchiveSearch(ctx, f.project.ID, user, "routing needle", 50)
		if err != nil || len(hits) != 1 || hits[0].RoomID != f.other.ID {
			t.Fatalf("oversight archive for %s: %+v %v", user, hits, err)
		}
	}
	hits, err := f.s.ArchiveSearch(ctx, f.project.ID, f.bob, "routing needle", 50)
	if err != nil || len(hits) != 0 {
		t.Fatalf("viewer searched restricted archive: %+v %v", hits, err)
	}
	if err := f.s.AddMember(ctx, f.other.ID, "user", f.bob); err != nil {
		t.Fatal(err)
	}
	hits, err = f.s.ArchiveSearch(ctx, f.project.ID, f.bob, "routing needle", 50)
	if err != nil || len(hits) != 1 || hits[0].RoomID != f.other.ID {
		t.Fatalf("room member archive: %+v %v", hits, err)
	}
}

// An @<login> and an @<agent-slug> query also match the stored member-ID form
// the bodies carry, several names in one query do too, and a name nothing in
// the project answers to matches nothing.
func TestArchiveSearchMatchesStoredMentionIDs(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	mentionSeed(t, s)
	room := mentionRoom(t, s, "task", "closed mentions")
	wren := mentionAgent(t, s, "wren", room.ID)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	// System bodies keep the text they are given, so they carry the stored
	// member-ID forms the write path leaves behind. The search returns the
	// display text, so the expectations name what a reader sees.
	bodies := map[string]string{
		"pia":     "ping @usr_pia about the panel",
		"wren":    "ping @" + wren.ID + " about the panel",
		"both":    "both @usr_pia and @" + wren.ID + " here",
		"neither": "no mentions at all",
	}
	for _, body := range bodies {
		if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "system", AuthorID: "system", Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		query string
		want  []string
	}{
		{"@pia", []string{"ping @pia about the panel", "both @pia and @wren here"}},
		{"@wren", []string{"ping @wren about the panel", "both @pia and @wren here"}},
		{"@pia and @wren", []string{"ping @pia about the panel", "ping @wren about the panel", "both @pia and @wren here"}},
		{"@nosuch", nil},
	} {
		hits, err := s.ArchiveSearch(ctx, "prj_mentions", "usr_pia", item.query, 50)
		if err != nil {
			t.Fatalf("%q: %v", item.query, err)
		}
		got := map[string]bool{}
		for _, hit := range hits {
			got[hit.Snippet] = true
		}
		if len(hits) != len(item.want) {
			t.Fatalf("%q: %d hits, want %d (%v)", item.query, len(hits), len(item.want), hits)
		}
		for _, want := range item.want {
			if !got[want] {
				t.Fatalf("%q: hits %+v lack %q", item.query, hits, want)
			}
		}
	}
}

// A removed agent keeps its mentions searchable: the archive holds history
// about it, so its stored ID form still answers to the name it was written
// under.
func TestArchiveSearchFindsRemovedAgentMentions(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	mentionSeed(t, s)
	room := mentionRoom(t, s, "task", "closed removed")
	wren := mentionAgent(t, s, "wren", room.ID)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "system", AuthorID: "system", Body: "ping @" + wren.ID + " about the panel"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET revoked_at=? WHERE id=?`, timestamp(), wren.ID); err != nil {
		t.Fatal(err)
	}
	hits, err := s.ArchiveSearch(ctx, "prj_mentions", "usr_pia", "@wren", 50)
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Snippet, "@wren") {
		t.Fatalf("removed-agent archive search: %+v %v", hits, err)
	}
}

// A mention query keeps only bodies whose live prose mentions the name: a
// longer name, an email localpart and a name inside inline code are not
// mentions of it.
func TestArchiveSearchMentionBoundaryKeepsLiveProseOnly(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	mentionSeed(t, s)
	room := mentionRoom(t, s, "task", "closed boundary")
	mentionAgent(t, s, "wren", room.ID)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{
		"longer": "ping @wrenothy about the panel",
		"email":  "write bob@wren.example about the panel",
		"code":   "code `@wren` stays literal",
		"hit":    "ping @wren about the panel",
	}
	for _, body := range bodies {
		if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "system", AuthorID: "system", Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.ArchiveSearch(ctx, "prj_mentions", "usr_pia", "@wren", 50)
	if err != nil || len(hits) != 1 || hits[0].Snippet != "ping @wren about the panel" {
		t.Fatalf("boundary archive search: %+v %v", hits, err)
	}
}

// An ordinal token names the n-th agent of that name in creation order, and a
// project-qualified token resolves through the slug of this project. The
// ordinal order is read over the whole project, not over the room the stored
// mention was written in: an approximation of the room-time count. The
// ordinal reading never widens to the base name: only the n-th holder's
// stored mentions answer to it, and an exact slug or login always wins over
// the ordinal reading (an agent really called name-2 is not shadowed by it).
func TestArchiveSearchOrdinalAndQualifiedForms(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	mentionSeed(t, s)
	room := mentionRoom(t, s, "task", "closed ordinal")
	first := mentionAgent(t, s, "wren", room.ID)
	second := mentionAgent(t, s, "wren", room.ID)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET created_at='2026-10-13T00:00:01.000000000Z' WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET created_at='2026-10-13T00:00:02.000000000Z' WHERE id=?`, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	ordinalBodies := map[string]string{
		"first":   "first ping @" + first.ID + " about the panel",
		"second":  "second ping @" + second.ID + " about the panel",
		"literal": "literal @wren about the panel",
	}
	for _, body := range ordinalBodies {
		if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "system", AuthorID: "system", Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.ArchiveSearch(ctx, "prj_mentions", "usr_pia", "@wren-2", 50)
	if err != nil || len(hits) != 1 || hits[0].Snippet != "second ping @wren-2 about the panel" {
		t.Fatalf("ordinal archive search: %+v %v", hits, err)
	}
	hits, err = s.ArchiveSearch(ctx, "prj_mentions", "usr_pia", "@wren", 50)
	if err != nil || len(hits) != 3 {
		t.Fatalf("plain name archive search: %+v %v", hits, err)
	}
	hits, err = s.ArchiveSearch(ctx, "prj_mentions", "usr_pia", "@wren@verda", 50)
	if err != nil || len(hits) != 2 {
		t.Fatalf("qualified archive search: %+v %v", hits, err)
	}
	// An agent really called wren-2 is not shadowed by the ordinal reading of
	// the token: its stored mentions are the only ones @wren-2 answers to.
	third := mentionAgent(t, s, "wren-2", room.ID)
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "system", AuthorID: "system", Body: "third ping @" + third.ID + " about the panel"}); err != nil {
		t.Fatal(err)
	}
	hits, err = s.ArchiveSearch(ctx, "prj_mentions", "usr_pia", "@wren-2", 50)
	if err != nil || len(hits) != 1 || hits[0].Snippet != "third ping @wren-2 about the panel" {
		t.Fatalf("exact-slug archive search: %+v %v", hits, err)
	}
}

// When the raw query text is absent (the body matched through a stored member
// ID the display may spell differently), the snippet centers on the first live
// mention span the query expanded to instead of the body's start.
func TestSnippetAroundMentionCentersOnExpandedSpan(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", 120) + " ping @agt_01MABCDEF about the panel"
	mention := archiveMentionQuery{tokens: map[string]bool{}, ids: map[string]bool{"agt_01mabcdef": true}}
	snippet := snippetAroundMention(body, "@wren", mention)
	if !strings.Contains(snippet, "@agt_01MABCDEF") || !strings.Contains(snippet, "about the panel") {
		t.Fatalf("snippet did not center on the stored mention: %q", snippet)
	}
	if strings.HasPrefix(snippet, "x") {
		t.Fatalf("snippet starts at the body start, not at the mention: %q", snippet)
	}
	// A query the body spells out keeps today's centering.
	if snippet := snippetAroundMention(body, "about the panel", mention); !strings.Contains(snippet, "about the panel") {
		t.Fatalf("plain snippet lost its hit: %q", snippet)
	}
}
