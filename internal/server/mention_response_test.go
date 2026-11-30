package server

import (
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
