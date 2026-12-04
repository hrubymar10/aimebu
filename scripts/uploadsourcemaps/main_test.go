package main

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/server"
)

var fake = []server.BundleArtifact{
	{Name: "app.js", DebugID: "0a1b2c3d-4e5f-4a6b-a7c8-9d0e1f2a3b4c", Script: []byte("console.log(1);\n"), Map: []byte(`{"debugId":"0a1b2c3d-4e5f-4a6b-a7c8-9d0e1f2a3b4c","version":3}`)},
	{Name: "settings-AB12.js", DebugID: "1b2c3d4e-5f6a-4b7c-a8d9-0e1f2a3b4c5d", Script: []byte("console.log(2);\n"), Map: []byte(`{"debugId":"1b2c3d4e-5f6a-4b7c-a8d9-0e1f2a3b4c5d","version":3}`)},
}

// sentry is a fake of the part of Sentry's API the upload uses: it records what it was sent and answers by the script given.
type sentry struct {
	mu       sync.Mutex
	chunks   map[string][]byte
	offered  []string
	states   []string
	auth     map[string]bool
	posted   int
	uploadAt string
	batch    int // when > 0, not_found lists at most this many of the chunks sentry still lacks
}

func newSentry(t *testing.T, states ...string) (*sentry, config) {
	t.Helper()
	f := &sentry{chunks: map[string][]byte{}, states: states, auth: map[string]bool{}, uploadAt: "/api/0/organizations/acme/chunk-upload/"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, config{URL: srv.URL, Token: "test-token", Org: "acme", Project: "web", Poll: time.Millisecond, Polls: 100}
}

func (f *sentry) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth[r.Header.Get("Authorization")] = true
	switch {
	case r.Method == "GET" && r.URL.Path == "/api/0/organizations/acme/chunk-upload/":
		json.NewEncoder(w).Encode(map[string]any{"url": f.uploadAt, "chunkSize": 64, "hashAlgorithm": "sha1"})
	case r.Method == "POST" && r.URL.Path == "/api/0/organizations/acme/chunk-upload/":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		for name, headers := range r.MultipartForm.File {
			for _, h := range headers {
				file, _ := h.Open()
				body, _ := io.ReadAll(file)
				file.Close()
				f.chunks[h.Filename] = body
				_ = name
			}
		}
	case r.Method == "POST" && r.URL.Path == "/api/0/organizations/acme/artifactbundle/assemble/":
		var offer struct {
			Checksum string   `json:"checksum"`
			Chunks   []string `json:"chunks"`
			Projects []string `json:"projects"`
		}
		json.NewDecoder(r.Body).Decode(&offer)
		f.offered = offer.Chunks
		f.posted++
		state := f.states[min(f.posted-1, len(f.states)-1)]
		answer := map[string]any{"state": state}
		if state == "not_found" {
			var missing []string
			for _, checksum := range offer.Chunks {
				if _, have := f.chunks[checksum]; !have {
					missing = append(missing, checksum)
				}
			}
			if len(missing) == 0 && f.batch > 0 {
				answer["state"] = "ok" // a batching sentry has everything now
			}
			if f.batch > 0 && len(missing) > f.batch {
				missing = missing[:f.batch]
			}
			answer["missingChunks"] = missing
		}
		if state == "error" {
			answer["detail"] = "the bundle is broken"
		}
		json.NewEncoder(w).Encode(answer)
	default:
		http.NotFound(w, r)
	}
}

