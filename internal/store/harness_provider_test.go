package store

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func goodProvider(id string) HarnessProvider {
	return HarnessProvider{ID: id}
}

func TestValidateHarnessProviders(t *testing.T) {
	t.Parallel()
	if err := ValidateHarnessProviders("opencode", nil); err != nil {
		t.Fatalf("an empty list is allowed: %v", err)
	}
	if err := ValidateHarnessProviders("claude", nil); err != nil {
		t.Fatalf("an empty list is allowed for any harness: %v", err)
	}
	if err := ValidateHarnessProviders("opencode", []HarnessProvider{goodProvider("corp-llm"), goodProvider("local")}); err != nil {
		t.Fatalf("valid list: %v", err)
	}
	with := func(edit func(*HarnessProvider)) []HarnessProvider {
		p := goodProvider("corp-llm")
		edit(&p)
		return []HarnessProvider{p}
	}
	for name, c := range map[string]struct {
		family    string
		providers []HarnessProvider
	}{
		"not opencode":           {"claude", []HarnessProvider{goodProvider("corp-llm")}},
		"uppercase id":           {"opencode", with(func(p *HarnessProvider) { p.ID = "Corp" })},
		"id with slash":          {"opencode", with(func(p *HarnessProvider) { p.ID = "corp/llm" })},
		"id starting with digit": {"opencode", with(func(p *HarnessProvider) { p.ID = "1corp" })},
		"id too long":            {"opencode", with(func(p *HarnessProvider) { p.ID = "a" + strings.Repeat("b", 40) })},
		"built-in id":            {"opencode", with(func(p *HarnessProvider) { p.ID = "openai" })},
		"duplicate id":           {"opencode", []HarnessProvider{goodProvider("corp-llm"), goodProvider("corp-llm")}},
		"empty id":               {"opencode", with(func(p *HarnessProvider) { p.ID = "" })},
	} {
		if err := ValidateHarnessProviders(c.family, c.providers); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	many := make([]HarnessProvider, harnessProvidersMax+1)
	for i := range many {
		many[i] = goodProvider("p" + strings.Repeat("a", i/26) + string(rune('a'+i%26)))
	}
	if err := ValidateHarnessProviders("opencode", many); err == nil {
		t.Error("too many providers")
	}
}

func TestHarnessProvidersRevChangesWithEveryField(t *testing.T) {
	t.Parallel()
	base := goodProvider("corp-llm")
	rev := HarnessProvidersRev([]HarnessProvider{base})
	if HarnessProvidersRev([]HarnessProvider{{ID: "corp-two"}}) == rev {
		t.Error("revision ignores the id")
	}
	if HarnessProvidersRev([]HarnessProvider{base, goodProvider("lab-llm")}) == rev {
		t.Error("revision ignores a provider")
	}
	if HarnessProvidersRev([]HarnessProvider{base}) != rev {
		t.Error("the revision of the same list changed")
	}
	if HarnessProvidersRev(nil) == rev {
		t.Error("an empty list has its own revision")
	}
}

func TestReplaceHarnessProviders(t *testing.T) {
	t.Parallel()
	s, _, _, agent, _ := wakeFixture(t)
	ctx := t.Context()
	machine := agent.MachineID
	harness, err := s.SaveLauncher(ctx, "owner", Launcher{MachineID: machine, Tool: "opencode", Name: "native", Label: "OpenCode", Command: "opencode", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.SaveLauncher(ctx, "owner", Launcher{MachineID: machine, Tool: "codex", Name: "native", Label: "Codex", Command: "codex", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	two := []HarnessProvider{goodProvider("corp-llm"), goodProvider("lab-llm")}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, two, "", false); err != nil {
		t.Fatal(err)
	}
	got, err := s.HarnessProviders(ctx, harness.ID)
	if err != nil || len(got) != 2 || got[0] != two[0] || got[1] != two[1] {
		t.Fatalf("providers: %+v %v", got, err)
	}
	all, err := s.MachineHarnessProviders(ctx, machine)
	if err != nil || len(all[harness.ID]) != 2 || len(all[other.ID]) != 0 {
		t.Fatalf("machine providers: %+v %v", all, err)
	}
	// A bad list is refused whole and changes nothing; so is one for another family or another machine's harness.
	bad := []HarnessProvider{goodProvider("corp-llm"), {ID: "Bad"}}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, bad, "", false); !errors.Is(err, ErrInvalidHarnessProviders) {
		t.Fatalf("bad id: %v", err)
	}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, other.ID, two, "", false); !errors.Is(err, ErrInvalidHarnessProviders) {
		t.Fatalf("a codex harness takes no providers: %v", err)
	}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", "mch_other", harness.ID, nil, "", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("wrong machine: %v", err)
	}
	if again, _ := s.HarnessProviders(ctx, harness.ID); len(again) != 2 {
		t.Fatalf("a refused list must not change the stored one: %+v", again)
	}
	// An edit based on an old revision is refused; on the current one it goes through, and the order is part of the list.
	rev := HarnessProvidersRev(two)
	if HarnessProvidersRev([]HarnessProvider{goodProvider("lab-llm"), goodProvider("corp-llm")}) == rev {
		t.Error("reordering the providers keeps the revision")
	}
	changed := append(append([]HarnessProvider(nil), two...), goodProvider("third-llm"))
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, changed, rev, false); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, two, rev, false); !errors.Is(err, ErrStaleHarnessProviders) {
		t.Fatalf("stale: %v", err)
	}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, two, HarnessProvidersRev(changed), false); err != nil {
		t.Fatal(err)
	}
	// Models of a provider keep it from being removed, or renamed (which removes the old id); removing it with its models works.
	if err := s.ReplaceHarnessModels(ctx, "owner", machine, harness.ID, []HarnessModel{
		{Slug: "corp-llm/fast", Label: "Fast", Default: true}, {Slug: "corp-llm/big", Label: "Big"}, {Slug: "lab-llm/x", Label: "X"}, {Slug: "ollama-cloud/gemma4:31b", Label: "Gemma"}}); err != nil {
		t.Fatal(err)
	}
	var inUse *HarnessProviderInUseError
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, []HarnessProvider{goodProvider("lab-llm")}, "", false); !errors.As(err, &inUse) || inUse.ProviderID != "corp-llm" || inUse.Models != 2 {
		t.Fatalf("a provider in use: %v", err)
	}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, nil, "", false); !errors.As(err, &inUse) || len(inUse.All) != 2 || inUse.All[0].ProviderID != "corp-llm" || inUse.All[1].ProviderID != "lab-llm" || inUse.All[1].Models != 1 {
		t.Fatalf("dropping both reports both: %v %+v", err, inUse)
	}
	renamed := []HarnessProvider{goodProvider("corp-two"), goodProvider("lab-llm")}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, renamed, "", false); !errors.As(err, &inUse) {
		t.Fatalf("a rename drops the old id: %v", err)
	}
	if now, _ := s.HarnessProviders(ctx, harness.ID); len(now) != 2 || now[0].ID != "corp-llm" {
		t.Fatalf("a refused removal must change nothing: %+v", now)
	}
	if models, _ := s.HarnessModels(ctx, harness.ID); len(models) != 4 {
		t.Fatalf("a refused removal must keep the models: %+v", models)
	}
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, []HarnessProvider{goodProvider("lab-llm")}, "", true); err != nil {
		t.Fatal(err)
	}
	left, _ := s.HarnessModels(ctx, harness.ID)
	if len(left) != 2 || left[0].Slug != "lab-llm/x" || left[1].Slug != "ollama-cloud/gemma4:31b" {
		t.Fatalf("models after removing corp-llm with its models: %+v", left)
	}
	// The removed provider's models go with it and nothing else changes: with no default model there is no takeover to check.
	if err := ValidateHarnessModels("opencode", left); err != nil {
		t.Fatalf("models after removal: %+v %v", left, err)
	}
	// Models of other providers are untouched by a removal without any (a provider nobody uses goes freely), and an empty list clears all.
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, nil, "", true); err != nil {
		t.Fatal(err)
	}
	if models, _ := s.HarnessModels(ctx, harness.ID); len(models) != 1 || models[0].Slug != "ollama-cloud/gemma4:31b" || models[0].Default {
		t.Fatalf("models after clearing every provider: %+v", models)
	}
	// Both the provider and the model changes are in the launcher's activity.
	var actions []string
	rows, err := s.db.Query(`SELECT action FROM machine_launcher_activity WHERE launcher_id=? ORDER BY created_at,rowid`, harness.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a string
		_ = rows.Scan(&a)
		actions = append(actions, a)
	}
	rows.Close()
	if joined := strings.Join(actions, ","); !strings.Contains(joined, "providers") || !strings.Contains(joined, "models") {
		t.Fatalf("activity: %s", joined)
	}
	// Deleting the harness takes its providers with it.
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", machine, harness.ID, two, "", false); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLauncher(ctx, machine, harness.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM harness_provider WHERE launcher_id=?`, harness.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("providers left after delete: %d %v", count, err)
	}
}

