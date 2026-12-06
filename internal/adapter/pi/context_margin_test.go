package pi

import (
	"testing"

	"github.com/goccy/go-json"
)

// A declared small window must produce a reserve that starts compaction below it.
func TestDeclaredWindowHasMarginRed(t *testing.T) {
	raw, ok := compactionOverride([]byte(`{"providers":{"p":{"models":[{"id":"x","contextWindow":128000}]}}}`), nil, "p/x")
	if !ok {
		t.Fatal("missing override")
	}
	var doc struct {
		Compaction struct {
			ModelOverrides map[string]struct {
				ReserveTokens int64 `json:"reserveTokens"`
			} `json:"modelOverrides"`
		} `json:"compaction"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Compaction.ModelOverrides["p/x"].ReserveTokens; got != 25600 {
		t.Fatalf("reserve = %d, want 25600", got)
	}
}
