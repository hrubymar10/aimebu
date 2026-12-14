package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// providerConn finds the connected supervisor of a machine that knows custom providers, or answers why not.
func (s *Server) providerConn(w http.ResponseWriter, machineID string) (*machineConn, bool) {
	conn, ok := s.detectConn(w, machineID)
	if !ok {
		return nil, false
	}
	if !conn.supportsProviders {
		apiError(w, 503, "machine_unavailable", "the machine needs an updated supervisor to work with custom providers")
		return nil, false
	}
	return conn, true
}

// openCodeHarness loads the harness of a request and answers 404 or 400 when it is not an OpenCode harness of that machine.
func (s *Server) openCodeHarness(w http.ResponseWriter, r *http.Request) (store.Launcher, bool) {
	harness, err := s.Store.LauncherByID(r.Context(), r.PathValue("id"), r.PathValue("launcher"))
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "not_found", "harness not found")
		return harness, false
	}
	if err != nil {
		fail(w, err)
		return harness, false
	}
	if harness.Tool != "opencode" {
		apiError(w, 400, "invalid_providers", "custom providers are only for OpenCode harnesses")
		return harness, false
	}
	return harness, true
}

// readProviderConfig asks the machine's supervisor to read the person's own OpenCode config now and answers what it declares. Everything aimebu
// shows about a custom provider - its endpoint, its key variable, the limits of each of its models - comes from this read; aimebu stores none of
// it, so the file is the one source of truth (docs/adapter.md, "Custom providers"). The error is what a person should read.
func (s *Server) readProviderConfig(r *http.Request, conn *machineConn, harnessID string) (protocol.ProviderImportAnswer, error) {
	reply, err := s.requestDetect(r.Context(), conn, protocol.DetectRequest{Kind: "provider_import", LauncherID: harnessID}, detectKeysWait)
	if err != nil {
		return protocol.ProviderImportAnswer{}, fmt.Errorf("Couldn't read the OpenCode config on that machine: %v", err)
	}
	if reply.Code != "" {
		return protocol.ProviderImportAnswer{}, fmt.Errorf("Couldn't read the OpenCode config on that machine: %s", strings.TrimRight(reply.Message, "."))
	}
	var imported protocol.ProviderImportAnswer
	if err := json.Unmarshal(reply.Details, &imported); err != nil {
		return protocol.ProviderImportAnswer{}, errors.New("The supervisor's answer could not be read")
	}
	return imported, nil
}

// machineProviderKeys answers, for each provider of an OpenCode harness, whether the key variable its OpenCode config names has a value on the
// machine that runs the turns: `set` is true or false, and null while that cannot be known (the machine is offline, its supervisor predates
// providers, or it did not answer). Only whether: no key value ever reaches the server, and the variable names come from the config read now,
// never from aimebu's own storage.
func (s *Server) machineProviderKeys(w http.ResponseWriter, r *http.Request) {
	if !s.adminMachine(w, r) {
		return
	}
	harness, ok := s.openCodeHarness(w, r)
	if !ok {
		return
	}
	stored, err := s.Store.HarnessProviders(r.Context(), harness.ID)
	if err != nil {
		fail(w, err)
		return
	}
	answer := map[string]any{"machine_online": false, "supervisor_supported": false, "keys": []map[string]any{}, "source": ""}
	// One entry per saved provider whatever the machine says, so the page can show every provider's key state: the variable's name and whether it is
	// set stay empty until the config is read.
	statuses := make([]map[string]any, 0, len(stored))
	byProvider := make(map[string]map[string]any, len(stored))
	for _, p := range stored {
		entry := map[string]any{"provider_id": p.ID, "key_env": "", "set": nil}
		statuses = append(statuses, entry)
		byProvider[p.ID] = entry
	}
	answer["keys"] = statuses
	conn, err := s.machineForID(harness.MachineID)
	if err != nil {
		writeJSON(w, 200, answer)
		return
	}
	answer["machine_online"] = true
	answer["supervisor_supported"] = conn.supportsProviders && conn.supportsDetect
	if !conn.supportsProviders || !conn.supportsDetect {
		writeJSON(w, 200, answer)
		return
	}
	imported, err := s.readProviderConfig(r, conn, harness.ID)
	if err != nil {
		answer["error"] = err.Error()
		writeJSON(w, 200, answer)
		return
	}
	answer["source"] = imported.Source
	var names []string
	for _, p := range stored {
		entry := byProvider[p.ID]
		for _, suggestion := range imported.Suggestions {
			if suggestion.Provider.ID != p.ID {
				continue
			}
			entry["key_env"] = suggestion.Provider.KeyEnv
			if suggestion.Provider.KeyEnv != "" {
				names = append(names, suggestion.Provider.KeyEnv)
			}
		}
	}
	if len(names) > 0 {
		reply, err := s.requestDetect(r.Context(), conn, protocol.DetectRequest{Kind: "provider_keys", LauncherID: harness.ID, KeyNames: names}, detectKeysWait)
		var keys protocol.ProviderKeysAnswer
		if err == nil && reply.Code == "" && json.Unmarshal(reply.Details, &keys) == nil {
			for _, status := range statuses {
				if name, _ := status["key_env"].(string); name != "" {
					if set, known := keys.Set[name]; known {
						status["set"] = set
					}
				}
			}
		} else {
			answer["error"] = "the supervisor did not answer"
		}
	}
	answer["keys"] = statuses
	writeJSON(w, 200, answer)
}