func TestUploadSendsTheBundleInChunksAndWaitsForSentry(t *testing.T) {
	f, cfg := newSentry(t, "not_found", "created", "assembling", "ok")
	if err := upload(context.Background(), http.DefaultClient, cfg, fake); err != nil {
		t.Fatal(err)
	}
	if len(f.offered) < 2 || len(f.chunks) != len(f.offered) {
		t.Fatalf("offered %d chunks, sentry holds %d", len(f.offered), len(f.chunks))
	}
	var archive []byte
	for _, checksum := range f.offered {
		if sum(f.chunks[checksum]) != checksum {
			t.Fatalf("chunk %s arrived changed", checksum)
		}
		archive = append(archive, f.chunks[checksum]...)
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, file := range reader.File {
		open, _ := file.Open()
		body, _ := io.ReadAll(open)
		open.Close()
		got[file.Name] = string(body)
	}
	if got["files/_/_/app.js"] != "console.log(1);\n" || !strings.Contains(got["files/_/_/settings-AB12.js.map"], "1b2c3d4e") {
		t.Fatalf("the bundle's files: %v", got)
	}
	var manifest struct {
		Org, Project string
		Files        map[string]struct {
			URL     string            `json:"url"`
			Type    string            `json:"type"`
			Headers map[string]string `json:"headers"`
		}
	}
	if err := json.Unmarshal([]byte(got["manifest.json"]), &manifest); err != nil {
		t.Fatal(err)
	}
	entry := manifest.Files["_/_/app.js"]
	if manifest.Org != "acme" || manifest.Project != "web" || entry.URL != "~/bundle/app.js" || entry.Type != "minified_source" || entry.Headers["debug-id"] != fake[0].DebugID || entry.Headers["sourcemap"] != "app.js.map" {
		t.Fatalf("the manifest: %+v", manifest)
	}
	if m := manifest.Files["_/_/app.js.map"]; m.Type != "source_map" || m.Headers["debug-id"] != fake[0].DebugID {
		t.Fatalf("the map's entry: %+v", m)
	}
	if len(f.auth) != 1 || !f.auth["Bearer test-token"] {
		t.Errorf("requests carried %v", f.auth)
	}
	if f.posted != 4 {
		t.Errorf("assemble was asked %d times, want 4 (offer, after the chunks, two waits)", f.posted)
	}
}

// Sentry may ask for the missing chunks in batches: whatever it lists on each answer is sent, and the upload keeps asking until it is assembled.
func TestUploadSendsMissingChunksInBatches(t *testing.T) {
	f, cfg := newSentry(t, strings.Split(strings.Repeat("not_found,", 40)+"ok", ",")...)
	f.batch = 1
	if err := upload(context.Background(), http.DefaultClient, cfg, fake); err != nil {
		t.Fatal(err)
	}
	if len(f.offered) < 3 || len(f.chunks) != len(f.offered) {
		t.Fatalf("offered %d chunks, sentry holds %d", len(f.offered), len(f.chunks))
	}
	if f.posted != len(f.offered)+1 {
		t.Errorf("assemble was asked %d times for %d chunks sent one at a time", f.posted, len(f.offered))
	}
}

func TestUploadSendsNothingSentryAlreadyHas(t *testing.T) {
	f, cfg := newSentry(t, "ok")
	if err := upload(context.Background(), http.DefaultClient, cfg, fake); err != nil {
		t.Fatal(err)
	}
	if len(f.chunks) != 0 || f.posted != 1 {
		t.Errorf("sent %d chunks, asked %d times", len(f.chunks), f.posted)
	}
}

func TestUploadReportsWhatSentryRefuses(t *testing.T) {
	_, cfg := newSentry(t, "error")
	if err := upload(context.Background(), http.DefaultClient, cfg, fake); err == nil || !strings.Contains(err.Error(), "the bundle is broken") {
		t.Errorf("an assemble error: %v", err)
	}
	_, cfg = newSentry(t, "assembling")
	cfg.Polls = 3
	if err := upload(context.Background(), http.DefaultClient, cfg, fake); err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Errorf("a bundle that never assembles: %v", err)
	}
	_, cfg = newSentry(t, "ok")
	cfg.Token = ""
	cfg.URL += "/nowhere"
	if err := upload(context.Background(), http.DefaultClient, cfg, fake); err == nil {
		t.Error("a wrong address was not refused")
	}
}

