package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/opencode"
	"github.com/hrubymar10/aimebu/v2/internal/opencodeconfig"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

const (
	providerConfigMax         = 1 << 20
	providerImportMax         = 32
	providerImportModels      = 200
	providerEndpointWait      = 10 * time.Second
	providerEndpointMax       = 1 << 20
	providerKeyNamesMax       = 64
	providerEndpointModelsMax = 200
)

// providerEndpointsBudget is how long all the endpoints of a model listing get together. They are asked at once, and the listing command
// has already run for up to detectModelsTimeout, so the sum stays below the 30 seconds the server waits for the answer: a listing that
// overran it came back as an error, without the endpoint problems it was meant to show. A variable so a test need not wait for it.
var providerEndpointsBudget = 8 * time.Second

var providerKeyName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// providerKeysAnswer says, for each key variable asked about, whether it has a value where this supervisor starts the launcher's turns: in
// its own environment, or through the launcher's environment references. Only whether leaves this process, never a value; a name the
// harness uses itself is not answered, so the question cannot be used to probe the supervisor's environment.
func (c *Client) providerKeysAnswer(request protocol.DetectRequest) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.DetectResult}
	if len(request.KeyNames) > providerKeyNamesMax {
		result.Code, result.Message = "invalid_request", "too many key variables"
		return result
	}
	refs := c.launcherRow(request.LauncherID).EnvRefs
	answer := protocol.ProviderKeysAnswer{Set: map[string]bool{}}
	for _, name := range request.KeyNames {
		if !providerKeyName.MatchString(name) || adapter.ProtectedKeyEnv(name) {
			continue
		}
		answer.Set[name] = adapter.EnvValue(name, refs) != ""
	}
	result.Details, _ = json.Marshal(answer)
	return result
}

// providerImportAnswer reads the custom providers the person's own OpenCode config defines, as suggestions for a harness. The config is the one
// OpenCode itself reads on this machine (XDG_CONFIG_HOME or ~/.config, opencode.json or opencode.jsonc); an agent turn never sees it. Only
// OpenAI-compatible providers can be taken over. Keys are never copied: a reference to an environment variable becomes that variable's name,
// a key written into the config as text is only flagged. Each model carries the token limits the config declares for it.
func (c *Client) providerImportAnswer() protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.DetectResult}
	answer, err := importOpencodeProviders(opencodeconfig.Files())
	if err != nil {
		result.Code, result.Message = "import_failed", err.Error()
		return result
	}
	result.Details, _ = json.Marshal(answer)
	return result
}

// liveProviders reads the machine's OpenCode config now. It is read at the start of every turn (docs/adapter.md, "Custom providers"), which is
// what makes an edit of the file reach the next turn with no aimebu change.
func liveProviders() (opencodeconfig.Config, error) {
	return opencodeconfig.Read(opencodeconfig.Files())
}

// ResolveProviders reads the machine's OpenCode config now and fills in the endpoint, key variable and per-model limits of the delivered
// provider ids and the turn's model, exactly as every OpenCode turn start does. The self-test calls this too, so it runs what a production
// turn runs and never sends a stored endpoint. A provider or model the config does not declare is an error naming the file.
func ResolveProviders(delivered []adapter.CustomProvider, model string) ([]adapter.CustomProvider, error) {
	config, err := liveProviders()
	if err != nil {
		return nil, fmt.Errorf("the OpenCode config could not be read: %w", err)
	}
	return provisionedProviders(config, delivered, model)
}

