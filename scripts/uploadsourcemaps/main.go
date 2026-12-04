// Command uploadsourcemaps sends the web bundle's source maps to Sentry, so that the browser errors of a release are symbolicated.
//
// usage: go run ./scripts/uploadsourcemaps [--dry-run]
//
// It builds the bundle of the checked-out web files exactly as the server does at start (internal/server.BundleArtifacts), so the files it uploads are
// the ones every install of these sources serves, and packs each script and its map, with the debug id the two share, into one Sentry artifact bundle
// (the scripts' url is ~/bundle/<name>; frames are matched by debug id, not by url). It reads the credentials from the environment and has none of its own:
//
//	SENTRY_AUTH_TOKEN  an auth token that may write releases and source maps (required)
//	SENTRY_ORG         the organization's slug (required)
//	SENTRY_PROJECT     the web project's slug (required)
//	SENTRY_URL         the Sentry address (default https://sentry.io; a regional or self-hosted one, e.g. https://de.sentry.io)
//
// --dry-run builds the bundle, lists the files and sends nothing (it needs no credentials).
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/goccy/go-json"
	aimebu "github.com/hrubymar10/aimebu/v2"
	"github.com/hrubymar10/aimebu/v2/internal/server"
)

type config struct {
	URL, Token, Org, Project string
	// Poll is how long the upload waits between asking whether Sentry has assembled the bundle, and Polls how many times it asks.
	Poll  time.Duration
	Polls int
}

func main() {
	dry := len(os.Args) == 2 && os.Args[1] == "--dry-run"
	if len(os.Args) > 1 && !dry {
		fmt.Fprintln(os.Stderr, "usage: uploadsourcemaps [--dry-run]")
		os.Exit(2)
	}
	artifacts, err := server.BundleArtifacts(aimebu.Web())
	if err != nil {
		fail(err)
	}
	if dry {
		for _, a := range artifacts {
			fmt.Printf("%s  %s  script %d bytes, map %d bytes\n", a.DebugID, a.Name, len(a.Script), len(a.Map))
		}
		return
	}
	cfg, err := configFromEnv(os.Getenv)
	if err != nil {
		fail(err)
	}
	if err := upload(context.Background(), http.DefaultClient, cfg, artifacts); err != nil {
		fail(err)
	}
	fmt.Printf("uploaded %d scripts and their source maps to %s (%s/%s)\n", len(artifacts), cfg.URL, cfg.Org, cfg.Project)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "uploadsourcemaps:", err)
	os.Exit(1)
}

func configFromEnv(get func(string) string) (config, error) {
	cfg := config{URL: strings.TrimRight(get("SENTRY_URL"), "/"), Token: get("SENTRY_AUTH_TOKEN"), Org: get("SENTRY_ORG"), Project: get("SENTRY_PROJECT"), Poll: time.Second, Polls: 120}
	if cfg.URL == "" {
		cfg.URL = "https://sentry.io"
	}
	for name, value := range map[string]string{"SENTRY_AUTH_TOKEN": cfg.Token, "SENTRY_ORG": cfg.Org, "SENTRY_PROJECT": cfg.Project} {
		if value == "" {
			return config{}, fmt.Errorf("%s is not set", name)
		}
	}
	parsed, err := url.Parse(cfg.URL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopback(parsed.Hostname()))) {
		return config{}, fmt.Errorf("SENTRY_URL must be an https address (http only for a loopback host)")
	}
	return cfg, nil
}

func mustHost(raw string) string { parsed, _ := url.Parse(raw); return parsed.Host }

func mustScheme(raw string) string { parsed, _ := url.Parse(raw); return parsed.Scheme }

func isLoopback(host string) bool { return host == "localhost" || host == "127.0.0.1" || host == "::1" }