func TestUploadNeverSendsTheTokenToAnotherHost(t *testing.T) {
	f, cfg := newSentry(t, "not_found", "ok")
	f.uploadAt = "http://192.0.2.1/elsewhere"
	err := upload(context.Background(), http.DefaultClient, cfg, fake)
	if err == nil || !strings.Contains(err.Error(), "not on") {
		t.Errorf("an upload address on another host: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "set SENTRY_URL=") {
		t.Errorf("an http upload address suggested a new SENTRY_URL: %v", err)
	}
	if f.posted != 0 {
		t.Errorf("the bundle was offered (%d) before the address was trusted", f.posted)
	}
}

func TestUploadDoesNotSuggestMalformedHTTPSHost(t *testing.T) {
	f, cfg := newSentry(t, "not_found", "ok")
	f.uploadAt = "https://:443/elsewhere"
	err := upload(context.Background(), http.DefaultClient, cfg, fake)
	if err == nil || !strings.Contains(err.Error(), "not on") || strings.Contains(err.Error(), "set SENTRY_URL=") {
		t.Errorf("malformed upload address refusal: %v", err)
	}
	if f.posted != 0 || len(f.chunks) != 0 {
		t.Errorf("the bundle was offered (%d) or chunks sent (%d) before the address was trusted", f.posted, len(f.chunks))
	}
}

func TestUploadSuggestsRegionalHTTPSHostWithoutSendingToken(t *testing.T) {
	var elsewhere []string
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)
	f := &sentry{chunks: map[string][]byte{}, states: []string{"not_found", "ok"}, auth: map[string]bool{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	cfg := config{URL: srv.URL, Token: "test-token", Org: "acme", Project: "web", Poll: time.Millisecond, Polls: 100}
	f.uploadAt = other.URL + "/api/0/organizations/acme/chunk-upload/"
	err := upload(context.Background(), srv.Client(), cfg, fake)
	if err == nil || !strings.Contains(err.Error(), "it must match SENTRY_URL's scheme and host, so the token goes nowhere else") ||
		!strings.Contains(err.Error(), "set SENTRY_URL="+other.URL+" (only if that is your organization's region) and run it again") ||
		!strings.Contains(err.Error(), "only if") {
		t.Errorf("regional upload address refusal: %v", err)
	}
	if f.posted != 0 || len(f.chunks) != 0 || len(elsewhere) != 0 {
		t.Errorf("requests before trusting the address: offered=%d chunks=%d elsewhere=%v", f.posted, len(f.chunks), elsewhere)
	}
}

// An https Sentry that names its own host with http would get the bearer token in plaintext: the scheme must match the configured address too.
func TestUploadNeverSendsTheTokenOverPlainHTTP(t *testing.T) {
	f := &sentry{chunks: map[string][]byte{}, states: []string{"not_found", "ok"}, auth: map[string]bool{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	cfg := config{URL: srv.URL, Token: "test-token", Org: "acme", Project: "web", Poll: time.Millisecond, Polls: 100}
	f.uploadAt = "http://" + strings.TrimPrefix(srv.URL, "https://") + "/api/0/organizations/acme/chunk-upload/"
	err := upload(context.Background(), srv.Client(), cfg, fake)
	if err == nil || !strings.Contains(err.Error(), "not on") {
		t.Errorf("an upload address that downgrades to http: %v", err)
	}
	if f.posted != 0 || len(f.chunks) != 0 {
		t.Errorf("the bundle was offered (%d) or chunks sent (%d) before the address was trusted", f.posted, len(f.chunks))
	}
}

// A redirect is not followed: the token would travel with it, to a subdomain at least (Go keeps Authorization for a subdomain of the first host).
func TestUploadFollowsNoRedirect(t *testing.T) {
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere = append(elsewhere, r.Method+" "+r.URL.Path+" auth="+r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)
	for _, status := range []int{301, 302, 307, 308} {
		redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+r.URL.Path, status)
		}))
		cfg := config{URL: redirecting.URL, Token: "test-token", Org: "acme", Project: "web", Poll: time.Millisecond, Polls: 3}
		err := upload(context.Background(), http.DefaultClient, cfg, fake)
		redirecting.Close()
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) {
			t.Errorf("a %d answer: %v", status, err)
		}
	}
	if len(elsewhere) != 0 {
		t.Errorf("the redirect was followed: %v", elsewhere)
	}
}

func TestBundleZipIsTheSameForTheSameFiles(t *testing.T) {
	a, err := bundleZip(config{Org: "o", Project: "p"}, fake)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := bundleZip(config{Org: "o", Project: "p"}, []server.BundleArtifact{fake[1], fake[0]})
	if !bytes.Equal(a, b) {
		t.Error("the archive depends on the order of the files")
	}
}

func TestConfigComesFromTheEnvironmentAlone(t *testing.T) {
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }
	full := map[string]string{"SENTRY_AUTH_TOKEN": "t", "SENTRY_ORG": "o", "SENTRY_PROJECT": "p"}
	cfg, err := configFromEnv(env(full))
	if err != nil || cfg.URL != "https://sentry.io" {
		t.Fatalf("defaults: %+v, %v", cfg, err)
	}
	for _, drop := range []string{"SENTRY_AUTH_TOKEN", "SENTRY_ORG", "SENTRY_PROJECT"} {
		less := map[string]string{}
		for k, v := range full {
			if k != drop {
				less[k] = v
			}
		}
		if _, err := configFromEnv(env(less)); err == nil || !strings.Contains(err.Error(), drop) {
			t.Errorf("without %s: %v", drop, err)
		}
	}
	for url, ok := range map[string]bool{"https://de.sentry.io/": true, "http://127.0.0.1:9000": true, "http://localhost:9000": true, "http://sentry.example.com": false, "ftp://x": false, "not a url": false} {
		with := map[string]string{"SENTRY_URL": url}
		for k, v := range full {
			with[k] = v
		}
		if _, err := configFromEnv(env(with)); (err == nil) != ok {
			t.Errorf("SENTRY_URL=%q: %v (want ok=%v)", url, err, ok)
		}
	}
}