// machineProviderImport asks the machine's supervisor for the custom providers the person's own OpenCode config declares and answers them as
// suggestions for the harness, each checked against the rules a saved provider must meet (`problem` says why one cannot be taken as it is) and
// marked `already_added` when the harness has that id. Nothing is saved, and no key is ever copied: a key that is a reference to a variable
// arrives as that variable's name, and a key written into the config as text only sets `inline_key`.
func (s *Server) machineProviderImport(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	harness, ok := s.openCodeHarness(w, r)
	if !ok {
		return
	}
	conn, ok := s.providerConn(w, harness.MachineID)
	if !ok {
		return
	}
	imported, err := s.readProviderConfig(r, conn, harness.ID)
	if err != nil {
		apiError(w, 502, "import_failed", err.Error())
		return
	}
	have, err := s.Store.HarnessProviders(r.Context(), harness.ID)
	if err != nil {
		fail(w, err)
		return
	}
	added := map[string]bool{}
	for _, p := range have {
		added[p.ID] = true
	}
	suggestions := providerSuggestions(imported, added)
	skipped := imported.Skipped
	if skipped == nil {
		skipped = []protocol.ProviderSkipped{}
	}
	writeJSON(w, 200, map[string]any{"source": imported.Source, "suggestions": suggestions, "skipped": skipped})
}

// liveProvider is one provider of a harness as the machine's OpenCode config declares it now: what the Providers page shows. It is read-only:
// changing a value means editing that file.
type liveProvider struct {
	ID        string      `json:"id"`
	Name      string      `json:"name,omitempty"`
	BaseURL   string      `json:"base_url,omitempty"`
	KeyEnv    string      `json:"key_env,omitempty"`
	InlineKey bool        `json:"inline_key,omitempty"`
	Present   bool        `json:"present"`
	Problem   string      `json:"problem,omitempty"`
	Models    []liveModel `json:"models"`
}

// liveModel is one model of a liveProvider with the limits the config declares for it. A limit pair of 0s means the config declares none: a turn
// on that model fails to start, which the page states with the keys to set.
type liveModel struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	ContextTokens int    `json:"context_tokens,omitempty"`
	OutputTokens  int    `json:"output_tokens,omitempty"`
}

