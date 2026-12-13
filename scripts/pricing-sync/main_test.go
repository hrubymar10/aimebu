package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Main(m)
}

func fixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "pricing.md"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The recorded page is parsed for the Standard short-context rates and the
// long-context tier only: the later Batch table is a different tier.
func TestParseStandardPricing(t *testing.T) {
	rates, err := parseStandardPricing(string(fixture(t)))
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]Model{
		"gpt-6.3-astra": {Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
			LongPrompt: &LongPrompt{ThresholdInputTokens: longPromptThreshold, Input: 16, Output: 60}},
		"gpt-6.2-sol": {Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5,
			LongPrompt: &LongPrompt{ThresholdInputTokens: longPromptThreshold, Input: 4, Output: 15}},
		"gpt-6-luna": {Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125,
			LongPrompt: &LongPrompt{ThresholdInputTokens: longPromptThreshold, Input: 0.2, Output: 0.75}},
	} {
		got, ok := rates[model]
		if !ok || got.Input != want.Input || got.Output != want.Output || got.CacheRead != want.CacheRead || got.CacheWrite != want.CacheWrite ||
			got.LongPrompt == nil || *got.LongPrompt != *want.LongPrompt {
			t.Errorf("%s = %+v, want %+v", model, got, want)
		}
	}
}

// The Codex catalog is read when the command is installed: a listed gpt-6
// model a release starts using is required, while hidden and other families
// are not.
func TestParseCatalogModels(t *testing.T) {
	models, err := parseCatalogModels([]byte(`{"models":[
		{"slug":"gpt-6.4-test","visibility":"list"},
		{"slug":"gpt-6.3-astra","visibility":"list"},
		{"slug":"gpt-6.5-hidden","visibility":"hide"},
		{"slug":"claude-example","visibility":"list"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "gpt-6.3-astra,gpt-6.4-test" {
		t.Fatalf("catalog models = %v", models)
	}
}

// A confirmed run adds the missing required models, keeps an unrelated
// existing entry, stamps the source and the top-level date, and carries the
// long-context tier.
func TestRunAddsMissingModelsAndKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "models.json")
	if err := os.WriteFile(file, []byte(`{"models":{
		"gpt-6-sol":{"input":2,"output":10,"cache_read":0.2,"cache_write":2.5,"as_of":"2026-10-23","source":"https://example.invalid/old"},
		"custom-model":{"input":1,"output":1,"cache_read":1,"cache_write":1,"as_of":"2026-01-01","source":"https://example.invalid/custom"}
	}}`), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	// run requires every existing model to be in the official table too, so
	// the fixture is extended with the custom one only for this call.
	page := strings.Replace(string(fixture(t)), "| gpt-5.6-luna |",
		"| custom-model | $1.00 | $1.00 | $0.10 | $1.00 | $1.00 | $1.00 | $1.00 | $0.10 | $1.00 | $1.00 |\n| gpt-5.6-luna |", 1)
	diff, err := run(context.Background(), "https://example.invalid/pricing", file, now, func(context.Context, string) ([]byte, error) {
		return []byte(page), nil
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "+ gpt-6.3-astra") || !strings.Contains(diff, "+ gpt-6.2-sol") || !strings.Contains(diff, "+ gpt-6.2-astra") {
		t.Fatalf("diff does not name the additions:\n%s", diff)
	}
	current, oldSchema, err := readModels(file)
	if err != nil {
		t.Fatal(err)
	}
	if oldSchema || current.PricingAsOf != "2026-12-13" {
		t.Fatalf("written file is not the current shape: %+v old=%v", current, oldSchema)
	}
	if len(current.Models) != 9 {
		t.Fatalf("wrote %d models, want the 8 required plus custom-model: %+v", len(current.Models), current.Models)
	}
	if _, ok := current.Models["gpt-5.6-luna"]; ok {
		t.Fatal("a model nobody uses was added")
	}
	if got := current.Models["custom-model"]; got.Input != 1 || got.Source != "https://example.invalid/pricing" || got.LongPrompt == nil || got.LongPrompt.Input != 1 {
		t.Fatalf("an existing entry was not refreshed: %+v", got)
	}
	if got := current.Models["gpt-6.3-astra"]; got.Input != 8 || got.Output != 40 || got.CacheRead != 0.4 || got.CacheWrite != 10 ||
		got.LongPrompt == nil || got.LongPrompt.ThresholdInputTokens != longPromptThreshold || got.LongPrompt.Input != 16 || got.LongPrompt.Output != 60 {
		t.Fatalf("gpt-6.3-astra = %+v", got)
	}
}

// Without -write the run only proposes: the file is untouched.
func TestRunWithoutWriteLeavesTheFileAlone(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "models.json")
	const seed = `{"pricing_as_of":"2026-01-01","models":{"gpt-6-sol":{"input":1,"output":1,"cache_read":1,"cache_write":1,"source":"https://example.invalid/old"}}}`
	if err := os.WriteFile(file, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	diff, err := run(context.Background(), "https://example.invalid/pricing", file, time.Now(), func(context.Context, string) ([]byte, error) {
		return fixture(t), nil
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if diff == "" {
		t.Fatal("a run that would change rates printed no diff")
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != seed {
		t.Fatalf("a dry run wrote the file: %v\n%s", err, after)
	}
}

// A catalog model the release starts using is required and added.
func TestRunAddsACatalogModel(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "models.json")
	if err := os.WriteFile(file, []byte(`{"pricing_as_of":"2026-01-01","models":{"gpt-6-sol":{"input":2,"output":10,"cache_read":0.2,"cache_write":2.5,"source":"https://example.invalid/old"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	page := strings.Replace(string(fixture(t)), "| gpt-5.6-luna |",
		"| gpt-6.4-test | $3.00 | $15.00 | $0.30 | $3.75 | $7.50 | $6.00 | $22.50 | $0.60 | $7.50 | $15.00 |\n| gpt-5.6-luna |", 1)
	plan, _, _, err := planFile(context.Background(), "https://example.invalid/pricing", file, time.Now(), func(context.Context, string) ([]byte, error) {
		return []byte(page), nil
	}, []string{"gpt-6.4-test"})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Models["gpt-6.4-test"]; got.Input != 3 || got.Output != 15 || got.CacheWrite != 3.75 {
		t.Fatalf("catalog model = %+v", got)
	}
}

// A required model missing from the official page fails the run before it
// writes anything, so a release cannot silently leave the model unpriced.
func TestRunRefusesARequiredModelMissingFromThePage(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "models.json")
	const seed = `{"pricing_as_of":"2026-01-01","models":{"gpt-6-sol":{"input":2,"output":10,"cache_read":0.2,"cache_write":2.5,"source":"https://example.invalid/old"}}}`
	if err := os.WriteFile(file, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	page := "### Standard pricing data\n\n| Model | Short context input | Short context output | Short context cached input | Short context 30m write | Short context 12h write | Long context input | Long context output |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n| gpt-6-sol | $2.00 | $10.00 | $0.20 | $2.50 | $5.00 | $4.00 | $15.00 |\n"
	_, err := run(context.Background(), "https://example.invalid/pricing", file, time.Now(), func(context.Context, string) ([]byte, error) {
		return []byte(page), nil
	}, true)
	if err == nil || !strings.Contains(err.Error(), "is used by the app but missing") {
		t.Fatalf("missing required model: %v", err)
	}
	after, _ := os.ReadFile(file)
	if string(after) != seed {
		t.Fatal("a failed run still wrote the file")
	}
}

func TestConfirm(t *testing.T) {
	for answer, want := range map[string]bool{"y\n": true, "yes\n": true, "n\n": false, "\n": false, "no\n": false} {
		if got := confirm(strings.NewReader(answer), io.Discard, ""); got != want {
			t.Errorf("%q -> %v, want %v", answer, got, want)
		}
	}
}