// A turn of an OpenCode agent carries the one custom provider its model id names, with that provider's models (ids without the prefix),
// and nothing otherwise: not for a model of a provider OpenCode ships, not for another harness. The same facts say whether the agent's
// turns need a supervisor that knows providers.
func TestDeliveryCarriesTheProviderItsModelNames(t *testing.T) {
	t.Parallel()
	s, _, room, one, _ := wakeFixture(t)
	ctx := t.Context()
	harness, err := s.SaveLauncher(ctx, "owner", Launcher{MachineID: one.MachineID, Tool: "opencode", Name: "native", Label: "OpenCode", Command: "opencode", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	corp, lab := goodProvider("corp-llm"), goodProvider("lab-llm")
	if err := s.ReplaceHarnessProvidersIfRev(ctx, "owner", one.MachineID, harness.ID, []HarnessProvider{corp, lab}, "", false); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceHarnessModels(ctx, "owner", one.MachineID, harness.ID, []HarnessModel{{Slug: "corp-llm/fast", Label: "Fast", Default: true},
		{Slug: "corp-llm/big:1", Label: "Big"}, {Slug: "lab-llm/x", Label: "X"}, {Slug: "ollama-cloud/gemma4:31b", Label: "Gemma"}, {Slug: "other-llm/x", Label: "Other"}}); err != nil {
		t.Fatal(err)
	}
	setAgent := func(tool, launcher, model string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE agent SET tool=?,variant='native',launcher_id=NULLIF(?,''),model=? WHERE id=?`, tool, launcher, model, one.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "go"}); err != nil {
		t.Fatal(err)
	}
	next := func() (providersOut []string, ready bool, document []byte) {
		t.Helper()
		delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if ready {
			if err := s.CancelPreparedDispatch(ctx, delivery.TurnID); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range delivery.Providers {
			providersOut = append(providersOut, p.ID)
		}
		document, _ = json.Marshal(delivery.Providers)
		return providersOut, ready, document
	}
	setAgent("opencode", harness.ID, "corp-llm/fast")
	if pending, err := s.AgentProviderPending(ctx, one.ID); err != nil || !pending {
		t.Fatalf("a model of a custom provider: pending=%v %v", pending, err)
	}
	ids, ready, document := next()
	if !ready || len(ids) != 1 || ids[0] != "corp-llm" {
		t.Fatalf("providers of the turn: %v ready=%v", ids, ready)
	}
	var got []adapter.CustomProvider
	if err := json.Unmarshal(document, &got); err != nil {
		t.Fatal(err)
	}
	want := adapter.CustomProvider{ID: "corp-llm", Models: []adapter.CustomProviderModel{{ID: "fast", Name: "Fast"}, {ID: "big:1", Name: "Big"}}}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("the provider document:\n got %+v\nwant %+v", got, want)
	}
	// Nothing in it can be a key: the document is names, URLs and limits.
	if strings.Contains(string(document), "sk-") || strings.Contains(strings.ToLower(string(document)), "secret") {
		t.Fatalf("a key-looking value in the document: %s", document)
	}
	for name, c := range map[string]struct{ tool, launcher, model string }{
		"a provider OpenCode ships": {"opencode", harness.ID, "ollama-cloud/gemma4:31b"},
		"a provider not configured": {"opencode", harness.ID, "other-llm/x"},
		"no harness":                {"opencode", "", "corp-llm/fast"},
		"another tool":              {"codex", harness.ID, "corp-llm/fast"},
	} {
		setAgent(c.tool, c.launcher, c.model)
		if pending, err := s.AgentProviderPending(ctx, one.ID); err != nil || pending {
			t.Errorf("%s: pending=%v %v", name, pending, err)
		}
		if ids, ready, _ := next(); !ready || len(ids) != 0 {
			t.Errorf("%s: providers %v ready=%v", name, ids, ready)
		}
	}
	// A model the harness no longer lists is kept, so its own provider counts: here none, and the turn carries no custom provider.
	setAgent("opencode", harness.ID, "removed-llm/gone")
	if pending, err := s.AgentProviderPending(ctx, one.ID); err != nil || pending {
		t.Errorf("an unlisted model is kept, so its own provider counts: pending=%v %v", pending, err)
	}
	if ids, ready, _ := next(); !ready || len(ids) != 0 {
		t.Errorf("an unlisted model: providers %v ready=%v", ids, ready)
	}
	if pending, err := s.AgentProviderPending(ctx, "agt_missing"); err != nil || pending {
		t.Errorf("an unknown agent: %v %v", pending, err)
	}
}
