package opencode

import (
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The generated model config must reduce a declared small window.
func TestDeclaredWindowHasMarginRed(t *testing.T) {
	doc, _, err := ProviderDocument([]adapter.CustomProvider{{
		ID: "p", NPM: adapter.CustomProviderNPM, BaseURL: "http://127.0.0.1:8080/v1",
		ContextTokens: 128000, OutputTokens: 8192,
		Models: []adapter.CustomProviderModel{{ID: "x", Name: "X"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	provider := doc["p"].(map[string]any)
	model := provider["models"].(map[string]any)["x"].(map[string]any)
	limit := model["limit"].(map[string]any)
	if got := limit["context"]; got != int64(102400) {
		t.Fatalf("context = %v, want 102400", got)
	}
}
