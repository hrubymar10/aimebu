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

// declaredModel reads a Pi models.json catalog and finds the turn's model: an exact provider/model id wins over a bare id match (the
// first provider's entry in sorted order). It reports the matched entry's declared context window and its catalog key, whether or not the
// window is usable; ok is false when there is no catalog, or the model is not in it.
func declaredModel(modelsJSON []byte, model string) (window int64, key string, ok bool) {
	var catalog struct {
		Providers map[string]json.RawMessage `json:"providers"`
	}
	if json.Unmarshal(modelsJSON, &catalog) != nil || len(catalog.Providers) == 0 {
		return 0, "", false
	}
	type modelEntry struct {
		ID            string `json:"id"`
		ContextWindow int64  `json:"contextWindow"`
	}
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
	if key == "" {
		return 0, "", false
	}
	return window, key, true
}

// compactionOverride builds the settings.json content for a private agent directory: the base settings (nil for a fresh file) with the
// turn's model's reserveTokens override merged in. It reports ok=false when there is nothing to write: no models.json, no matching model,
// no declared window, or a window whose derived reserve would fall below Pi's own default (piDefaultReserveTokens).
func compactionOverride(modelsJSON, base []byte, model string) (settings []byte, ok bool) {
	settings, ok, _ = compactionOverrideWithSetting(modelsJSON, base, model, nil)
	return
}

// compactionOverrideWithSetting derives the model override from the layered compaction setting (nil keeps the instance
// default) and reports the threshold it applied, so the turn can report the threshold the process actually uses.
func compactionOverrideWithSetting(modelsJSON, base []byte, model string, setting *adapter.CompactionSetting) (settings []byte, ok bool, applied int64) {
	window, key, found := declaredModel(modelsJSON, model)
	if !found || window <= 0 {
		return nil, false, 0
	}
	trigger := adapter.ResolveCompactionSetting(setting, window)
	if trigger <= 0 || window-trigger < piDefaultReserveTokens {
		return nil, false, 0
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
		return nil, false, 0
	}
	return out, true, trigger
}

// applyCompactionConfig writes the compaction override into a native turn's private agent directory. The person's settings are never
// copied in (their settings, extensions and packages stay out of a native turn): a real settings.json already in the private directory is
// merged in place, otherwise a fresh one holding only the compaction override is written. It reports the model's declared context window
// (0 when the catalog names none), which the turn's oversized-session check reads even when no override is written.
func applyCompactionConfig(agentDir, userDir, model string, setting ...*adapter.CompactionSetting) (window, applied int64) {
	models, err := os.ReadFile(filepath.Join(userDir, "models.json"))
	if err != nil {
		models, err = os.ReadFile(filepath.Join(agentDir, "models.json"))
		if err != nil {
			return 0, 0
		}
	}
	window, _, _ = declaredModel(models, model)
	var base []byte
	if info, err := os.Lstat(filepath.Join(agentDir, "settings.json")); err == nil && info.Mode().IsRegular() {
		base, _ = os.ReadFile(filepath.Join(agentDir, "settings.json"))
	}
	var selected *adapter.CompactionSetting
	if len(setting) > 0 {
		selected = setting[0]
	}
	settings, ok, trigger := compactionOverrideWithSetting(models, base, model, selected)
	if !ok {
		return window, 0
	}
	if writePrivate(filepath.Join(agentDir, "settings.json"), settings) != nil {
		return window, 0
	}
	return window, trigger
}

// applyCompactionConfigFromProbe does the same for a Docker turn from the copy the layer script made of the container's own settings.json
// and models.json (a container path cannot be read from the host): the merged file replaces the container's linked-in settings.json for
// the turn, so the person's own settings ride along in the copy. It reports the model's declared context window like applyCompactionConfig,
// and the threshold it applied.
func applyCompactionConfigFromProbe(agentDir, model string, setting ...*adapter.CompactionSetting) (window, applied int64) {
	probe := filepath.Join(agentDir, ".aimebu-probe")
	defer os.RemoveAll(probe)
	models, err := os.ReadFile(filepath.Join(probe, "models.json"))
	if err != nil {
		return 0, 0
	}
	window, _, _ = declaredModel(models, model)
	base, _ := os.ReadFile(filepath.Join(probe, "settings.json"))
	var selected *adapter.CompactionSetting
	if len(setting) > 0 {
		selected = setting[0]
	}
	settings, ok, trigger := compactionOverrideWithSetting(models, base, model, selected)
	if !ok {
		return window, 0
	}
	// The layer linked the container's own settings.json in; the merged copy replaces the link for this turn, and the next turn's layer
	// links (and merges) afresh.
	if info, err := os.Lstat(filepath.Join(agentDir, "settings.json")); err == nil && info.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(filepath.Join(agentDir, "settings.json"))
	}
	if writePrivate(filepath.Join(agentDir, "settings.json"), settings) != nil {
		return window, 0
	}
	return window, trigger
}