// machineHarnessProvidersLive answers a harness's providers as the machine's OpenCode config declares them now, with the file they were read from.
// Nothing is stored: the page shows live values and the file to edit.
func (s *Server) machineHarnessProvidersLive(w http.ResponseWriter, r *http.Request) {
	if !s.adminMachine(w, r) {
		return
	}
	harness, ok := s.openCodeHarness(w, r)
	if !ok {
		return
	}
	stored, err := s.Store.HarnessProviders(r.Context(), harness.ID)
	if err != nil {
		fail(w, err)
		return
	}
	answer := map[string]any{"source": "", "providers": []liveProvider{}}
	conn, err := s.machineForID(harness.MachineID)
	if err != nil {
		answer["error"] = "the machine is not connected, so its OpenCode config cannot be read"
		writeJSON(w, 200, answer)
		return
	}
	if !conn.supportsProviders || !conn.supportsDetect {
		answer["error"] = "the machine needs an updated supervisor to read its OpenCode config"
		writeJSON(w, 200, answer)
		return
	}
	imported, err := s.readProviderConfig(r, conn, harness.ID)
	if err != nil {
		answer["error"] = err.Error()
		writeJSON(w, 200, answer)
		return
	}
	answer["source"] = imported.Source
	live := map[string]liveProvider{}
	for _, item := range imported.Suggestions {
		p := item.Provider
		entry := liveProvider{ID: p.ID, Name: p.Name, BaseURL: p.BaseURL, KeyEnv: p.KeyEnv, InlineKey: item.InlineKey, Present: true, Models: []liveModel{}}
		if item.InlineKey {
			entry.Problem = "its key is written into the config as text; use " + `"apiKey": "{env:NAME}"`
		}
		for _, model := range p.Models {
			entry.Models = append(entry.Models, liveModel{ID: model.ID, Name: model.Name, ContextTokens: model.ContextTokens, OutputTokens: model.OutputTokens})
		}
		live[p.ID] = entry
	}
	for _, skipped := range imported.Skipped {
		live[skipped.ID] = liveProvider{ID: skipped.ID, Present: true, Problem: skipped.Reason, Models: []liveModel{}}
	}
	providers := make([]liveProvider, 0, len(stored))
	for _, p := range stored {
		if entry, found := live[p.ID]; found {
			providers = append(providers, entry)
		} else {
			providers = append(providers, liveProvider{ID: p.ID, Models: []liveModel{}})
		}
	}
	answer["providers"] = providers
	writeJSON(w, 200, answer)
}

// providerSuggestions checks the config's providers against the rules a saved provider must meet and marks the ones the harness already has.
func providerSuggestions(imported protocol.ProviderImportAnswer, added map[string]bool) []map[string]any {
	suggestions := []map[string]any{}
	for _, item := range imported.Suggestions {
		p := item.Provider
		if p.Name == "" {
			p.Name = p.ID
		}
		entry := map[string]any{"provider": map[string]any{"id": p.ID, "name": p.Name, "base_url": p.BaseURL, "key_env": p.KeyEnv}, "models": []map[string]any{},
			"inline_key": item.InlineKey, "already_added": added[p.ID]}
		if err := store.ValidateHarnessProviders("opencode", []store.HarnessProvider{{ID: p.ID}}); err != nil {
			entry["problem"] = err.Error()
		}
		models := []map[string]any{}
		var slugs []string
		for _, model := range p.Models {
			slug := p.ID + "/" + model.ID
			if !store.ValidHarnessModelSlug(slug) {
				continue
			}
			models = append(models, map[string]any{"slug": slug, "label": modelLabel(model), "context_tokens": model.ContextTokens, "output_tokens": model.OutputTokens})
			slugs = append(slugs, slug)
		}
		entry["models"] = models
		entry["model_slugs"] = slugs
		suggestions = append(suggestions, entry)
	}
	return suggestions
}

func truncateLabel(label string) string {
	if runes := []rune(label); len(runes) > 80 {
		return string(runes[:80])
	}
	return label
}

// modelLabel is what a suggested model is called in the list: its name from the config, or its id when the config gives it none, so a model is never
// offered with an empty name.
func modelLabel(model adapter.CustomProviderModel) string {
	if model.Name == "" {
		return truncateLabel(model.ID)
	}
	return truncateLabel(model.Name)
}
