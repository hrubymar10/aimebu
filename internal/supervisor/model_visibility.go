package supervisor

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/opencodeconfig"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

type providerFilters struct {
	enabled  map[string]bool
	disabled map[string]bool
}

func readOpenCodeFilters(refs map[string]string) (providerFilters, error) {
	files := []string{}
	if base := adapter.EnvValue("XDG_CONFIG_HOME", refs); filepath.IsAbs(base) {
		files = append(files, filepath.Join(base, "opencode", "opencode.json"), filepath.Join(base, "opencode", "opencode.jsonc"))
	}
	files = append(files, opencodeconfig.Files()...)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return providerFilters{}, fmt.Errorf("OpenCode provider filters could not be read: %w", err)
		}
		if len(data) > providerConfigMax {
			return providerFilters{}, fmt.Errorf("OpenCode provider filters exceed %d bytes", providerConfigMax)
		}
		var config struct {
			Enabled  []string `json:"enabled_providers"`
			Disabled []string `json:"disabled_providers"`
		}
		if err := json.Unmarshal(opencodeconfig.StripJSONC(data), &config); err != nil {
			return providerFilters{}, fmt.Errorf("OpenCode provider filters could not be parsed: %w", err)
		}
		filters := providerFilters{enabled: map[string]bool{}, disabled: map[string]bool{}}
		for _, id := range config.Enabled {
			filters.enabled[id] = true
		}
		for _, id := range config.Disabled {
			filters.disabled[id] = true
		}
		return filters, nil
	}
	return providerFilters{}, nil
}

func (f providerFilters) allows(id string) bool {
	return !f.disabled[id] && (len(f.enabled) == 0 || f.enabled[id])
}

