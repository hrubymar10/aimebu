package server

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestModelAliasCases(t *testing.T) {
	data, err := os.ReadFile("testdata/model_alias_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Models []store.HarnessModel `json:"models"`
		Wanted string               `json:"wanted"`
		Slug   string               `json:"slug"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, test := range cases {
		got, ok, err := resolveHarnessModel(test.Models, test.Wanted)
		if err != nil || !ok || got != test.Slug {
			t.Errorf("%q: got %q, %t, %v; want %q", test.Wanted, got, ok, err, test.Slug)
		}
	}
}

func TestModelAliasAmbiguityAndMissing(t *testing.T) {
	if got, ok, err := resolveHarnessModel([]store.HarnessModel{{Slug: "gpt-6-sol", Label: "Fast coding"}}, "Fast coding"); err != nil || !ok || got != "gpt-6-sol" {
		t.Fatalf("label match: %q, %t, %v", got, ok, err)
	}
	models := []store.HarnessModel{{Slug: "claude-opus-5-5", Label: "Opus 5.5"}, {Slug: "claude-opus-4-5", Label: "Opus 4.5"}}
	if _, _, err := resolveHarnessModel(models, "opus"); err == nil {
		t.Fatal("family without version must be ambiguous")
	}
	if got, ok, err := resolveHarnessModel(models, "claude-opus-5-5"); err != nil || !ok || got != "claude-opus-5-5" {
		t.Fatalf("exact slug: %q, %t, %v", got, ok, err)
	}
	if _, ok, err := resolveHarnessModel(models, "gpt-6-sol"); err != nil || ok {
		t.Fatalf("unlisted model: %t, %v", ok, err)
	}
}

func TestSpawnModelRefusalMessagesByCaller(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	launcher := f.harness(t, "codex", "native")
	f.setHarnessModels(t, launcher, store.HarnessModel{Slug: "gpt-6-sol", Label: "Sol", Default: true})
	for _, test := range []struct {
		name, required, absent string
		agent                  bool
	}{
		{"person", "Settings → Harnesses & models", "pass one of these slugs", false},
		{"agent", "pass one of these slugs", "Settings → Harnesses & models", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			f.srv.writeSpawnModelRefusal(w, t.Context(), launcher.ID, nil, test.agent)
			var body struct {
				Error   string `json:"error"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 400 || body.Error != "model_unlisted" || !strings.Contains(body.Message, "gpt-6-sol") || !strings.Contains(body.Message, test.required) || strings.Contains(body.Message, test.absent) {
				t.Fatalf("refusal: %d %+v", w.Code, body)
			}
		})
	}
}

func TestDefinitionErrorAmbiguousModel(t *testing.T) {
	w := httptest.NewRecorder()
	definitionError(w, ambiguousModelError{slugs: []string{"claude-opus-4-5", "claude-opus-5-5"}})
	var body struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || body.Error != "ambiguous_model" || !strings.Contains(body.Message, "claude-opus-4-5") || !strings.Contains(body.Message, "claude-opus-5-5") {
		t.Fatalf("definition refusal: %d %+v", w.Code, body)
	}
}
