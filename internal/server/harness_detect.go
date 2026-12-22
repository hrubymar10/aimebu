package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

const (
	claudeModelsURL     = "https://raw.githubusercontent.com/anthropics/anthropic-sdk-go/main/message.go"
	claudeModelsTimeout = 5 * time.Second
	claudeModelsLimit   = 4 << 20
	detectHarnessWait   = 40 * time.Second
	detectModelsWait    = 30 * time.Second
	// detectKeysWait bounds the small questions about custom providers (is a key variable set, what does the OpenCode config define).
	detectKeysWait   = 8 * time.Second
	detectFailedHint = "Add the model ID manually."
)

// detectedHarness is a candidate the owner may tick; nothing is saved until the owner adds it.
type detectedHarness struct {
	protocol.HarnessCandidate
	Label        string `json:"label"`
	AlreadyAdded bool   `json:"already_added"`
}

// detectedModel is a candidate model; nothing is saved until the owner adds it.
type detectedModel struct {
	protocol.ModelCandidate
	AlreadyListed bool `json:"already_listed"`
}

func (s *Server) requestDetect(ctx context.Context, conn *machineConn, request protocol.DetectRequest, wait time.Duration) (protocol.Frame, error) {
	reqID := fmt.Sprintf("detect-%d", time.Now().UnixNano())
	result := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.launcherPending == nil {
		conn.launcherPending = make(map[string]chan protocol.Frame)
	}
	if conn.launcherPendingKind == nil {
		conn.launcherPendingKind = make(map[string]string)
	}
	conn.launcherPending[reqID] = result
	conn.launcherPendingKind[reqID] = protocol.DetectResult
	conn.harnessMu.Unlock()
	defer func() {
		conn.harnessMu.Lock()
		delete(conn.launcherPending, reqID)
		delete(conn.launcherPendingKind, reqID)
		conn.harnessMu.Unlock()
	}()
	if err := conn.send(protocol.Frame{V: protocol.Version, Type: protocol.Detect, ReqID: reqID, Detect: &request}); err != nil {
		return protocol.Frame{}, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case answer := <-result:
		return answer, nil
	case <-conn.done:
		return protocol.Frame{}, errors.New("machine disconnected")
	case <-ctx.Done():
		return protocol.Frame{}, ctx.Err()
	case <-timer.C:
		return protocol.Frame{}, errors.New("the supervisor did not answer in time")
	}
}

// detectConn finds the connected supervisor of a machine that can look around, or answers why not.
func (s *Server) detectConn(w http.ResponseWriter, machineID string) (*machineConn, bool) {
	conn, err := s.machineForID(machineID)
	if err != nil {
		apiError(w, 503, "machine_unavailable", "the machine is not connected")
		return nil, false
	}
	if !conn.supportsDetect {
		apiError(w, 503, "machine_unavailable", "the machine needs an updated supervisor to auto-detect")
		return nil, false
	}
	return conn, true
}

// machineHarnessDetect lists the harnesses installed on a machine, as candidates the owner ticks. Nothing is saved. It asks the machine's supervisor to look
// at what is installed on the host, and setting harnesses up is the owner's alone, so it is the owner's.
func (s *Server) machineHarnessDetect(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	machineID := r.PathValue("id")
	if _, err := s.Store.MachineByID(r.Context(), machineID); errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "not_found", "machine not found")
		return
	} else if err != nil {
		fail(w, err)
		return
	}
	conn, ok := s.detectConn(w, machineID)
	if !ok {
		return
	}
	answer, err := s.requestDetect(r.Context(), conn, protocol.DetectRequest{Kind: "harnesses"}, detectHarnessWait)
	if err != nil {
		apiError(w, 502, "detect_failed", "Couldn't detect harnesses: "+err.Error())
		return
	}
	if answer.Code != "" {
		apiError(w, 502, "detect_failed", "Couldn't detect harnesses: "+answer.Message)
		return
	}
	existing, err := s.Store.MachineLaunchers(r.Context(), machineID)
	if err != nil {
		fail(w, err)
		return
	}
	candidates := make([]detectedHarness, 0, len(answer.HarnessCandidates))
	for _, candidate := range answer.HarnessCandidates {
		item := detectedHarness{HarnessCandidate: candidate, Label: defaultHarnessLabel(candidate.Family, candidate.Containerized)}
		for _, launcher := range existing {
			if launcher.Tool == candidate.Family && launcher.Containerized == candidate.Containerized && (launcher.Command == candidate.Command || launcher.Command == filepath.Base(candidate.Command)) {
				item.AlreadyAdded = true
			}
		}
		candidates = append(candidates, item)
	}
	writeJSON(w, 200, map[string]any{"candidates": candidates})
}