// bundleZip is the artifact bundle: a manifest and, under files/_/_/, every script and map.
func bundleZip(cfg config, artifacts []server.BundleArtifact) ([]byte, error) {
	type entry struct {
		URL     string            `json:"url"`
		Type    string            `json:"type"`
		Headers map[string]string `json:"headers"`
	}
	files := map[string]entry{}
	for _, a := range artifacts {
		files["_/_/"+a.Name] = entry{URL: "~/bundle/" + a.Name, Type: "minified_source", Headers: map[string]string{"debug-id": a.DebugID, "sourcemap": a.Name + ".map"}}
		files["_/_/"+a.Name+".map"] = entry{URL: "~/bundle/" + a.Name + ".map", Type: "source_map", Headers: map[string]string{"debug-id": a.DebugID}}
	}
	manifest, err := json.Marshal(map[string]any{"org": cfg.Org, "project": cfg.Project, "files": files})
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	add := func(name string, body []byte) error {
		// A fixed time and method: the same files make the same archive, so a repeated upload is recognised.
		w, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Unix(0, 0).UTC()})
		if err != nil {
			return err
		}
		_, err = w.Write(body)
		return err
	}
	if err := add("manifest.json", manifest); err != nil {
		return nil, err
	}
	names := make([]string, 0, 2*len(artifacts))
	bodies := map[string][]byte{}
	for _, a := range artifacts {
		names = append(names, "files/_/_/"+a.Name, "files/_/_/"+a.Name+".map")
		bodies["files/_/_/"+a.Name], bodies["files/_/_/"+a.Name+".map"] = a.Script, a.Map
	}
	sort.Strings(names)
	for _, name := range names {
		if err := add(name, bodies[name]); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func sum(b []byte) string { s := sha1.Sum(b); return hex.EncodeToString(s[:]) }

// upload follows Sentry's chunk upload protocol for an artifact bundle: ask for the upload options, offer the bundle by the checksums of its chunks, send the
// chunks Sentry does not have, and ask until it has assembled them.
func upload(ctx context.Context, client *http.Client, cfg config, artifacts []server.BundleArtifact) error {
	archive, err := bundleZip(cfg, artifacts)
	if err != nil {
		return err
	}
	// No redirect is followed, to any host, a subdomain of the Sentry address included: Go would forward the token to a subdomain, and Sentry's API has no
	// reason to redirect an upload. A 3xx answer is an error that names the status.
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &noRedirect
	api := cfg.URL + "/api/0/organizations/" + url.PathEscape(cfg.Org)
	var options struct {
		URL       string `json:"url"`
		ChunkSize int    `json:"chunkSize"`
	}
	if err := call(ctx, client, cfg, http.MethodGet, api+"/chunk-upload/", "", nil, &options); err != nil {
		return fmt.Errorf("asking for the upload options: %w", err)
	}
	if options.ChunkSize <= 0 {
		options.ChunkSize = 8 << 20
	}
	uploadURL := api + "/chunk-upload/"
	if options.URL != "" {
		base, _ := url.Parse(cfg.URL + "/")
		if ref, err := url.Parse(options.URL); err == nil {
			uploadURL = base.ResolveReference(ref).String()
		}
	}
	// Scheme and host must both equal the configured address's: that scheme is https (http only for a loopback host, checked in configFromEnv), so the token
	// never travels over plain http to a host that is not loopback.
	if target, err := url.Parse(uploadURL); err != nil || target.Host != mustHost(cfg.URL) || target.Scheme != mustScheme(cfg.URL) {
		hint := ""
		if err == nil && target.Scheme == "https" && target.Hostname() != "" && target.Host != mustHost(cfg.URL) {
			hint = fmt.Sprintf("; set SENTRY_URL=%s://%s (only if that is your organization's region) and run it again", target.Scheme, target.Host)
		}
		return fmt.Errorf("sentry's upload address %q is not on %s: it must match SENTRY_URL's scheme and host, so the token goes nowhere else%s", options.URL, cfg.URL, hint)
	}
	chunks := map[string][]byte{}
	var order []string
	for rest := archive; len(rest) > 0; {
		n := min(options.ChunkSize, len(rest))
		piece := rest[:n]
		rest = rest[n:]
		checksum := sum(piece)
		order = append(order, checksum)
		chunks[checksum] = piece
	}
	offer, err := json.Marshal(map[string]any{"checksum": sum(archive), "chunks": order, "projects": []string{cfg.Project}})
	if err != nil {
		return err
	}
	for attempt := 0; attempt < cfg.Polls; attempt++ {
		var state struct {
			State         string   `json:"state"`
			MissingChunks []string `json:"missingChunks"`
			Detail        string   `json:"detail"`
		}
		if err := call(ctx, client, cfg, http.MethodPost, api+"/artifactbundle/assemble/", "application/json", offer, &state); err != nil {
			return fmt.Errorf("offering the bundle: %w", err)
		}
		switch state.State {
		case "ok":
			return nil
		case "error":
			return fmt.Errorf("sentry could not assemble the bundle: %s", state.Detail)
		case "not_found":
			// Whatever sentry lists as missing is sent, on every answer (it may ask in batches), and the wait below applies as for any other state.
			for _, checksum := range state.MissingChunks {
				piece, ok := chunks[checksum]
				if !ok {
					return fmt.Errorf("sentry asked for a chunk %s that is not part of the bundle", checksum)
				}
				if err := sendChunk(ctx, client, cfg, uploadURL, checksum, piece); err != nil {
					return fmt.Errorf("sending chunk %s: %w", checksum, err)
				}
			}
		case "created", "assembling":
		default:
			return fmt.Errorf("sentry answered an unknown state %q", state.State)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(cfg.Poll):
		}
	}
	return fmt.Errorf("sentry did not finish assembling the bundle")
}

func sendChunk(ctx context.Context, client *http.Client, cfg config, target, checksum string, piece []byte) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", checksum)
	if err != nil {
		return err
	}
	if _, err := part.Write(piece); err != nil {
		return err
	}
	if err := form.Close(); err != nil {
		return err
	}
	return call(ctx, client, cfg, http.MethodPost, target, form.FormDataContentType(), body.Bytes(), nil)
}

// call makes one authorized request and reads a JSON answer into out (nil: the answer is ignored). A status other than 2xx is an error that quotes the start of the answer.
func call(ctx context.Context, client *http.Client, cfg config, method, target, contentType string, body []byte, out any) error {
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+cfg.Token)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode/100 != 2 {
		text := strings.TrimSpace(string(answer))
		if len(text) > 200 {
			text = text[:200] + "…"
		}
		return fmt.Errorf("%s %s: %d %s", method, request.URL.Path, response.StatusCode, text)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(answer, out)
}
