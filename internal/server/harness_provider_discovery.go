package server

import (
	"net/http"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// discoverOpenCodeProviders reads the machine's own OpenCode config during a model sync. aimebu stores only which provider ids a harness uses,
// so a provider the config declares and the harness does not have yet is added by its id; the models each provider declares come from the config
// read now, so a reload can remove detected models that disappeared from both the config and the endpoint. Saved providers remain the owner's
// decision: a provider the config no longer declares is not dropped here (a turn on one of its models fails with the file named instead), and
// the listing reports the problems the config's own declarations have.
func (s *Server) discoverOpenCodeProviders(r *http.Request, conn *machineConn, harness store.Launcher, custom []adapter.CustomProvider) ([]adapter.CustomProvider, []string, error) {
	imported, err := s.readProviderConfig(r, conn, harness.ID)
	if err != nil {
		return custom, []string{"Could not read the OpenCode config; the saved providers were kept."}, nil
	}
	current, err := s.Store.HarnessProviders(r.Context(), harness.ID)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]int, len(custom))
	for i := range custom {
		byID[custom[i].ID] = i
		custom[i].Models = nil
	}
	providers := append([]store.HarnessProvider(nil), current...)
	warnings := []string{}
	for _, suggestion := range imported.Suggestions {
		p := suggestion.Provider
		if suggestion.InlineKey {
			warnings = append(warnings, "Provider "+p.ID+" has an inline key in the OpenCode config; switch it to {env:NAME} or add the key in Providers.")
			continue
		}
		stored := store.HarnessProvider{ID: p.ID}
		if err := store.ValidateHarnessProviders("opencode", []store.HarnessProvider{stored}); err != nil {
			warnings = append(warnings, "Provider "+p.ID+" was skipped: "+err.Error())
			continue
		}
		models := make([]adapter.CustomProviderModel, 0, len(p.Models))
		for _, model := range p.Models {
			if store.ValidHarnessModelSlug(p.ID + "/" + model.ID) {
				label := model.Name
				if label == "" {
					label = model.ID
				}
				models = append(models, adapter.CustomProviderModel{ID: model.ID, Name: label, ContextTokens: model.ContextTokens, OutputTokens: model.OutputTokens})
			}
		}
		if index, exists := byID[p.ID]; exists {
			custom[index].Models = models
			continue
		}
		if len(providers) >= 16 {
			warnings = append(warnings, "Provider "+p.ID+" was skipped: this harness has the maximum number of providers.")
			continue
		}
		providers = append(providers, stored)
		p.Models = models
		custom = append(custom, p)
		byID[p.ID] = len(custom) - 1
	}
	if len(providers) > len(current) {
		if err := s.Store.ReplaceHarnessProvidersIfRev(r.Context(), userID(r), harness.MachineID, harness.ID, providers, store.HarnessProvidersRev(current), false); err != nil {
			return nil, nil, err
		}
	}
	for _, skipped := range imported.Skipped {
		if skipped.ID != "" && skipped.Reason != "" && !strings.Contains(skipped.Reason, "key") {
			warnings = append(warnings, "Provider "+skipped.ID+" was skipped: "+skipped.Reason)
		}
	}
	return custom, warnings, nil
}
