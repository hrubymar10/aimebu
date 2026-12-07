package pi

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// Pi auto-compacts at `contextWindow - reserveTokens` (its settings `compaction.reserveTokens`, with per-model
// `compaction.modelOverrides["provider/id"].reserveTokens`). A provider whose declared context window is larger than the request size the
// provider actually accepts never reaches that threshold: the request is refused before the window is full. The launch configuration
// therefore writes a model override that pulls the threshold down to 80% of
// the turn's model window from the agent directory's models.json, capped by
// the incident-based request ceiling. A window whose derived reserve would
// fall below Pi's own default reserve is left alone: the default reserves
// more, so Pi then compacts earlier than the derived threshold, never later.
// A model the catalog does not name, one with no declared window, or an
// unreadable catalog is left alone too: the model then overflows on its real
// window (or not at all), which the overflow detection and the automatic
// continuation handle.

// piDefaultReserveTokens is Pi's own default compaction reserveTokens (the reserve in its DEFAULT_COMPACTION_SETTINGS). An override whose
// derived reserve would be smaller is not written: Pi's default stays in force, and reserving more means compacting earlier, which the
// override must never undo.
const piDefaultReserveTokens = 16384

// compactionOverride builds the settings.json content for a private agent directory: the base settings (nil for a fresh file) with the
// turn's model's reserveTokens override merged in. It reports ok=false when there is nothing to write: no models.json, no matching model,
// no declared window, or a window whose derived reserve would fall below Pi's own default (piDefaultReserveTokens).
func compactionOverride(modelsJSON, base []byte, model string) (settings []byte, ok bool) {
	var catalog struct {
		Providers map[string]json.RawMessage `json:"providers"`
	}
	if json.Unmarshal(modelsJSON, &catalog) != nil || len(catalog.Providers) == 0 {
		return nil, false
	}
	type modelEntry struct {
		ID            string `json:"id"`
		ContextWindow int64  `json:"contextWindow"`
	}
	window, key := int64(0), ""
	providers := make([]string, 0, len(catalog.Providers))
	for provider := range catalog.Providers {
		providers = append(providers, provider)
	}
	sort.Strings(providers) // a bare id that several providers define resolves deterministically
	for _, provider := range providers {
		var entry struct {
			Models []modelEntry `json:"models"`
		}
		if json.Unmarshal(catalog.Providers[provider], &entry) != nil {
			continue
		}
		for _, m := range entry.Models {
			switch {
			case provider+"/"+m.ID == model: // an exact provider/model match wins over a bare id match
				window, key = m.ContextWindow, provider+"/"+m.ID
			case m.ID == model && key == "":
				window, key = m.ContextWindow, provider+"/"+m.ID
			}
		}
	}
	if window <= 0 {
		return nil, false
	}
	trigger := adapter.CompactionTriggerFor(window)
	if window-trigger < piDefaultReserveTokens {
		return nil, false
	}
	var doc map[string]any
	if len(base) > 0 {
		if json.Unmarshal(base, &doc) != nil || doc == nil {
			doc = map[string]any{}
		}
	} else {
		doc = map[string]any{}
	}
	compaction, _ := doc["compaction"].(map[string]any)
	if compaction == nil {
		compaction = map[string]any{}
		doc["compaction"] = compaction
	}
	overrides, _ := compaction["modelOverrides"].(map[string]any)
	if overrides == nil {
		overrides = map[string]any{}
		compaction["modelOverrides"] = overrides
	}
	overrides[key] = map[string]any{"reserveTokens": window - trigger}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false
	}
	return out, true
}

// applyCompactionConfig writes the compaction override into a native turn's private agent directory. The person's settings are never
// copied in (their settings, extensions and packages stay out of a native turn): a real settings.json already in the private directory is
// merged in place, otherwise a fresh one holding only the compaction override is written.
func applyCompactionConfig(agentDir, userDir, model string) {
	models, err := os.ReadFile(filepath.Join(userDir, "models.json"))
	if err != nil {
		models, err = os.ReadFile(filepath.Join(agentDir, "models.json"))
		if err != nil {
			return
		}
	}
	var base []byte
	if info, err := os.Lstat(filepath.Join(agentDir, "settings.json")); err == nil && info.Mode().IsRegular() {
		base, _ = os.ReadFile(filepath.Join(agentDir, "settings.json"))
	}
	settings, ok := compactionOverride(models, base, model)
	if !ok {
		return
	}
	_ = writePrivate(filepath.Join(agentDir, "settings.json"), settings)
}

// applyCompactionConfigFromProbe does the same for a Docker turn from the copy the layer script made of the container's own settings.json
// and models.json (a container path cannot be read from the host): the merged file replaces the container's linked-in settings.json for
// the turn, so the person's own settings ride along in the copy.
func applyCompactionConfigFromProbe(agentDir, model string) {
	probe := filepath.Join(agentDir, ".aimebu-probe")
	defer os.RemoveAll(probe)
	models, err := os.ReadFile(filepath.Join(probe, "models.json"))
	if err != nil {
		return
	}
	base, _ := os.ReadFile(filepath.Join(probe, "settings.json"))
	settings, ok := compactionOverride(models, base, model)
	if !ok {
		return
	}
	// The layer linked the container's own settings.json in; the merged copy replaces the link for this turn, and the next turn's layer
	// links (and merges) afresh.
	if info, err := os.Lstat(filepath.Join(agentDir, "settings.json")); err == nil && info.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(filepath.Join(agentDir, "settings.json"))
	}
	_ = writePrivate(filepath.Join(agentDir, "settings.json"), settings)
}