// machineHarnessModelsDetect lists the models a harness offers, as candidates the owner ticks. Claude's come from the Anthropic SDK's
// published source (fetched only now, on the owner's click, with a built-in list as the fallback); the others are asked of the harness
// itself on its machine, native or containerized alike, with the harness's own arguments first. The command runs in the supervisor's
// config directory unless the request names a folder on that machine (dir), which the person picks when a harness refuses to answer
// from the default one. Nothing is saved.
func (s *Server) machineHarnessModelsDetect(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	result := s.detectHarnessModels(w, r, false)
	if result == nil {
		return
	}
	writeJSON(w, 200, result.response())
}

// machineHarnessModelsSync detects and saves in one owner action. The revision
// read before detection prevents a slow supervisor answer from overwriting an
// edit made while it was running.
func (s *Server) machineHarnessModelsSync(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	result := s.detectHarnessModels(w, r, true)
	if result == nil {
		return
	}
	models, added, removed, skipped := syncHarnessModels(result.listed, result.candidates, result.endpointProblems)
	addedModels, removedModels := changedModelIDs(result.listed, models)
	launcherID, machineID := r.PathValue("launcher"), r.PathValue("id")
	err := s.Store.ReplaceHarnessModelsIfRev(r.Context(), userID(r), machineID, launcherID, models, store.HarnessModelsRev(result.listed))
	if err != nil {
		switch {
		case errors.Is(err, store.ErrStaleHarnessModels):
			apiError(w, 409, "stale_models", "someone changed this harness's models during detection; reload and try again")
		case errors.Is(err, store.ErrInvalidHarnessModels):
			apiError(w, 400, "invalid_models", strings.TrimPrefix(err.Error(), store.ErrInvalidHarnessModels.Error()+": "))
		default:
			fail(w, err)
		}
		return
	}
	response := map[string]any{"models": models, "models_rev": store.HarnessModelsRev(models), "added": added, "removed": removed, "added_models": addedModels, "removed_models": removedModels, "skipped": skipped}
	if result.hiddenModels != nil {
		response["hidden_models"] = result.hiddenModels
	}
	if len(result.endpointProblems) > 0 {
		response["endpoint_problems"] = result.endpointProblems
	}
	if len(result.providerWarnings) > 0 {
		response["provider_warnings"] = result.providerWarnings
	}
	writeJSON(w, 200, response)
}

