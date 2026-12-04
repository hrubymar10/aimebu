package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestPostedMessagesShowNamesAndKeepStoredIDs(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "harbor-agent", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	missingID := "agt_01aaaaaaaaaaaaaaaaaaaaaaaa"
	body := "@harbor and @ivy and @" + missingID + " please read"
	type mentionView struct {
		ID       string             `json:"id"`
		Body     string             `json:"body"`
		Mentions []store.MentionRef `json:"mentions"`
	}
	assertMentions := func(t *testing.T, got mentionView) {
		t.Helper()
		if got.Body != body || len(got.Mentions) != 3 || got.Mentions[0].ID != agentID || got.Mentions[0].Name != "harbor" || !got.Mentions[0].Resolved || got.Mentions[1].ID != person.ID || got.Mentions[1].Name != "ivy" || !got.Mentions[1].Resolved || got.Mentions[2].ID != missingID || got.Mentions[2].Name != "" || got.Mentions[2].Resolved {
			t.Errorf("displayed mentions: %+v", got)
		}
	}
	post := func(replyTo string) mentionView {
		payload := map[string]string{"body": body}
		if replyTo != "" {
			payload["reply_to"] = replyTo
		}
		resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", payload, true)
		defer resp.Body.Close()
		var got mentionView
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("post: %d %+v %v", resp.StatusCode, got, err)
		}
		assertMentions(t, got)
		return got
	}
	first := post("")
	second := post(first.ID)
	for _, message := range []struct{ id string }{{first.ID}, {second.ID}} {
		var stored string
		err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			rows, err := tx.QueryContextRows("SELECT body FROM message WHERE id=?", message.id)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				return rows.Scan(&stored)
			}
			return rows.Err()
		})
		if err != nil || !strings.Contains(stored, "@"+agentID) || !strings.Contains(stored, "@"+person.ID) || strings.Contains(stored, "@harbor") || strings.Contains(stored, "@ivy") {
			t.Fatalf("stored body %q: %v", stored, err)
		}
	}
	for _, endpoint := range []string{"/messages", "/export?format=json"} {
		resp := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+endpoint, nil, false)
		var got []mentionView
		if endpoint == "/messages" {
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("list: %d %v", resp.StatusCode, err)
			}
		} else {
			var exported struct {
				Messages []mentionView `json:"messages"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&exported); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("export: %d %v", resp.StatusCode, err)
			}
			got = exported.Messages
		}
		resp.Body.Close()
		found := 0
		for _, message := range got {
			if message.ID == first.ID || message.ID == second.ID {
				assertMentions(t, message)
				found++
			}
		}
		if found != 2 {
			t.Errorf("%s returned %d of the posted messages: %+v", endpoint, found, got)
		}
	}
}

func TestReplyPreviewSnippetShowsNames(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "preview-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	parentBody := "@harbor and @ivy please read"
	type replyView struct {
		ID           string `json:"id"`
		Body         string `json:"body"`
		ReplyPreview *struct {
			No      int    `json:"no"`
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent replyView
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply replyView
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview: %+v", reply)
	}
	if reply.ReplyPreview.Snippet != parentBody {
		t.Errorf("POST reply_preview.snippet = %q, want %q", reply.ReplyPreview.Snippet, parentBody)
	}
	// A room page that does not carry the parent (the window ends before it) reads the same preview from the list response.
	list := f.request(http.MethodGet, "/api/rooms/"+f.room.ID+"/messages?limit=1", nil, false)
	var page []replyView
	if err := json.NewDecoder(list.Body).Decode(&page); err != nil || list.StatusCode != http.StatusOK {
		t.Fatalf("list: %d %v", list.StatusCode, err)
	}
	list.Body.Close()
	if len(page) != 1 || page[0].ID != reply.ID {
		t.Fatalf("the one-message page holds the reply: %+v", page)
	}
	if page[0].ReplyPreview == nil || page[0].ReplyPreview.Snippet != parentBody {
		t.Errorf("GET reply_preview.snippet = %+v, want %q", page[0].ReplyPreview, parentBody)
	}
	if strings.Contains(reply.ReplyPreview.Snippet, agentID) || strings.Contains(reply.ReplyPreview.Snippet, person.ID) {
		t.Errorf("the snippet leaks a stored member ID: %q", reply.ReplyPreview.Snippet)
	}
}

func TestReplyPreviewSnippetRendersTheMentionBeforeTheCut(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "cut-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	// The stored agent ID starts inside the first 96 runes and crosses the
	// snippet cut, so a cut-then-render order would leave part of the ID.
	parentBody := strings.Repeat("x", 90) + " @" + agentID + " thanks"
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply struct {
		ReplyPreview *struct {
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview")
	}
	snippet := reply.ReplyPreview.Snippet
	if strings.Contains(snippet, "@") || strings.Contains(snippet, agentID) {
		t.Errorf("the snippet leaks a stored or partial mention: %q", snippet)
	}
	// The stored ID crosses the 96-rune cut; the guarded cut moves ahead of the
	// whole mention, so the quote shows the run of text before it and the ellipsis.
	want := strings.Repeat("x", 90) + "…"
	if snippet != want {
		t.Errorf("snippet = %q, want %q", snippet, want)
	}
}

func TestReplyPreviewsForMoreThanAPageOfParents(t *testing.T) {
	f := namedSpawnFixture(t)
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	parents := make([]store.Message, 0, 210)
	replies := make([]store.Message, 0, 210)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		for n := 0; n < 210; n++ {
			parent, err := tx.InsertMessage(store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: person.ID, Body: fmt.Sprintf("parent %d", n)})
			if err != nil {
				return err
			}
			reply, err := tx.InsertMessage(store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: person.ID, Body: fmt.Sprintf("reply %d", n), ReplyTo: parent.ID})
			if err != nil {
				return err
			}
			parents = append(parents, parent)
			replies = append(replies, reply)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	previews, err := f.db.ReplyPreviewsForMessages(t.Context(), f.room.ID, replies)
	if err != nil {
		t.Fatalf("previews for %d parents: %v", len(parents), err)
	}
	if len(previews) != 210 {
		t.Fatalf("got %d previews, want 210", len(previews))
	}
	for _, reply := range replies {
		preview, ok := previews[reply.ReplyTo]
		if !ok {
			t.Fatalf("no preview for %s", reply.ReplyTo)
		}
		if preview.Snippet == "" {
			t.Errorf("empty snippet for %s", reply.ReplyTo)
		}
	}
}

func TestReplyPreviewSnippetAcrossTheQueryCut(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "window-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	// The stored agent ID starts inside the 600-character window the preview
	// query reads and crosses its end, so a display pass over the window alone
	// sees only a fragment and leaves it in the quote.
	parentBody := "x" + strings.Repeat(" ", 590) + " @" + agentID + " tail"
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply struct {
		ReplyPreview *struct {
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview")
	}
	if snippet := reply.ReplyPreview.Snippet; snippet != "x @harbor tail" {
		t.Errorf("snippet = %q, want %q", snippet, "x @harbor tail")
	}
}

func TestReplyPreviewSnippetAtTheQueryCutEdge(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "edge-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	// The stored agent ID starts at character 598 of the stored body, just inside
	// the 600-character window the preview query reads, and crosses its end.
	parentBody := "x" + strings.Repeat(" ", 596) + " @" + agentID + " tail"
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply struct {
		ReplyPreview *struct {
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview")
	}
	if snippet := reply.ReplyPreview.Snippet; snippet != "x @harbor tail" {
		t.Errorf("snippet = %q, want %q", snippet, "x @harbor tail")
	}
}

func TestReplyPreviewSnippetAcrossTheReadBoundary(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "read-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	// The stored agent ID starts inside the 664-character read window and
	// crosses its end, so the read is a truncation that ends mid-token.
	parentBody := "x" + strings.Repeat(" ", 650) + " @" + agentID + " tail"
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply struct {
		ReplyPreview *struct {
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview")
	}
	if snippet := reply.ReplyPreview.Snippet; snippet != "x" {
		t.Errorf("snippet = %q, want %q", snippet, "x")
	}
}

func TestReplyPreviewSnippetEndingAtTheReadBoundary(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "edge2-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	// The stored agent ID ends exactly at the 664-character read boundary of a
	// longer body, so the read is a truncation whose last token is whole.
	parentBody := "x" + strings.Repeat(" ", 631) + " @" + agentID + " tail"
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply struct {
		ReplyPreview *struct {
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview")
	}
	if snippet := reply.ReplyPreview.Snippet; snippet != "x" {
		t.Errorf("snippet = %q, want %q", snippet, "x")
	}
}

func TestReplyPreviewSnippetWithMultibytePadding(t *testing.T) {
	f := namedSpawnFixture(t)
	status, card := f.spawnNamed(t, "emoji-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d %+v", status, card)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	agentID := card["id"].(string)
	// The parent carries 20 four-byte emoji and 630 single-byte spaces: 664
	// characters are 724 bytes, so a byte-length comparison would think the
	// 664-character read is complete while SQL cut the stored mention at the
	// read end. The character-count comparison must trim it instead.
	parentBody := strings.Repeat("\U0001F600", 20) + strings.Repeat(" ", 630) + " @" + agentID + " tail"
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply struct {
		ReplyPreview *struct {
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview")
	}
	if snippet := reply.ReplyPreview.Snippet; strings.Contains(snippet, "agt_") || strings.Contains(snippet, "usr_") {
		t.Errorf("the snippet leaks a stored member ID fragment: %q", snippet)
	}
}

func TestReplyPreviewSnippetWithMultibyteAtTheReadBoundary(t *testing.T) {
	f := namedSpawnFixture(t)
	status, _ := f.spawnNamed(t, "emoji-edge-harbor", map[string]any{"name": "harbor"})
	if status != http.StatusCreated {
		t.Fatalf("agent: %d", status)
	}
	registerSecondUser(t, f, "ivy")
	person, err := f.db.UserByLogin(t.Context(), "ivy")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(f.room.ID, "user", person.ID) }); err != nil {
		t.Fatal(err)
	}
	// The stored agent ID ends exactly at character 664 of a longer body: 20
	// four-byte emoji and 613 collapsible spaces put the mention ("@" plus the
	// 30-character id) at characters 634..664, with " tail" beyond the read.
	// Collapsed, the prefix is 21 runes, so the mention sits inside the
	// 96-rune snippet cut if the trim ever keeps it. Today the trim cuts a
	// truncation back before its last prose-mention span whether that span is
	// partial or complete, so the quote loses the whole @name; this pins the
	// exact snippet the code produces now (the edge the leader is deciding on).
	parentBody := strings.Repeat("\U0001F600", 20) + strings.Repeat(" ", 613) + "@harbor tail"
	parentResp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": parentBody}, true)
	var parent struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(parentResp.Body).Decode(&parent); err != nil || parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("post parent: %d %+v %v", parentResp.StatusCode, parent, err)
	}
	parentResp.Body.Close()
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "on it", "reply_to": parent.ID}, true)
	var reply struct {
		ReplyPreview *struct {
			Snippet string `json:"snippet"`
		} `json:"reply_preview"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("post reply: %d %+v %v", resp.StatusCode, reply, err)
	}
	resp.Body.Close()
	if reply.ReplyPreview == nil {
		t.Fatalf("the POST response carries no reply preview")
	}
	// Today's trim removes the whole (complete) mention with the partial ones,
	// so the snippet is the collapsed emoji prefix alone.
	if snippet := reply.ReplyPreview.Snippet; snippet != strings.Repeat("\U0001F600", 20) {
		t.Errorf("snippet = %q, want %q", snippet, strings.Repeat("\U0001F600", 20))
	}
}