func readAuthProviders(file string) map[string]bool {
	info, err := os.Stat(file)
	if err != nil || info.Size() > providerConfigMax || !info.Mode().IsRegular() {
		return nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	ids := map[string]bool{}
	for id, raw := range entries {
		var credential struct {
			Type    string `json:"type"`
			Access  string `json:"access"`
			Refresh string `json:"refresh"`
			Key     string `json:"key"`
		}
		if json.Unmarshal(raw, &credential) == nil && (credential.Key != "" || (credential.Type == "oauth" && (credential.Access != "" || credential.Refresh != ""))) {
			ids[id] = true
		}
	}
	return ids
}

func openCodeAuthPath(refs map[string]string) string {
	base := adapter.EnvValue("XDG_DATA_HOME", refs)
	if base == "" {
		home := adapter.EnvValue("HOME", refs)
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "opencode", "auth.json")
}

func openCodeKeyNames(provider string) []string {
	switch provider {
	case "github-copilot":
		return nil // A GitHub token alone does not establish a Copilot login.
	case "ollama-cloud":
		return []string{"OLLAMA_API_KEY"}
	case "google", "google-vertex":
		return []string{"GEMINI_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY"}
	case "xai":
		return []string{"XAI_API_KEY"}
	case "opencode":
		return []string{"OPENCODE_API_KEY"}
	}
	name := strings.ToUpper(strings.ReplaceAll(provider, "-", "_")) + "_API_KEY"
	for _, known := range adapter.KnownProviderKeys {
		if name == known {
			return []string{name}
		}
	}
	return nil
}

func piEnabledModels(refs map[string]string) ([]string, error) {
	dir := adapter.EnvValue("PI_CODING_AGENT_DIR", refs)
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".pi", "agent")
	}
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("Pi model settings could not be read: %w", err)
	}
	if len(data) > providerConfigMax {
		return nil, fmt.Errorf("Pi model settings exceed %d bytes", providerConfigMax)
	}
	var settings struct {
		EnabledModels []string `json:"enabledModels"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("Pi model settings could not be parsed: %w", err)
	}
	return settings.EnabledModels, nil
}

func piPatternMatches(pattern, slug string) bool {
	pattern, slug = strings.ToLower(pattern), strings.ToLower(slug)
	_, model, _ := strings.Cut(slug, "/")
	if pattern == slug || pattern == model {
		return true
	}
	if !strings.ContainsAny(pattern, "*?[") {
		return false
	}
	full, errFull := path.Match(pattern, slug)
	short, errShort := path.Match(pattern, model)
	return (errFull == nil && full) || (errShort == nil && short)
}

const piEnabledModelsUnsupportedNotice = "Pi enabledModels uses patterns aimebu cannot match; the setting was not applied to model detection."

func piPatternsSupported(patterns []string, models []protocol.ModelCandidate) bool {
	for _, pattern := range patterns {
		if pattern == "" || strings.TrimSpace(pattern) != pattern ||
			strings.Contains(pattern, "**") || strings.ContainsAny(pattern, "\\[]{}()!+@") {
			return false
		}
		if strings.ContainsAny(pattern, "*?") {
			// A suffix can be a Pi thinking-level selector, which is not
			// represented in the listed model ID.
			if strings.Contains(pattern, ":") {
				return false
			}
			continue
		}
		// Pi falls back to fuzzy name/id matching when there is no exact match.
		// Our exact matcher cannot safely exclude anything in that case.
		exact := false
		for _, model := range models {
			if piPatternMatches(pattern, model.Slug) {
				exact = true
				break
			}
		}
		if !exact {
			return false
		}
	}
	return true
}

func filterDetectedModels(family string, models []protocol.ModelCandidate, containerized bool, extras *detectExtras) ([]protocol.ModelCandidate, error) {
	if extras == nil || (family != "opencode" && family != "pi") {
		return models, nil
	}
	var filters providerFilters
	var patterns []string
	var err error
	if family == "opencode" {
		filters, err = readOpenCodeFilters(extras.refs)
	} else {
		patterns, err = piEnabledModels(extras.refs)
	}
	if err != nil {
		return nil, err
	}
	if family == "pi" && len(patterns) > 0 && !piPatternsSupported(patterns, models) {
		extras.notice = piEnabledModelsUnsupportedNotice
		return models, nil
	}
	custom := map[string]bool{}
	for _, provider := range extras.providers {
		custom[provider.ID] = true
	}
	auth := map[string]bool{}
	if family == "opencode" {
		auth = readAuthProviders(openCodeAuthPath(extras.refs))
	}
	visible := make([]protocol.ModelCandidate, 0, len(models))
	extras.hidden = map[string]int{}
	for _, model := range models {
		provider, _, ok := strings.Cut(model.Slug, "/")
		if !ok {
			visible = append(visible, model)
			continue
		}
		allowed := true
		if family == "opencode" {
			allowed = filters.allows(provider) && (custom[provider] || auth[provider])
			if !allowed && filters.allows(provider) {
				for _, key := range openCodeKeyNames(provider) {
					value := adapter.EnvValue(key, extras.refs)
					if containerized {
						value = os.Getenv(key)
					} // Docker forwards built-in keys only when set under their own names.
					if value != "" {
						allowed = true
						break
					}
				}
			}
		} else if len(patterns) > 0 {
			allowed = false
			for _, pattern := range patterns {
				if piPatternMatches(pattern, model.Slug) {
					allowed = true
					break
				}
			}
		}
		if allowed {
			visible = append(visible, model)
		} else {
			extras.hidden[provider]++
		}
	}
	return visible, nil
}

func hiddenModelsAnswer(counts map[string]int) *protocol.HiddenModels {
	if len(counts) == 0 {
		return nil
	}
	answer := &protocol.HiddenModels{Providers: make([]protocol.HiddenModelProvider, 0, len(counts))}
	for id, count := range counts {
		answer.Count += count
		answer.Providers = append(answer.Providers, protocol.HiddenModelProvider{ID: id, Count: count})
	}
	sort.Slice(answer.Providers, func(i, j int) bool { return answer.Providers[i].ID < answer.Providers[j].ID })
	return answer
}