// provisionedProviders fills the endpoint, the key variable and the per-model limits of the harness's providers from a config read now. aimebu
// stores only the provider ids, so a provider the config no longer declares is an error naming the file: a turn must never fall back to a stale
// endpoint or silently drop limits. model is the turn's model id ("<provider>/<model>"): when it is named, it must be one the config declares and
// that declares a context limit (a model without one is refused, never started at a fallback point), and the returned providers carry every
// model the config declares (so the private config is the same document OpenCode would build). When it is empty (a model listing), the given
// models stay as they are and only their live limits are filled in.
func provisionedProviders(config opencodeconfig.Config, delivered []adapter.CustomProvider, model string) ([]adapter.CustomProvider, error) {
	if len(delivered) == 0 {
		return nil, nil
	}
	path := config.ShortPath
	if path == "" {
		path = strings.Join(opencodeconfig.Files(), " or ")
	}
	out := make([]adapter.CustomProvider, 0, len(delivered))
	for _, provider := range delivered {
		live, found := config.Providers[provider.ID]
		if !found {
			return nil, fmt.Errorf("the OpenCode config %s does not declare the provider %q that this harness uses; declare it there, or remove the provider in Providers", path, provider.ID)
		}
		if live.NPM != adapter.CustomProviderNPM {
			return nil, fmt.Errorf("the provider %q in %s uses the package %q; only %s is supported", provider.ID, path, live.NPM, adapter.CustomProviderNPM)
		}
		if live.BaseURL == "" {
			return nil, fmt.Errorf("the provider %q in %s has no base URL", provider.ID, path)
		}
		endpoint, err := url.Parse(live.BaseURL)
		if err != nil || endpoint.Host == "" || endpoint.Hostname() == "" {
			return nil, fmt.Errorf("the provider %q in %s has a base URL that is not a usable http(s) URL", provider.ID, path)
		}
		if endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.Opaque != "" {
			return nil, fmt.Errorf("the provider %q in %s has a base URL that carries credentials, a query or a fragment", provider.ID, path)
		}
		switch endpoint.Scheme {
		case "https":
		case "http":
			if !providerEndpointAllowsPlainHTTP(strings.ToLower(endpoint.Hostname())) {
				return nil, fmt.Errorf("the provider %q in %s uses plain http to %s; plain http is only allowed for this machine (loopback, localhost, host.docker.internal) or a private network address; use https", provider.ID, path, endpoint.Hostname())
			}
		default:
			return nil, fmt.Errorf("the provider %q in %s has a base URL whose scheme %q is not http(s)", provider.ID, path, endpoint.Scheme)
		}
		if live.InlineKey {
			return nil, fmt.Errorf("the provider %q in %s writes its key into the config as text; use %q instead", provider.ID, path, `"apiKey": "{env:NAME}"`)
		}
		if live.KeyEnv != "" && adapter.ProtectedKeyEnv(live.KeyEnv) {
			return nil, fmt.Errorf("the provider %q in %s reads its key from %s, a variable the harness uses itself", provider.ID, path, live.KeyEnv)
		}
		resolved := adapter.CustomProvider{ID: provider.ID, Name: live.Name, NPM: live.NPM, BaseURL: live.BaseURL, KeyEnv: live.KeyEnv}
		if model == "" {
			resolved.Models = make([]adapter.CustomProviderModel, 0, len(provider.Models))
			for _, m := range provider.Models {
				entry := adapter.CustomProviderModel{ID: m.ID, Name: m.Name}
				if declared, ok := liveModel(live, m.ID); ok {
					entry.ContextTokens, entry.OutputTokens = declared.ContextTokens, declared.OutputTokens
				}
				resolved.Models = append(resolved.Models, entry)
			}
			out = append(out, resolved)
			continue
		}
		resolved.Models = make([]adapter.CustomProviderModel, 0, len(live.Models))
		for _, m := range live.Models {
			resolved.Models = append(resolved.Models, adapter.CustomProviderModel{ID: m.ID, Name: m.Name, ContextTokens: m.ContextTokens, OutputTokens: m.OutputTokens})
		}
		prefix, id, _ := strings.Cut(model, "/")
		if prefix == provider.ID {
			declared, ok := liveModel(live, id)
			if !ok {
				names := make([]string, 0, len(live.Models))
				for _, m := range live.Models {
					names = append(names, m.ID)
				}
				return nil, fmt.Errorf("the OpenCode config %s does not declare the model %q of provider %q; it declares: %s", path, id, provider.ID, strings.Join(names, ", "))
			}
			if declared.ContextTokens <= 0 {
				return nil, fmt.Errorf("the OpenCode config %s gives the model %q of provider %q no context limit; set %s in its \"limit\" there: a turn on it fails to start without a context limit", path, id, provider.ID, declared.MissingLimitKeys())
			}
		}
		out = append(out, resolved)
	}
	return out, nil
}

