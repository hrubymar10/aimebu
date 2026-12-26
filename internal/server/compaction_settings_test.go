package server

import (
	"net/http"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestCompactionSettingsAPIValidation(t *testing.T) {
	f := newFixture(t)
	f.seed()
	for _, item := range []map[string]any{
		{"scope": "model", "key": "acme/model-a", "percent": -1},
		{"scope": "model", "key": "acme/model-a", "percent": 101},
		{"scope": "role", "key": "role-a", "tokens": -20},
		{"scope": "global", "key": "", "percent": 80, "cap_tokens": -1},
	} {
		resp := f.request(http.MethodPut, "/api/compaction-settings", item, true)
		if resp.StatusCode != 400 {
			t.Fatalf("item=%v status=%d", item, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp := f.request(http.MethodPut, "/api/compaction-settings", map[string]any{"scope": "model", "key": "acme/model-a", "tokens": 180000}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("save status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = f.request(http.MethodGet, "/api/compaction-settings", nil, false)
	defer resp.Body.Close()
	var rows []store.CompactionSettingRow
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1].Key != "acme/model-a" || rows[1].Tokens != 180000 {
		t.Fatalf("rows=%+v", rows)
	}
}