func changedModelIDs(before, after []store.HarnessModel) ([]string, []string) {
	old, next := map[string]bool{}, map[string]bool{}
	for _, model := range before {
		old[model.Slug] = true
	}
	for _, model := range after {
		next[model.Slug] = true
	}
	added, removed := []string{}, []string{}
	for slug := range next {
		if !old[slug] {
			added = append(added, slug)
		}
	}
	for slug := range old {
		if !next[slug] {
			removed = append(removed, slug)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func syncHarnessModels(listed []store.HarnessModel, candidates []detectedModel, endpointProblems map[string]string) ([]store.HarnessModel, int, int, int) {
	offered := make(map[string]bool, len(candidates))
	counts := make(map[string]int, len(candidates))
	labels := make(map[string]string, len(candidates))
	for _, candidate := range candidates {
		offered[candidate.Slug] = true
		if candidate.Unreachable == "" {
			counts[candidate.Label]++
			labels[candidate.Slug] = candidate.Label
		}
	}
	choiceLabel := func(slug, label string) string {
		if counts[label] > 1 && strings.Contains(slug, "/") && utf8.RuneCountInString(slug) <= 80 {
			return slug
		}
		return label
	}
	next := make([]store.HarnessModel, 0, len(listed))
	seen := make(map[string]bool, len(listed))
	removed := 0
	for _, model := range listed {
		providerID, _, hasProvider := strings.Cut(model.Slug, "/")
		if model.Source == "detected" && !offered[model.Slug] && (!hasProvider || endpointProblems[providerID] == "") {
			removed++
			continue
		}
		if label, ok := labels[model.Slug]; ok && model.Source == "detected" && (model.Label == label || model.Label == model.Slug) {
			model.Label = choiceLabel(model.Slug, label)
		}
		next = append(next, model)
		seen[model.Slug] = true
	}
	added, skipped := 0, 0
	for _, candidate := range candidates {
		if candidate.Unreachable != "" || seen[candidate.Slug] {
			continue
		}
		if len(next) >= store.HarnessModelsMax {
			skipped++
			continue
		}
		next = append(next, store.HarnessModel{Slug: candidate.Slug, Label: choiceLabel(candidate.Slug, candidate.Label), Note: candidate.Note, Source: "detected"})
		seen[candidate.Slug] = true
		added++
	}
	hasDefault := false
	for _, model := range next {
		hasDefault = hasDefault || model.Default
	}
	if len(next) > 0 && !hasDefault {
		next[0].Default = true
	}
	return next, added, removed, skipped
}

type modelDetection struct {
	listed           []store.HarnessModel
	candidates       []detectedModel
	source           string
	endpointProblems map[string]string
	providerWarnings []string
	hiddenModels     *protocol.HiddenModels
}

func (result *modelDetection) response() map[string]any {
	response := map[string]any{"candidates": result.candidates, "source": result.source}
	if len(result.endpointProblems) > 0 {
		response["endpoint_problems"] = result.endpointProblems
	}
	if len(result.providerWarnings) > 0 {
		response["provider_warnings"] = result.providerWarnings
	}
	if result.hiddenModels != nil {
		response["hidden_models"] = result.hiddenModels
	}
	return response
}

// detectHarnessModels reports a failed listing through w and returns nil, so
// both preview and one-click sync use exactly the same detection rules.
func (s *Server) detectHarnessModels(w http.ResponseWriter, r *http.Request, syncModels bool) *modelDetection {
	machineID, launcherID := r.PathValue("id"), r.PathValue("launcher")
	harness, err := s.Store.LauncherByID(r.Context(), machineID, launcherID)
	if err != nil {
		s.launcherMutationError(w, err)
		return nil
	}
	var body struct {
		Dir string `json:"dir"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &body) {
		return nil
	}
	if body.Dir != "" && (!filepath.IsAbs(body.Dir) || strings.ContainsRune(body.Dir, '\x00')) {
		apiError(w, 400, "invalid_dir", "The folder to run the command in must be an absolute path on that machine.")
		return nil
	}
	listed, err := s.Store.HarnessModels(r.Context(), launcherID)
	if err != nil {
		fail(w, err)
		return nil
	}
	var found []protocol.ModelCandidate
	source := ""
	var endpointProblems map[string]string
	var providerWarnings []string
	var hiddenModels *protocol.HiddenModels
	switch {
	case harness.Tool == "claude":
		found, source = s.claudeModelCandidates(r.Context())
	default:
		conn, ok := s.detectConn(w, machineID)
		if !ok {
			return nil
		}
		if body.Dir != "" && !conn.supportsDetectDir {
			apiError(w, 503, "machine_unavailable", "the machine needs an updated supervisor to run auto-detect in a chosen folder")
			return nil
		}
		conn.harnessMu.Lock()
		resolved := ""
		for _, row := range conn.launchers {
			if row.ID == launcherID {
				resolved = row.ResolvedCommand
			}
		}
		conn.harnessMu.Unlock()
		if resolved == "" {
			apiError(w, 409, "launcher_unavailable", "The harness was not found on the machine. "+detectFailedHint)
			return nil
		}
		request := protocol.DetectRequest{Kind: "models", Family: harness.Tool, Command: resolved, Args: harness.Args, Dir: body.Dir, Containerized: harness.Containerized, LauncherID: launcherID}
		if harness.Tool == "opencode" {
			// The listing runs in the private config an agent turn gets, with the harness's custom providers defined and each one's endpoint asked.
			if request.Providers, err = s.Store.HarnessCustomProviders(r.Context(), launcherID); err != nil {
				fail(w, err)
				return nil
			}
			if syncModels && conn.supportsProviders {
				request.Providers, providerWarnings, err = s.discoverOpenCodeProviders(r, conn, harness, request.Providers)
				if err != nil {
					fail(w, err)
					return nil
				}
			}
		}
		answer, err := s.requestDetect(r.Context(), conn, request, detectModelsWait)
		if err != nil {
			apiError(w, 502, "detect_failed", "Couldn't detect the models: "+err.Error()+". "+detectFailedHint)
			return nil
		}
		if answer.Code == "invalid_dir" {
			apiError(w, 400, "invalid_dir", answer.Message)
			return nil
		}
		var asked protocol.ProviderModelsAnswer
		if len(answer.Details) > 0 && json.Unmarshal(answer.Details, &asked) == nil {
			endpointProblems = asked.EndpointProblems
			hiddenModels = asked.HiddenModels
		}
		if answer.Code != "" {
			failure := map[string]any{
				"error": "detect_failed", "message": "Couldn't detect the models: " + strings.TrimRight(answer.Message, ". ") + ". " + detectFailedHint,
				"detect_dir": answer.DetectDir,
			}
			if len(providerWarnings) > 0 {
				failure["message"] = failure["message"].(string) + " " + strings.Join(providerWarnings, " ")
			}
			if len(endpointProblems) > 0 {
				failure["endpoint_problems"] = endpointProblems
			}
			writeJSON(w, 502, failure)
			return nil
		}
		if answer.Message != "" {
			providerWarnings = append(providerWarnings, answer.Message)
		}
		found, source = answer.ModelCandidates, "harness"
	}
	have := map[string]bool{}
	for _, model := range listed {
		have[model.Slug] = true
	}
	candidates := []detectedModel{}
	seen := map[string]bool{}
	for _, candidate := range found {
		candidate = cleanModelCandidate(harness.Tool, candidate)
		if candidate.Slug == "" || seen[candidate.Slug] {
			continue
		}
		seen[candidate.Slug] = true
		candidates = append(candidates, detectedModel{ModelCandidate: candidate, AlreadyListed: have[candidate.Slug]})
	}
	if len(candidates) == 0 && (hiddenModels == nil || hiddenModels.Count == 0) {
		failure := map[string]any{"error": "detect_failed", "message": "Couldn't detect the models: nothing usable was listed. " + detectFailedHint}
		if len(providerWarnings) > 0 {
			failure["message"] = failure["message"].(string) + " " + strings.Join(providerWarnings, " ")
		}
		if len(endpointProblems) > 0 {
			failure["endpoint_problems"] = endpointProblems
		}
		writeJSON(w, 502, failure)
		return nil
	}
	return &modelDetection{listed: listed, candidates: candidates, source: source, endpointProblems: endpointProblems, providerWarnings: providerWarnings, hiddenModels: hiddenModels}
}

// cleanModelCandidate drops what the model list would refuse (a bad id) and trims what it limits (label and note length).
func cleanModelCandidate(family string, model protocol.ModelCandidate) protocol.ModelCandidate {
	if !store.ValidHarnessModelSlug(model.Slug) || family == "opencode" && !strings.Contains(model.Slug, "/") {
		return protocol.ModelCandidate{}
	}
	if model.Label == "" {
		model.Label = model.Slug
	}
	if utf8.RuneCountInString(model.Label) > 80 {
		model.Label = string([]rune(model.Label)[:80])
	}
	if utf8.RuneCountInString(model.Note) > 280 {
		model.Note = string([]rune(model.Note)[:279]) + "…"
	}
	return model
}

// ---- Claude's models, from the Anthropic SDK source ----

// claudeModelCache keeps the last good parse and the ETag it came with, so a repeat click costs a conditional request.
type claudeModelCache struct {
	mu     sync.Mutex
	etag   string
	models []protocol.ModelCandidate
}

var claudeConstRE = regexp.MustCompile(`^\s*(\w+)\s+Model\s*=\s*"([^"]+)"`)
var claudeDatedRE = regexp.MustCompile(`-\d{8}$`)

// parseAnthropicModels reads the model constants of the Anthropic Go SDK's message.go: current models only (not deprecated, not a dated
// snapshot, not a restricted-access one), each with the SDK's own doc comment as its note.
func parseAnthropicModels(source []byte) []protocol.ModelCandidate {
	var models []protocol.ModelCandidate
	var comment []string
	for _, line := range strings.Split(string(source), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			if text := strings.TrimSpace(strings.TrimPrefix(trimmed, "//")); text != "" {
				comment = append(comment, text)
			}
			continue
		}
		match := claudeConstRE.FindStringSubmatch(line)
		if match != nil {
			slug := match[2]
			doc := strings.Join(comment, " ")
			if strings.HasPrefix(slug, "claude-") && !strings.Contains(doc, "Deprecated:") && !claudeDatedRE.MatchString(slug) && !strings.Contains(slug, "mythos") {
				models = append(models, protocol.ModelCandidate{Slug: slug, Label: claudeLabel(slug), Note: doc})
			}
		}
		comment = comment[:0]
	}
	return models
}

// claudeLabel makes "claude-haiku-5-5" read "Claude Haiku 5.5".
func claudeLabel(slug string) string {
	var words []string
	for _, part := range strings.Split(slug, "-") {
		if part == "" {
			continue
		}
		if len(words) > 0 && isDigits(part) && isDigits(words[len(words)-1]) {
			words[len(words)-1] += "." + part
			continue
		}
		words = append(words, strings.ToUpper(part[:1])+part[1:])
	}
	return strings.Join(words, " ")
}

func isDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// claudeModelSnapshot is the list used when the SDK source cannot be fetched; it is the current list of the SDK when this was written.
var claudeModelSnapshot = []protocol.ModelCandidate{
	{Slug: "claude-haiku-5-5", Label: "Claude Haiku 5.5", Note: "Fastest model for high-volume, real-time tasks"},
	{Slug: "claude-sonnet-5-5", Label: "Claude Sonnet 5.5", Note: "Efficient model for coding and agents"},
	{Slug: "claude-fable-5-1", Label: "Claude Fable 5.1", Note: "Frontier intelligence for ambitious tasks across coding, scientific discovery, and enterprise workflows"},
	{Slug: "claude-opus-5-5", Label: "Claude Opus 5.5", Note: "Powerful intelligence for coding, knowledge work, and long-running agents"},
	{Slug: "claude-sonnet-5", Label: "Claude Sonnet 5", Note: "Efficient model for coding and agents"},
	{Slug: "claude-fable-5", Label: "Claude Fable 5", Note: "Next generation of intelligence for the hardest knowledge work and coding problems"},
	{Slug: "claude-opus-5", Label: "Claude Opus 5", Note: "Powerful intelligence for long-running agents and coding"},
	{Slug: "claude-opus-4-8", Label: "Claude Opus 4.8", Note: "Powerful intelligence for long-running agents and coding"},
	{Slug: "claude-opus-4-7", Label: "Claude Opus 4.7", Note: "Powerful intelligence for long-running agents and coding"},
	{Slug: "claude-opus-4-6", Label: "Claude Opus 4.6", Note: "Powerful intelligence for long-running agents and coding"},
	{Slug: "claude-sonnet-4-6", Label: "Claude Sonnet 4.6", Note: "Best combination of speed and intelligence"},
	{Slug: "claude-haiku-4-5", Label: "Claude Haiku 4.5"},
	{Slug: "claude-opus-4-5", Label: "Claude Opus 4.5", Note: "Powerful intelligence for long-running agents and coding"},
}

// claudeModelCandidates returns Claude's models and where they came from: "github" (fetched), "cache" (unchanged since the last fetch) or
// "snapshot" (the fetch failed, so the list built into this server).
func (s *Server) claudeModelCandidates(ctx context.Context) ([]protocol.ModelCandidate, string) {
	cache := &s.claudeModels
	cache.mu.Lock()
	defer cache.mu.Unlock()
	fetch := s.claudeModelsFetch
	if fetch == nil {
		fetch = fetchClaudeModelSource
	}
	etag := ""
	if len(cache.models) > 0 {
		etag = cache.etag
	}
	body, newETag, notModified, err := fetch(ctx, etag)
	switch {
	case err != nil:
		if len(cache.models) > 0 {
			return cache.models, "cache"
		}
		return claudeModelSnapshot, "snapshot"
	case notModified && len(cache.models) > 0:
		return cache.models, "cache"
	}
	models := parseAnthropicModels(body)
	if len(models) == 0 {
		return claudeModelSnapshot, "snapshot"
	}
	cache.etag, cache.models = newETag, models
	return models, "github"
}

// fetchClaudeModelSource gets the SDK source: five seconds, stdlib only, conditional on the last ETag.
func fetchClaudeModelSource(ctx context.Context, etag string) ([]byte, string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, claudeModelsTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, claudeModelsURL, nil)
	if err != nil {
		return nil, "", false, err
	}
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, "", false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if response.StatusCode != http.StatusOK {
		return nil, "", false, fmt.Errorf("the SDK source answered %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, claudeModelsLimit))
	return body, response.Header.Get("ETag"), false, err
}