func liveModel(provider opencodeconfig.Provider, id string) (opencodeconfig.Model, bool) {
	for _, model := range provider.Models {
		if model.ID == id {
			return model, true
		}
	}
	return opencodeconfig.Model{}, false
}

// providerEndpointAllowsPlainHTTP is true for a host a provider key may cross unencrypted: this machine (loopback, localhost),
// the Docker host alias, or a private network address (a local model server). Any other host must use https.
func providerEndpointAllowsPlainHTTP(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "host.docker.internal" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

func importOpencodeProviders(candidates []string) (protocol.ProviderImportAnswer, error) {
	answer := protocol.ProviderImportAnswer{Suggestions: []protocol.ProviderSuggestion{}}
	config, err := opencodeconfig.Read(candidates)
	if err != nil {
		return answer, err
	}
	answer.Source = config.ShortPath
	for _, id := range config.ProviderIDs {
		p := config.Providers[id]
		if len(answer.Suggestions) >= providerImportMax {
			answer.Skipped = append(answer.Skipped, protocol.ProviderSkipped{ID: id, Reason: "more providers than can be imported at once"})
			continue
		}
		if p.NPM != adapter.CustomProviderNPM {
			reason := "it has no custom endpoint package"
			if p.NPM != "" {
				reason = "it uses the package " + p.NPM + ", only " + adapter.CustomProviderNPM + " is supported"
			}
			answer.Skipped = append(answer.Skipped, protocol.ProviderSkipped{ID: id, Reason: reason})
			continue
		}
		if p.BaseURL == "" {
			answer.Skipped = append(answer.Skipped, protocol.ProviderSkipped{ID: id, Reason: "it has no base URL"})
			continue
		}
		suggestion := protocol.ProviderSuggestion{Provider: adapter.CustomProvider{ID: id, Name: p.Name, NPM: p.NPM, BaseURL: p.BaseURL, KeyEnv: p.KeyEnv,
			Models: []adapter.CustomProviderModel{}}, InlineKey: p.InlineKey}
		for i, model := range p.Models {
			if i >= providerImportModels {
				break
			}
			suggestion.Provider.Models = append(suggestion.Provider.Models, adapter.CustomProviderModel{ID: model.ID, Name: model.Name,
				ContextTokens: model.ContextTokens, OutputTokens: model.OutputTokens})
		}
		answer.Suggestions = append(answer.Suggestions, suggestion)
	}
	return answer, nil
}

// providerEndpointModels asks the endpoints of custom providers which models they serve (OpenAI's GET <base>/models), with the provider's
// own key if it is set here, and returns what they listed as candidates "<provider id>/<model>". A provider that cannot be asked, or that
// answers with an error, is reported by id with a short reason and nothing else: the answer is never copied, since it could echo a key.
// The key is sent only to the provider's own base URL: redirects are not followed.
func providerEndpointModels(ctx context.Context, providers []adapter.CustomProvider, refs map[string]string) ([]protocol.ModelCandidate, map[string]string) {
	ctx, cancel := context.WithTimeout(ctx, providerEndpointsBudget)
	defer cancel()
	client := &http.Client{Timeout: providerEndpointWait, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	type answer struct {
		ids []string
		err error
	}
	answers := make([]answer, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		// A panic in an endpoint call would end the supervisor, so it is reported (when telemetry is on) and raised
		// again as always (telemetry.Go).
		telemetry.Go(ctx, func() {
			defer wg.Done()
			ids, err := askEndpoint(ctx, client, p, refs)
			answers[i] = answer{ids, err}
		})
	}
	wg.Wait()
	// The answers are read in the providers' order, so the candidates and the problems do not depend on which endpoint was quicker.
	var found []protocol.ModelCandidate
	problems := map[string]string{}
	for i, p := range providers {
		if answers[i].err != nil {
			problems[p.ID] = answers[i].err.Error()
			continue
		}
		for _, id := range answers[i].ids {
			slug := p.ID + "/" + id
			if modelID.MatchString(slug) {
				found = append(found, protocol.ModelCandidate{Slug: slug, Label: id, Note: "listed by " + p.ID + "'s own endpoint"})
			}
		}
	}
	return found, problems
}

func askEndpoint(ctx context.Context, client *http.Client, p adapter.CustomProvider, refs map[string]string) ([]string, error) {
	if p.NPM != adapter.CustomProviderNPM || !strings.HasPrefix(p.BaseURL, "https://") && !strings.HasPrefix(p.BaseURL, "http://") || p.KeyEnv != "" && adapter.ProtectedKeyEnv(p.KeyEnv) {
		return nil, errors.New("the provider is not usable")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/models", nil)
	if err != nil {
		return nil, errors.New("the base URL is not usable")
	}
	request.Header.Set("Accept", "application/json")
	if p.KeyEnv != "" {
		key := adapter.EnvValue(p.KeyEnv, refs)
		if key == "" {
			return nil, fmt.Errorf("the key variable %s is not set on this machine", p.KeyEnv)
		}
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("the endpoint was not asked in time")
		}
		return nil, errors.New("the endpoint did not answer")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("the endpoint refused the key (HTTP %d)", response.StatusCode)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the endpoint answered HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, providerEndpointMax+1))
	if err != nil || len(body) > providerEndpointMax {
		return nil, errors.New("the endpoint's answer could not be read")
	}
	var listed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		return nil, errors.New("the endpoint did not answer with a model list")
	}
	var ids []string
	seen := map[string]bool{}
	for _, item := range listed.Data {
		if item.ID != "" && !seen[item.ID] && len(ids) < providerEndpointModelsMax {
			seen[item.ID] = true
			ids = append(ids, item.ID)
		}
	}
	return ids, nil
}

