package server

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestAgentMemoryChangesPostInCallingRoom(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','now')`, "ses_notice", agent.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES ('trn_notice',?, 'ses_notice',0,?,1,'normal','running','now')`, agent.ID, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("enable: %d", resp.StatusCode)
	}
	var person string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id FROM user ORDER BY id LIMIT 1`).Scan(&person); err != nil {
		t.Fatal(err)
	}
	resp = f.request("POST", "/api/projects/"+f.project.ID+"/rooms", map[string]string{"title": "other task"}, true)
	var other store.Room
	if err := json.NewDecoder(resp.Body).Decode(&other); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("other room: %d", resp.StatusCode)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(other.ID, "agent", agent.ID) }); err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, body any) *http.Response {
		data, _ := json.Marshal(body)
		req, err := http.NewRequest(method, f.http.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		out, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	latest := func() string {
		messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 1)
		if err != nil || len(messages) != 1 {
			t.Fatalf("latest: %v %+v", err, messages)
		}
		if messages[0].AuthorKind != "system" {
			t.Fatalf("notice author: %+v", messages[0])
		}
		return messages[0].Body
	}
	for _, test := range []struct {
		scope, key, label string
		pending           bool
	}{
		{"project", "", "project memory", false},
		{"task", other.ID, "task note", false},
		{"user_profile", person, "profile of a person", true},
		{"agent_shared_notes", "global", "shared note", true},
	} {
		t.Run(test.scope, func(t *testing.T) {
			payload := map[string]string{"scope": test.scope, "body": "some words"}
			if test.scope == "task" {
				payload["room_id"] = test.key
			}
			if test.pending {
				payload["scope_key"] = test.key
			}
			resp := f.toolPost(t, "/api/agent/memory", key, "", payload)
			var item store.KnowledgeRecord
			if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 201 {
				t.Fatalf("add: %d", resp.StatusCode)
			}
			body := latest()
			if !strings.Contains(body, "added "+test.label) || !strings.Contains(body, "aimebu:memory:"+test.scope+":"+item.ScopeID+":"+item.ID+":1") {
				t.Fatalf("add notice: %q", body)
			}
			if test.pending && (!strings.Contains(body, "awaiting approval") || !strings.Contains(body, "aimebu:inbox:inb_")) {
				t.Fatalf("approval link: %q", body)
			}
			if test.scope == "task" {
				if !strings.Contains(body, "#"+other.ID) {
					t.Fatalf("other task not named: %q", body)
				}
				messages, err := f.db.ListMessagesLatest(t.Context(), other.ID, 10)
				if err != nil {
					t.Fatal(err)
				}
				for _, message := range messages {
					if strings.Contains(message.Body, "aimebu:memory:task:") {
						t.Fatalf("notice posted in target room: %q", message.Body)
					}
				}
			}
			path := "/api/agent/memory/" + item.ID + "?scope=" + test.scope
			if test.scope == "task" {
				path += "&room_id=" + test.key
			}
			if test.pending {
				path += "&scope_key=" + test.key
			}
			resp = request("PUT", path, map[string]any{"body": "new words", "rev": 1})
			if resp.StatusCode != 200 {
				resp.Body.Close()
				t.Fatalf("update: %d %q", resp.StatusCode, latest())
			}
			var updated store.KnowledgeRecord
			if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if !strings.Contains(latest(), "updated "+test.label) || !strings.Contains(latest(), "aimebu:memory:"+test.scope+":"+item.ScopeID+":"+item.ID+":2") {
				t.Fatalf("update notice: %q", latest())
			}
			before := latest()
			resp = request("PUT", path, map[string]any{"body": "stale", "rev": 1})
			resp.Body.Close()
			if resp.StatusCode != 409 || latest() != before {
				t.Fatalf("stale notice: %d %q", resp.StatusCode, latest())
			}
			resp = request("DELETE", path+"&rev=2", nil)
			resp.Body.Close()
			if resp.StatusCode != 200 || !strings.Contains(latest(), "removed "+test.label) || !strings.Contains(latest(), "aimebu:memory:"+test.scope+":"+item.ScopeID+":"+item.ID+":3") {
				t.Fatalf("remove: %d %q", resp.StatusCode, latest())
			}
		})
	}
	before := latest()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='exited' WHERE id='trn_notice'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "project", "body": "late change"})
	resp.Body.Close()
	if resp.StatusCode != 409 || latest() != before {
		t.Fatalf("late memory change must be refused without a notice: %d %q", resp.StatusCode, latest())
	}
}