// opencodeListingEnv is the environment `opencode models` runs in: the same private config an agent turn gets (the person's own config
// and project config are ignored, the custom providers are defined), so the listing is what an agent can use. The private config home is
// a fresh folder that cleanup removes: natively under the system's temporary folder, and for a container with a chosen directory below
// dir (which its container mounts). A container using command mode creates its config home in its own temporary directory. The launcher
// forwards the document and settings by name. cleanup is never nil.
func opencodeListingEnv(dir string, containerized bool, providers []adapter.CustomProvider) (env []string, cleanup func(), err error) {
	cleanup = func() {}
	config := map[string]any{"$schema": "https://opencode.ai/config.json", "autoupdate": false, "share": "disabled"}
	if len(providers) > 0 {
		document, _, err := opencode.ProviderDocument(providers)
		if err != nil {
			return nil, cleanup, err
		}
		config["provider"] = document
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return nil, cleanup, err
	}
	if containerized && dir == "" {
		return []string{"OPENCODE_CONFIG_CONTENT=" + string(raw), "OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_CLAUDE_CODE=1",
			"HARNESS_DOCKER_FORWARD_ENV=OPENCODE_CONFIG_CONTENT,OPENCODE_DISABLE_AUTOUPDATE,OPENCODE_DISABLE_PROJECT_CONFIG,OPENCODE_DISABLE_CLAUDE_CODE"}, cleanup, nil
	}
	base := ""
	if containerized {
		base = dir
	}
	private, err := os.MkdirTemp(base, ".aimebu-opencode-config-")
	if err != nil {
		return nil, cleanup, err
	}
	cleanup = func() { _ = os.RemoveAll(private) }
	env = []string{"OPENCODE_CONFIG_CONTENT=" + string(raw), "OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_CLAUDE_CODE=1", "XDG_CONFIG_HOME=" + private}
	if containerized {
		env = append(env, "HARNESS_DOCKER_FORWARD_ENV=OPENCODE_CONFIG_CONTENT,XDG_CONFIG_HOME,OPENCODE_DISABLE_AUTOUPDATE,OPENCODE_DISABLE_PROJECT_CONFIG,OPENCODE_DISABLE_CLAUDE_CODE")
	}
	return env, cleanup, nil
}
