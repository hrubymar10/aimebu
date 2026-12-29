package server

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/goccy/go-json"
	aimebu "github.com/hrubymar10/aimebu/v2"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// get reads a URL of a test server, asking for gzip as a browser does when `gzipped`, and returns the response and its body as it came (not decoded).
func fetchRaw(t *testing.T, url string, gzipped bool) (*http.Response, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gzipped {
		request.Header.Set("Accept-Encoding", "gzip")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	client := &http.Client{Transport: transport}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, body
}

// The page of the real embedded app starts from one bundle: the bundle is served minified and gzipped with its map, the page names it with the version, it
// asks the browser for no module of the app (the import map stays for the vendored libraries that are fetched on demand), and the policy is the same.
func TestThePageStartsFromTheBundle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	page, html := fetchRaw(t, f.http.URL+"/", false)
	version := regexp.MustCompile(`/bundle/app\.js\?v=([0-9a-f]+)"`).FindSubmatch(html)
	if page.StatusCode != 200 || len(version) != 2 {
		t.Fatalf("the page does not start from /bundle/app.js?v=…: status %d\n%s", page.StatusCode, html)
	}
	text := string(html)
	for _, forbidden := range []string{`src="/js/app.js`, `rel="modulepreload" href="/js/`, `rel="modulepreload" href="/vendor/`} {
		if strings.Contains(text, forbidden) {
			t.Errorf("the page still has %s", forbidden)
		}
	}
	if !strings.Contains(text, `<script type="importmap">`) {
		t.Error("the import map is gone, and lazily fetched vendor files need it")
	}
	if policy := page.Header.Get("Content-Security-Policy"); strings.Contains(policy, "unsafe-eval") || strings.Contains(policy, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("the policy allows eval or inline script: %s", policy)
	}

	url := f.http.URL + "/bundle/app.js?v=" + string(version[1])
	plain, source := fetchRaw(t, url, false)
	if plain.StatusCode != 200 || plain.Header.Get("Content-Encoding") != "" || plain.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		!strings.HasPrefix(plain.Header.Get("Content-Type"), "text/javascript") || !strings.Contains(plain.Header.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("bundle: status %d, encoding %q, cache %q, type %q, vary %q", plain.StatusCode, plain.Header.Get("Content-Encoding"), plain.Header.Get("Cache-Control"), plain.Header.Get("Content-Type"), plain.Header.Get("Vary"))
	}
	var sharedSources []string
	// Minified (the sources are 1.3 MB with their comments and indentation; the templates' own text is kept as it is), not a stub, and no eval: the policy
	// forbids it, and a build that quietly started to need it would only fail in a browser.
	if len(source) < 200_000 || len(source) > entryCeiling || bytes.Contains(source, []byte("eval(")) || bytes.Contains(source, []byte("new Function(")) {
		t.Fatalf("the bundle is %d bytes (want 200 KB to %d bytes for the entry chunk), or uses eval", len(source), entryCeiling)
	}
	if !bytes.Contains(source, []byte("//# sourceMappingURL=app.js.map")) {
		t.Error("the bundle does not name its source map")
	}
	// Function and class names survive minification (esbuild's keep-names records them as strings): an error report names them.
	// (Code the entry shares with a lazy chunk is moved to a chunk the entry imports at load, and the page hints it.)
	loaded := append([]byte(nil), source...)
	for _, shared := range regexp.MustCompile(`<link rel="modulepreload" href="/bundle/([A-Za-z0-9_-]+\.js)">`).FindAllSubmatch(html, -1) {
		_, body := fetchRaw(t, f.http.URL+"/bundle/"+string(shared[1]), false)
		loaded = append(loaded, body...)
		_, chunkMap := fetchRaw(t, f.http.URL+"/bundle/"+string(shared[1])+".map", false)
		var chunkParsed struct {
			Sources []string `json:"sources"`
		}
		if json.Unmarshal(chunkMap, &chunkParsed) == nil {
			sharedSources = append(sharedSources, chunkParsed.Sources...)
		}
	}
	if len(sharedSources) == 0 {
		t.Error("the page hints no shared chunk of the entry")
	}
	for _, name := range []string{`"Chat"`, `"Sidebar"`, `"request"`} {
		if !bytes.Contains(loaded, []byte(name)) {
			t.Errorf("the bundle does not keep the name %s", name)
		}
	}
	// The browser's gzip: the same file, smaller, decoded by whoever asked for it.
	packed, packedBody := fetchRaw(t, url, true)
	if packed.Header.Get("Content-Encoding") != "gzip" || len(packedBody) >= len(source)/2 {
		t.Fatalf("gzip: encoding %q, %d bytes for %d", packed.Header.Get("Content-Encoding"), len(packedBody), len(source))
	}
	reader, err := gzip.NewReader(bytes.NewReader(packedBody))
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(unpacked, source) {
		t.Fatalf("the gzipped bundle is not the bundle (%v)", err)
	}
	// A request that does not carry the version is not cached for good.
	if stale, _ := fetchRaw(t, f.http.URL+"/bundle/app.js", false); stale.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("an unversioned bundle is cached: %q", stale.Header.Get("Cache-Control"))
	}
	// The source map names the app's files, not the build's.
	smap, mapBody := fetchRaw(t, f.http.URL+"/bundle/app.js.map", true)
	var parsed struct {
		Version int      `json:"version"`
		Sources []string `json:"sources"`
	}
	if smap.StatusCode != 200 || smap.Header.Get("Content-Encoding") != "" || json.Unmarshal(mapBody, &parsed) != nil || parsed.Version != 3 {
		t.Fatalf("source map: status %d, %v", smap.StatusCode, json.Unmarshal(mapBody, &parsed))
	}
	names := strings.Join(append(parsed.Sources, sharedSources...), "\n")
	for _, want := range []string{"js/chat.js", "js/pages/sidebar/store.js", "vendor/preact/preact.mjs"} {
		if !strings.Contains(names, want) {
			t.Errorf("the source map does not list %s", want)
		}
	}
	for _, source := range parsed.Sources {
		if strings.Contains(source, "embedded:embedded:") {
			t.Errorf("a source of the map repeats the namespace: %s", source)
		}
		if strings.Contains(source, "/Users/") || strings.Contains(source, "/home/") || strings.Contains(source, "/tmp/") {
			t.Errorf("a source of the map names a machine path: %s", source)
		}
	}
	// The lazily loaded parts (Settings, the v1 import wizard) are chunks the entry imports by name: served under that name, packed, cached for good, and
	// all of it (entry and chunks) stays inside the total ceiling.
	chunkNames := regexp.MustCompile(`import\("\./([A-Za-z0-9_-]+\.js)"\)`).FindAllSubmatch(source, -1)
	if len(chunkNames) < 2 {
		t.Fatalf("the entry imports %d chunks lazily, want Settings and the import wizard at least", len(chunkNames))
	}
	for _, found := range chunkNames {
		name := string(found[1])
		plainChunk, chunkSource := fetchRaw(t, f.http.URL+"/bundle/"+name, false)
		if plainChunk.StatusCode != 200 || plainChunk.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" || !strings.HasPrefix(plainChunk.Header.Get("Content-Type"), "text/javascript") {
			t.Fatalf("chunk %s: status %d, cache %q, type %q", name, plainChunk.StatusCode, plainChunk.Header.Get("Cache-Control"), plainChunk.Header.Get("Content-Type"))
		}
		packedChunk, packedChunkBody := fetchRaw(t, f.http.URL+"/bundle/"+name, true)
		if packedChunk.Header.Get("Content-Encoding") != "gzip" || len(packedChunkBody) >= len(chunkSource) {
			t.Fatalf("chunk %s is not packed: %q, %d for %d", name, packedChunk.Header.Get("Content-Encoding"), len(packedChunkBody), len(chunkSource))
		}
		if mapResponse, _ := fetchRaw(t, f.http.URL+"/bundle/"+name+".map", false); mapResponse.StatusCode != 200 {
			t.Errorf("chunk %s has no source map: %d", name, mapResponse.StatusCode)
		}
	}
	if missing, _ := fetchRaw(t, f.http.URL+"/bundle/nothing-ABCDEFGH.js", false); missing.StatusCode == 200 && strings.HasPrefix(missing.Header.Get("Content-Type"), "text/javascript") {
		t.Error("a chunk that does not exist is served")
	}
	// The modules are still served as they were (a debugging switch and the tests of the app's internals use them).
	if module, body := fetchRaw(t, f.http.URL+"/js/api.js", false); module.StatusCode != 200 || !bytes.Contains(body, []byte("export async function request")) {
		t.Fatalf("a module is no longer served: %d", module.StatusCode)
	}
}

// With the bundle off the page starts from its modules, with the preload hints, as it did.
func TestTheBundleCanBeTurnedOffForDebugging(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.NoWebBundle = true
	server := httptest.NewServer(f.srv.Handler())
	t.Cleanup(server.Close)
	_, html := fetchRaw(t, server.URL+"/", false)
	text := string(html)
	if !regexp.MustCompile(`src="/js/app\.js\?v=[0-9a-f]+"`).MatchString(text) || !strings.Contains(text, `rel="modulepreload"`) || strings.Contains(text, "/bundle/") {
		t.Fatalf("with the bundle off the page should start from /js/app.js with preload hints:\n%s", text)
	}
	if response, _ := fetchRaw(t, server.URL+"/bundle/app.js", false); response.StatusCode != 404 && !strings.Contains(response.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("the bundle is served with the bundle off: %d", response.StatusCode)
	}
}

// forgetSaidBundleFailures empties the process-wide memory of the bundle failures already said, and the prepared-assets cache (which would otherwise
// replay a failed preparation without saying it again), so a test of what is said starts from nothing.
func forgetSaidBundleFailures() {
	assetsCache.Range(func(key, _ any) bool { assetsCache.Delete(key); return true })
	bundleFailuresSaid.Range(func(key, _ any) bool { bundleFailuresSaid.Delete(key); return true })
}

func TestWebBundleEnv(t *testing.T) {
	for value, want := range map[string]bool{"": true, "on": true, "1": true, "off": false, "OFF": false, " 0 ": false, "false": false, "no": false} {
		t.Setenv(webBundleEnv, value)
		if got := webBundleEnabled(); got != want {
			t.Errorf("%s=%q: enabled=%v, want %v", webBundleEnv, value, got, want)
		}
	}
}

// The bundle is an optimisation. When it cannot be made (a file that imports something that is not there, or a bare name the import map does not know) the
// app is served from its modules as it was, the failure is logged loudly and sent to Sentry when telemetry is on: a broken bundler never makes a broken page.
// This test sets the process-wide reporter, so it does not run in parallel. It also starts from, and leaves, an empty memory of the failures already said
// (a process-wide map): without that, a second run in the same process (`-count=N`) finds its failures already said and sees silence.
func TestABundleThatCannotBeMadeFallsBackToTheModulesLoudly(t *testing.T) {
	forgetSaidBundleFailures()
	defer forgetSaidBundleFailures()
	index := `<!doctype html><script type="importmap">{"imports":{"preact":"/vendor/preact/preact.mjs"}}</script><script type="module" src="/js/app.js"></script>`
	files := fstest.MapFS{
		"index.html":               {Data: []byte(index)},
		"js/app.js":                {Data: []byte(`import { x } from './missing.js'; import { h } from 'preact'; console.log(x, h);`)},
		"vendor/preact/preact.mjs": {Data: []byte(`export const h = 1;`)},
	}
	transport := &captureTransport{}
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	for _, broken := range []struct{ name, source, mention string }{
		{"a missing file", `import { x } from './missing.js'; import { h } from 'preact'; console.log(x, h);`, "missing.js"},
		{"an unknown bare import", `import 'left-pad'; import { h } from 'preact'; console.log(h);`, "left-pad"},
	} {
		files["js/app.js"] = &fstest.MapFile{Data: []byte(broken.source)}
		logged.Reset()
		assets, err := prepareWebAssets(files, true)
		if err != nil || assets.bundle != nil {
			t.Fatalf("%s: the page must be served from its modules, not fail: bundle=%v err=%v", broken.name, assets.bundle != nil, err)
		}
		page := string(assets.index)
		if !regexp.MustCompile(`src="/js/app\.js\?v=[0-9a-f]+"`).MatchString(page) || strings.Contains(page, "/bundle/") {
			t.Fatalf("%s: the page does not start from its modules: %s", broken.name, page)
		}
		if line := logged.String(); !strings.Contains(line, "WARNING") || !strings.Contains(line, "bundle could not be built") || !strings.Contains(line, broken.mention) {
			t.Fatalf("%s: the failure is not logged loudly, with its cause: %q", broken.name, line)
		}
		if _, ok := assets.scripts["js/app.js"]; !ok {
			t.Fatalf("%s: the module is not served", broken.name)
		}
	}
	// The same failure again (the handler is built more than once in a process) is not said again: no new log line, no new event.
	logged.Reset()
	for i := 0; i < 3; i++ {
		if _, err := prepareWebAssets(files, true); err != nil {
			t.Fatal(err)
		}
	}
	if logged.Len() != 0 {
		t.Fatalf("a failure that was already said is logged again: %q", logged.String())
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	reported := 0
	for _, event := range transport.events {
		// An error that wraps another is reported as the chain, the cause first.
		for _, exception := range event.Exception {
			if strings.HasPrefix(exception.Value, "web bundle: ") {
				reported++
				break
			}
		}
	}
	transport.mu.Unlock()
	if reported != 2 {
		t.Fatalf("the two failures were reported to Sentry %d times", reported)
	}

	// A vendor file the page fetches on demand is not a failure: it stays the URL it is.
	files["js/missing.js"] = &fstest.MapFile{Data: []byte(`export const x = 2;`)}
	files["js/app.js"] = &fstest.MapFile{Data: []byte(`import { x } from './missing.js'; import { h } from 'preact'; export const y = import('/vendor/lazy/thing.js?v=1'); console.log(x, h);`)}
	assets, err := prepareWebAssets(files, true)
	if err != nil || assets.bundle == nil || !bytes.Contains(assets.bundle.js, []byte("/vendor/lazy/thing.js?v=1")) {
		t.Fatalf("a vendor file fetched on demand is left as its URL: %v", err)
	}
}

// The version in the page is the sources' and the bundle's: the same sources bundled differently are another version, so a cached bundle is not taken for
// the new one (an esbuild upgrade changes the output and not the sources); and a request that is not under the version can be answered 304 by its ETag.
func TestTheBundleIsPartOfTheVersionAndHasAnETag(t *testing.T) {
	t.Parallel()
	index := `<!doctype html><link rel="stylesheet" href="/css/layers.css"><script type="importmap">{"imports":{}}</script><script type="module" src="/js/app.js"></script>`
	files := fstest.MapFS{"index.html": {Data: []byte(index)}, "css/layers.css": {Data: []byte("a{}")}, "js/app.js": {Data: []byte(`console.log(1)`)}}
	bundled, err := prepareWebAssets(files, true)
	if err != nil || bundled.bundle == nil {
		t.Fatalf("bundle: %v", err)
	}
	modules, err := prepareWebAssets(files, false)
	if err != nil || modules.version == bundled.version {
		t.Fatalf("the bundle is not part of the version: %q for both (%v)", modules.version, err)
	}
	f := newFixture(t)
	_, html := fetchRaw(t, f.http.URL+"/", false)
	version := regexp.MustCompile(`/bundle/app\.js\?v=([0-9a-f]+)"`).FindSubmatch(html)
	if len(version) != 2 {
		t.Fatal("no versioned bundle in the page")
	}
	first, _ := fetchRaw(t, f.http.URL+"/bundle/app.js?v="+string(version[1]), true)
	tag := first.Header.Get("ETag")
	if tag == "" || tag != `"`+string(version[1])+`-gzip"` {
		t.Fatalf("the packed bundle's ETag is %q", tag)
	}
	plain, _ := fetchRaw(t, f.http.URL+"/bundle/app.js", false)
	if plain.Header.Get("ETag") == tag || plain.Header.Get("ETag") == "" {
		t.Fatalf("the plain and the packed body share an ETag: %q %q", plain.Header.Get("ETag"), tag)
	}
	request, _ := http.NewRequest(http.MethodGet, f.http.URL+"/bundle/app.js", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	request.Header.Set("If-None-Match", tag)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	client := &http.Client{Transport: transport}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotModified {
		t.Fatalf("an unchanged bundle is revalidated with %d, want 304", response.StatusCode)
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"": false, "gzip": true, "GZIP": true, "gzip, deflate, br": true, "deflate, gzip;q=0.8": true, "*": true,
		"gzip;q=0": false, "gzip; q=0.0": false, "br, gzip;q=0, deflate": false, "identity": false, "x-gzip": false, "gzip;q=0, *": false, "*;q=0": false,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}

// History of the measures. Every gzipped number below was a measure taken on one toolchain on the day, kept as history only: none of them is a ceiling, and
// the test reads no gzip value to pass or fail (see bundleSizeFailure). Removing the sidebar layout experiment took the tree to 600,996 entry bytes, 1,184,890 bytes across scripts and 385,628 gzipped (from 604,283, 1,190,030 and
// 387,336). Giving every script its debug id (the one-line banner and the `//# debugId=` comment: web_bundle.go, stampDebugID, and the debug_meta scrub in
// web/js/telemetry.js) then measures 601,138 entry bytes, 1,190,560 bytes across scripts and 389,193 gzipped: +142 entry bytes, +5,670 across the build's 39
// scripts (the banner and the comment are in each, so the cost grows with the number of chunks) and +3,565 gzipped (the ids do not pack). The
// all-scripts ceiling goes up to the next 500 above that measure, and so does the gzip ceiling (389,193 to 389,500): 389,193 passed the old 387,500 only
// through the toolchain tolerance below, which is for the toolchains' differing output and not for growth. The entry ceiling stands.
// The size ceilings count every script of the build: the entry and every chunk (the lazily fetched ones and the ones the entry imports at load), the maps
// left out. At alpha.20 the tree measures 596,546 entry bytes, 1,178,100 bytes across scripts, and 381,383 bytes gzipped.
// On the alpha.21 tree with the D1 pages package (the shared mount-host and download-anchor helpers, the folder field's and notify settings' islands,
// the room panel's, handbook's and sidebar header's components) it measures 597,568 entry bytes, 1,182,064 bytes across scripts, and 383,310 gzipped:
// +3,964 raw bytes over alpha.20, and the all-scripts ceiling goes up by the same measure (entry and gzip stay under theirs).
// With the native app bridge the alpha.21 tree measures 599,015 entry bytes, 1,182,776 bytes across scripts, and 382,996 bytes gzipped.
// On the integrated alpha.21 tree, with the D1 pages package and the native app bridge combined, it measures 602,624 entry bytes,
// 1,187,077 bytes across scripts, and 386,277 bytes gzipped: the two pins' web changes overlap in app.js and the shared pages, so the
// combined tree is larger than either pin's own tree and the ceilings here cover the integrated tree, not this pin's alone.
// At alpha.19 the tree measures 591,319 entry bytes, 1,169,424 bytes across scripts, and 378,379 bytes gzipped.
// At alpha.18 the tree measures 589,068 entry bytes, 1,157,777 bytes across scripts, and 374,660 bytes gzipped.
// At alpha.17 the tree measures 590,073 entry bytes, 1,151,556 bytes across scripts, and 372,518 bytes gzipped (each file packed on its own,
// as served). The final alpha.18 tree with the per-machine quiet hours measures 587,700 entry bytes, 1,164,137 bytes across scripts, and
// 376,677 bytes gzipped. The raw-byte ceilings are exact: esbuild's output is byte-stable for the same sources, so any real growth fails there. The gzipped size is
// not stable: gzipBytes (internal/server/static_assets.go) packs with Go's compress/flate, whose output differs between Go toolchains — the same tree
// packs to 370,955 bytes under go1.26.1 (what a `go 1.26.1` go.mod makes CI install; a tagged build failed 955 bytes over the ceiling) and to 367,971
// bytes under go1.27.3 (what a development machine had). gzipToolchainTolerance gives the gzip ceiling that much slack, so a different toolchain cannot
// fail a tree whose bundle did not grow; a real growth of a few KB still fails (the raw ceilings carry it).
// The project settings' live agents limit (its own lazy chunk) brings the tree to 604,282 entry bytes (the entry ceiling stands; it measured 604,032 before),
// 1,199,109 bytes across scripts (1,197,380 before) and 394,155 gzipped (393,316 before); the two ceilings round the measure up to 500.
// The integrated beta.2 tree (charts, the Inbox withdraw controls, memory notices and the review links, the live agents field, the
// catch-up count fix, the chat's row-state moves) measures 604,988 entry bytes, 1,199,499 bytes across scripts and 395,702 gzipped.
// Each item stayed under the entry ceiling on its own; their small entry additions together pass it by 488 bytes, so the entry
// ceiling goes up to the next 500 above the integrated measure, and so do the other two.
// With the memory review modal (its review view and line diff in the lazy Knowledge chunk) the tree measures 604,982 entry bytes,
// 1,207,017 bytes across scripts and 398,056 gzipped; the entry ceiling stands, the other two go to the next 500 above the measure.
// The person-agent DM Reply in control and the project settings' commit guard
// field together measure 608,347 entry bytes and 1,212,789 bytes across scripts;
// the raw ceilings round to the next 500.
// The standing-approval confirmation (the Make standing button on the message
// header and its wake rule) measures 609,252 entry bytes and 1,213,694 bytes
// across scripts; both ceilings go to the next 500 above.
// The New project dialog's create-folder offer (the offer button in the entry's
// new-project form and the retry field in app.js) measures 608,799 entry bytes
// and 1,213,241 bytes across scripts; both ceilings go to the next 500 above.
// The owner's Full backups section of Settings -> Backup & restore (its own module in the General page chunk, with its system-event label)
// measures 607,829 entry bytes and 1,217,211 bytes across scripts; the all-scripts ceiling goes to the next 500 above, the entry ceiling stands.
// The b5-ux settings work (read-only banners, the machines section toggles, the
// hc theme rules and their tests) measures 609,227 entry bytes and 1,214,801
// bytes across scripts on its own parent (history; the final stack commit
// re-measures both ceilings).
// The settings drill-down (a category's sub-sections as pages of their own)
// measures 610,025 entry bytes on its own parent (history; the final stack
// commit re-measures both ceilings).
// The gzip ceiling and its tolerance are gone: the beta.3 CI run (https://github.com/hrubymar10/aimebu/actions/runs/47693883395) measured the same bundle bytes
// (605,260 entry, 1,209,702 across scripts) as a development machine but 402,512 gzipped under go.mod's go 1.26.1 against 399,302 under go1.27.3, over the
// 398,500 ceiling and its 1% tolerance (402,485). compress/flate's output changes with the Go release, so a gzip ceiling would fail again at every toolchain
// update; the raw-byte ceilings below do not depend on the toolchain (esbuild is pinned) and carry the growth check alone.

// The beta.5 stack (the effort write path and the Spawn dialog work, the model
// combobox, the system-note summaries, the shell, chat and panel UX fixes, the
// settings pages and their drill-down, the full-backup controls, the standing
// approval button and the withdraw card, among others) measures 610,747 entry
// bytes and 1,233,444 across scripts; each ceiling rounds the measure up to 500.
// The per-project command-environment setting adds its own settings sub-section
// to the project page (web/js/pages/project/command-env.js): 610,993 entry bytes
// and 1,235,956 across scripts; both ceilings go to the next 500 above.
// The beta.6 batch stacked on it (the join-agent-chats switch, the Safari
// inbox and code display polish, the long-code-lines setting among them, with
// the dead :not(*) hover selectors dropped) measures 611,083 entry bytes and
// 1,238,373 across scripts; both ceilings go to the next 500 above. The
// HTTPS settings page, the Config file settings page and the phone swipe
// gestures add to the bundle: the combined stack measures 612,791 entry
// bytes and 1,247,666 across scripts, and both ceilings go to the next 500
// above the combined measure.
// The rc1 touch-and-ordering stack (the shared model-order comparator and the
// sorted role pool, the flash-ms module, the proposed answer's touch long
// press) and the self-drawn checkbox (the shared checkbox style with its check
// strips and the per-theme --on-accent tokens) measure 612,110 entry bytes and
// 1,240,163 across scripts, under the ceilings above.
// The answer rules (docs/design/answers.md: answer mode, Own answer…, the receipt of a custom answer) on top of it measure 612,690 entry bytes and 1,240,743 across
// scripts, under the ceilings above too.
// The rc1 stack on top of those (the answers kind in the store, the sweep's
// kept-worktree re-check, the resource-retry recovery, the adapter's named
// start fields, and the web answer long press, flash and model-order fixes
// already counted above) measures 614,573 entry bytes and 1,250,524 across
// scripts; both ceilings went to the next 500 above. The rc1 part-2 stack on
// top of that (the launcher diagnostics, the ask's manager routing and its
// catalog, the output link, the config page chain, the removed-profile flow,
// the answer card states, the nested test lock, the empty-wake narrow, the
// keychain narrow, the reviewer flag, and the e2e shim path) measures
// 616,756 entry bytes and 1,254,717 across scripts. The rc.1 later pins on
// top of that (the machine-writer queue fix, the pools-without-default work
// with its empty-pool popup and Recommended models panel, the reviewer-off
// setup step, the routine-unread column, the app-mac and swipe-edge fixes,
// and the inbox-flash test gate) measure 618,237 entry bytes and 1,268,188
// across scripts; both ceilings again go to the next 500 above. The percent
// formatter (web/js/percent-text.js and its call sites) adds 332 bytes: the
// all-scripts build measures 1,268,520, so that ceiling goes to 1,268,700.
// The leader re-measures once at the end and may drop or adjust this raise.
// The rc.2 assembly (the accepted rc.2 pins on master 92ddbfd4, with the
// resizer, pool picker, By priority, sidebar tooltip and the rest of their
// bundle changes) measures 619,986 entry bytes and 1,272,775 across scripts,
// so the entry ceiling goes to 620,500 and the all-scripts ceiling to
// 1,273,500: the entry margin is about 514 bytes and the all-scripts margin
// about 725 bytes, so one small web change does not fail the ceiling.
// The rc.4 assembly (the accepted rc.4 pins on base 5d698eba, with the
// git-shim and stash guards, the pre-migration backup, the list_agents
// paging and roster context, the system-notice theme row, the settings
// categories, the researcher read-config migration, the stop guard for
// run_command jobs, the routine-notice sidebar order, the queued
// compaction request on the deliver frame and the project command guard
// across every harness) measures 623,118 entry bytes and 1,284,255
// across scripts under go test
// -run TestTheBundleStaysWithinItsCeilings, so both ceilings go to the
// next 1024 above the measure.
// The rc.5 assembly (the accepted rc.5 pins on master 6e3e588d, with the
// failing-manager recovery stretch and the bulk Retry, the delete-project
// stop wait, the person's time zone and format on every date, the
// explicit compaction for opencode and codex, the provider limits from
// the machine's config, the managed agent's attention card, the
// main-checkout guard for an agent without a worktree, the
// needs_attention etiquette sentence, the warm-end grace test and the
// Firefox sign-in e2e) measures 626,507 entry bytes and 1,292,216
// across scripts under go test
// -run TestTheBundleStaysWithinItsCeilings, so both ceilings go to the
// next 1024 above the measure.
// The rc.6 integration (the accepted pins stacked on master e534072f:
// the machine stop cause, the composer draft clear, the open-turn
// concurrency cap, the Insights metric switch and whole-range quota
// axis, the four-metric series, the Insights move into Usage and the
// Accounts rename, the KPI and table alignment, and the eleven Insights
// chart fixes) measures 628,161 entry bytes and 1,326,169 across
// scripts under go test -run
// TestTheBundleStaysWithinItsCeilings, so both ceilings go to the next
// 1024 above the measure (entry 628,736 = 614 x 1024). This is a
// ceiling-only commit: the stacked commits left the ceilings unchanged.
// Recovery ownership copy and editable account limits while switching is
// off measure 630,427 entry bytes and 1,336,421 across scripts, so both
// ceilings go to the next 1024 above the measure.
// The usage-alert ID cache in the inbox model and store measures
// 629,503 entry bytes and 1,333,695 across scripts.
// The rc.7 assembly of both pins on the dispatcher-stall base measures
// 631,554 entry bytes and 1,337,548 across scripts under go test -run
// TestTheBundleStaysWithinItsCeilings, so both ceilings go to the next
// 1024 above the measure (entry 631,808 = 617 x 1024).
// The one-popover-owner registry and its conversions measure 634,591 entry
// bytes and 1,342,119 across scripts under go test -run
// TestTheBundleStaysWithinItsCeilings, so both ceilings go to the next 1024
// above the measure (entry 634,880 = 620 x 1024; all scripts 1,342,464 =
// 1,311 x 1024). The unbound-agent journal turn label on top measures 634,682
// entry bytes and 1,342,210 across scripts, inside both ceilings. The roster
// lifetime work (agent-source.js, the agents store and page, chat.js,
// sender-identity.js, app.js) on top measures 637,670 entry bytes and
// 1,345,198 across scripts, so both ceilings go to the next 1024 above the
// measure (entry 637,952 = 623 x 1024; all scripts 1,345,536 = 1,314 x 1024).
// The spawn-refusal card state and agent summary chip on top measure 638,196
// entry bytes and 1,345,787 across scripts, so both ceilings go to the next
// 1024 above the measure (entry 638,976 = 624 x 1024; all scripts 1,346,560 =
// 1,315 x 1024). The parallel room opening work on top measures 639,000 entry
// bytes and 1,346,591 across scripts, so both ceilings go to the next 1024
// above the measure (entry 640,000 = 625 x 1024; all scripts 1,347,584 =
// 1,316 x 1024). The rc.7 assembly on b796c7a7 measures 640,689 entry
// bytes, so the entry ceiling goes to the next 1024 above (641,024 =
// 626 x 1024). The full rc.7 stack (several dispatchers, the wizard cards,
// the scratch-file panel and the notice previews) measures 649,169 entry
// bytes, so the entry ceiling goes to 649,216 = 634 x 1024. With the rc.7
// review fixes (literal room references in code, wizard name races) it
// measures 649,833, so it goes to 650,240 = 635 x 1024. The rc.8 E2 web-notification fixes (the message-id pairing and the
// burst's note replacement in web/js/inbox-notifications.js, watchingRoom in web/js/room-notify.js) measure 650,767, so the
// entry ceiling goes to the next 1024 above (651,264 = 636 x 1024). The rc.8 E1 web chat fixes on top take it to the next
// 1024 above the E1 measure (653,312 = 638 x 1024). The rc.8 landing of E1 on top of the compaction-loop
// change to web/js/system-events.js measures 653,330, so it goes to 654,336 = 639 x 1024.
// The rc.8 E6 web batch on master 5294116b measures 654,276 entry bytes and
// 1,384,851 across scripts (the base alone measures 653,372 and 1,383,856);
// both ceilings go to the next 1024 above the measure (entry 655,360 = 640 x 1024).

// The instance-usage page (web/js/pages/usage/, the registry and shell rows, the coins icon and the extraGroups prop) measures
// 618,062 entry bytes and 1,275,276 across scripts under go test -run TestTheBundleStaysWithinItsCeilings, so the all-scripts ceiling goes
// to 1,277,500: the margin is about 2,224 bytes, so one small web change does not fail the ceiling.
// The rc.2 delta pins on f935602e (the static-site publish, the Usage tab
// and its settings chunk, the Pros/Cons labels, the uncached_tokens_limit
// continuation, the worktree build-dir reclaim and the effort switch)
// measure 618,596 entry bytes and 1,278,447 across scripts on the
// assembled tip, so the entry ceiling stands and the all-scripts ceiling
// goes to the next 500 above.
// The rc.6 integration measures 628,161 entry bytes and 1,326,169
// across scripts (the entry ceiling moves with it): the all-scripts
// ceiling goes to the next 1 KiB above (1,327,104, from the measured
// 1,326,169). This is a ceiling-only commit: the stacked commits left
// the ceilings unchanged.
// The disk batch stacked on master 85be61d7 measures 628,390 entry
// bytes and 1,332,279 across scripts; the entry ceiling stands, and
// the all-scripts ceiling goes to the next 1024 above the measure
// (1,333,248 = 1,302 x 1024). This is a ceiling-only commit.
// The recovery and limit UI measures 1,336,421 across scripts; the
// usage-alert ID cache alone measures 1,333,695. The rc.7 assembly
// measures 1,337,548 across scripts, so the all-scripts ceiling goes to
// 1,338,368 = 1,307 x 1024. The one-popover-owner conversion measures
// 1,342,119 across scripts, so the ceiling goes to 1,342,464 = 1,311 x 1024.
// The roster lifetime work on top measures 1,345,198, so it goes to
// 1,345,536 = 1,314 x 1024. The spawn-refusal card state and agent summary
// chip on top measure 1,345,787, so it goes to 1,346,560 = 1,315 x 1024. The
// parallel room opening work on top measures 1,346,591, so it goes to
// 1,347,584 = 1,316 x 1024.
// The memory revision history view and inline notice links on top measure
// 638,919 entry bytes and 1,351,943 across scripts, so the entry ceiling
// stands and the all-scripts ceiling goes to the next 1024 above the measure
// (1,352,704 = 1,321 x 1024). The rc.7 assembly on b796c7a7 measures
// 1,353,713 across scripts, so it goes to 1,353,728 = 1,322 x 1024. The full
// rc.7 stack measures 1,378,049 across scripts, so it goes to 1,378,304 =
// 1,346 x 1024. With the rc.7 review fixes it measures 1,379,844, so it goes
// to 1,380,352 = 1,348 x 1024. The rc.8 E2 web-notification fixes on top measure 1,380,770 across scripts, so the
// all-scripts ceiling goes to the next 1024 above (1,381,376 = 1,349 x 1024). The rc.8 E1 web chat fixes on top take it
// to the next 1024 above the E1 measure (1,383,424 = 1,351 x 1024). This is a ceiling-only commit. The same landing
// measures 1,383,333 across scripts, 91 bytes under, so it goes to 1,384,448 = 1,352 x 1024 to keep one KiB of room.
// The rc.8 E6 web batch on master 5294116b measures 1,384,851 across scripts,
// 403 bytes over, so the all-scripts ceiling goes to the next 1024 above the
// measure (1,385,472 = 1,353 x 1024). This is a ceiling-only commit. The rc.8
// A2 orphaned recovery block clear control and its Clear block button in the
// Health popover measure 654,276 entry bytes and 1,385,513 across scripts on
// base master a83c665e9276, so the entry ceiling stands and the all-scripts
// ceiling goes to the next 1024 above the measure (1,386,496 = 1,354 x 1024).
// The rc.8 U2 usages card on base 5dd709b2 measures 1,387,718 across scripts
// (entry 654,646, within its ceiling), 1,222 bytes over 1,386,496, so the
// all-scripts ceiling goes to the next 1024 above the measure (1,388,544 =
// 1,356 x 1024).
// The one entity-reference registry (entity-refs.js plus its Preact leaf
// and surface wiring) measures 658,577 entry bytes and 1,389,906 across
// scripts (base measured 654,276 and 1,385,835), so both ceilings go to the
// next 1024 above the measure: entry 659,456 = 644 x 1024, all scripts
// 1,390,592 = 1,358 x 1024. The registry replaces four per-site patterns and
// their highlighter passes in the same change. With each kind one registry
// entry (pattern, resolver and renderer) and every Markdown host defaulting to
// the fill, the build measures 652,380 entry bytes and 1,392,081 across
// scripts: the entry ceiling stands and the all-scripts ceiling goes to the
// next 1024 above the measure (1,392,640 = 1,360 x 1024).
// Landed on master with the rc.8 U2 usages card underneath, the two measure
// 652,879 entry bytes and 1,394,161 across scripts, so the all-scripts ceiling
// goes to the next 1024 above the measure (1,394,688 = 1,362 x 1024).
// The rc.8 M2 model-switch kept-session fix (the shared started-line predicate
// across the three card builders, the kept_started card tests and the rebased
// docs) measures 653,454 entry bytes and 1,395,113 across scripts on base
// master 5f5a8b2bc, so the entry ceiling stands and the all-scripts ceiling
// goes to the next 1024 above the measure (1,395,712 = 1,363 x 1024).
// The rc.8 event-handler containment, per-room roster cache, M1 switch
// continuity controls, usage prelimit threshold setting and machine-scoped
// next-default preview together measure 658,477 entry bytes and 1,399,636
// across scripts, so the entry ceiling stands and the all-scripts ceiling goes
// to the next 1024 above the measure (1,399,808 = 1,367 x 1024).
// The rc.8 event-handler containment, per-room roster cache, M1 switch
// continuity controls, usage prelimit threshold setting and machine-scoped
// next-default preview together measure 658,477 entry bytes and 1,399,765
// across scripts. The G8 shorter, dismissable keep-alive cache-miss warning
// (keepAliveOf in web/js/pages/agents/model.js gaining the short warning and
// the detail tooltip, the dismissal map and its prune in
// web/js/pages/agents/agents-list.js, the one-row clip scoped to the
// collapsed card in web/css/components-app.css) on top measures 659,256
// entry bytes and 1,400,544 across scripts (+779 over the base), so the
// all-scripts ceiling goes to the next 1024 above the measure (1,400,832 =
// 1,368 x 1024) and the entry ceiling stands.
// The G9 collapsed agent card drops the raw `Process: sleeping`/`Process:
// warm` line (the warmWords ternary in web/js/pages/agents/agents-list.js:
// the collapsed card carries no warm-process line — the status dot's tooltip
// already says the warm state — and the expanded card spells it in plain
// words beside the regular Cache line; `na` and `unknown` say nothing, as
// before) measures 659,473 entry bytes and 1,400,761 across scripts on base
// master 703a0414b, which measured 659,445 and 1,400,733. The entry delta of
// 28 bytes goes to the next 64 above the measure (659,520 = 659,456 + 64) and
// the all-scripts ceiling stands.
// The sidebar's New room row under an expanded project (the NewRoomRow component in web/js/pages/sidebar/sidebar-list.js, the .new-room-row rules
// in web/css/components-extra.css and the row's test cases in scripts/test-sidebar-page.cjs) measures 660,186 entry bytes and 1,401,474 across
// scripts on base master fd3e6921c, which measured 659,473 and 1,400,761. The entry delta of 713 bytes goes to the next 64 above the measure
// (660,224 = 660,160 + 64) and the all-scripts delta of 713 bytes goes to the next 64 above the measure (1,401,536 = 1,401,472 + 64).
// The rc.8 quote reply on selected text (quote-reply.js's excerpt and
// placement rules escaping backslashes, backticks, tildes, @ and # outside
// inline code spans while keeping paired 1-2 backtick spans, markdown.js
// consuming those escapes inside bare URLs, autolinks and link destinations
// and parsing unsupported link labels as escaped prose, quote-popover.js's
// selection row, popover and quoteMessage, the toolbar's Quote action in
// message-actions.js with its refreshQuoteActions signal, Chat.quoteInto and
// quotesOff in chat.js, the popover styles in components-extra.css, the docs
// and page tests) on top of the New room row measures 665,755 entry bytes
// and 1,407,533 across scripts, +5,569 entry and +6,059 across scripts over
// that base. Both ceilings go to the next 64 above the measure: entry
// 665,792 = 665,728 + 64, all scripts 1,407,552 = 1,407,488 + 64.
// The layered compaction ceilings (the shared compaction-setting controls in
// web/js/components/compaction-setting.js, mounted in the agent runtime,
// role editor and expanded agent card, plus the setting_* labels in
// web/js/pages/agents/model.js) on top of the quote-reply tree measure 666,110
// entry bytes and 1,414,469 across scripts, +355 entry and +6,936 across
// scripts over that base. Both ceilings go to the next 64 above the measure:
// entry 666,112 = 666,048 + 64, all scripts 1,414,528 = 1,414,464 + 64.
// The read-only key guard (the document capture keydown listener in
// web/js/readonly-key-guard.js and its import in web/js/app.js, plus the
// stopped-agents/worktrees wording and locked Folder status in
// web/js/pages/project/model.js and web/js/pages/project/project-page.js) on
// top of the layered compaction tree measures 666,788 entry bytes and
// 1,415,147 across scripts, +678 entry and +678 across scripts over that
// base. Both ceilings go to the next 64 above the measure: entry 666,816 =
// 666,752 + 64, all scripts 1,415,168 = 1,415,104 + 64.
// The compaction override and defaults load-and-retry handling (the failed-load and failed-save plain
// wording, the Retry button and the locked-until-loaded fields and buttons in
// web/js/components/compaction-setting.js's CompactionOverride and
// CompactionDefaults) on top of the read-only key guard tree measures
// 666,788 entry bytes and 1,415,758 across scripts, +0 entry and +611 across
// scripts over that base. The entry ceiling stands and the all-scripts
// ceiling goes to the next 64 above the measure: 1,415,808 = 1,415,744 + 64.
const entryCeiling = 666_816
const allScriptsCeiling = 1_415_808

// bundleSizeFailure says whether a build's measured sizes are within the ceilings, and the sentence that says which one is over, by how much, and what
// was allowed. It takes the two raw byte counts and no gzip size on purpose: the gzipped size depends on the Go toolchain, so it is only logged.
func bundleSizeFailure(entry, allScripts int) string {
	var over []string
	if entry > entryCeiling {
		over = append(over, fmt.Sprintf("entry %d (ceiling %d)", entry, entryCeiling))
	}
	if allScripts > allScriptsCeiling {
		over = append(over, fmt.Sprintf("all scripts %d (ceiling %d)", allScripts, allScriptsCeiling))
	}
	if len(over) == 0 {
		return ""
	}
	return "the build is over a ceiling: " + strings.Join(over, ", ")
}

func TestTheBundleStaysWithinItsCeilings(t *testing.T) {
	t.Parallel()
	assets, err := prepareWebAssets(aimebu.Web(), true)
	if err != nil || assets.bundle == nil {
		t.Fatalf("bundle: %v", err)
	}
	total, packed := len(assets.bundle.js), len(assets.bundle.jsGzip)
	for name, chunk := range assets.bundle.chunks {
		if strings.HasSuffix(name, ".map") {
			continue
		}
		total += len(chunk.body)
		packed += len(chunk.gz)
	}
	t.Logf("entry %d bytes, all scripts %d bytes, %d gzipped (information only: the gzip size changes with the Go toolchain and is not gated)", len(assets.bundle.js), total, packed)
	if message := bundleSizeFailure(len(assets.bundle.js), total); message != "" {
		t.Error(message)
	}
}

// Sentry finds the map of a script by the debug id the script and its map share: the banner registers it in the browser, a comment and the map's
// own member carry it for the upload. Every script of the build has its own, and the map is still shifted by the banner's line.
func TestEveryBundleScriptCarriesItsDebugID(t *testing.T) {
	t.Parallel()
	assets, err := prepareWebAssets(aimebu.Web(), true)
	if err != nil || assets.bundle == nil {
		t.Fatalf("bundle: %v", err)
	}
	type pair struct{ js, smap []byte }
	pairs := map[string]pair{"app.js": {assets.bundle.js, assets.bundle.smap}}
	for name, chunk := range assets.bundle.chunks {
		if strings.HasSuffix(name, ".js") {
			pairs[name] = pair{chunk.body, assets.bundle.chunks[name+".map"].body}
		}
	}
	if len(pairs) < 3 {
		t.Fatalf("the build has %d scripts, want the entry and its chunks", len(pairs))
	}
	banner := regexp.MustCompile(`^\(globalThis\._sentryDebugIds\?\?=\{\}\)\[new Error\(\)\.stack\]="([0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-a[0-9a-f]{3}-[0-9a-f]{12})";\n`)
	seen := map[string]string{}
	for name, p := range pairs {
		found := banner.FindSubmatch(p.js)
		if found == nil {
			t.Errorf("%s does not start with the debug id banner", name)
			continue
		}
		id := string(found[1])
		if other, dup := seen[id]; dup {
			t.Errorf("%s and %s share the debug id %s", name, other, id)
		}
		seen[id] = name
		if !bytes.Contains(p.js, []byte("\n//# debugId="+id+"\n//# sourceMappingURL="+name+".map")) {
			t.Errorf("%s has no debugId comment before its source map link", name)
		}
		var parsed struct {
			DebugID  string `json:"debugId"`
			Version  int    `json:"version"`
			Mappings string `json:"mappings"`
		}
		if err := json.Unmarshal(p.smap, &parsed); err != nil || parsed.DebugID != id || parsed.Version != 3 {
			t.Errorf("%s: its map has debugId %q (want %s), version %d, %v", name, parsed.DebugID, id, parsed.Version, err)
		}
		// The banner is one line the map does not map: the first generated line has no segment, so every later line still points at its source (a script with nothing to map has no mappings at all).
		if parsed.Mappings != "" && !strings.HasPrefix(parsed.Mappings, ";") {
			t.Errorf("%s: the map does not leave the banner's line unmapped", name)
		}
		if bytes.Contains(p.js, []byte(debugIDPlaceholder)) {
			t.Errorf("%s still holds the placeholder id", name)
		}
	}
}

// The ids come from the bundled content, not from the start: bundling the same files twice (the build a release uploads, the one an install serves) makes the same
// scripts, maps and ids, and a changed source makes a different id.
func TestBundlingTwiceGivesTheSameDebugIDs(t *testing.T) {
	t.Parallel()
	raw, _, err := readWebFiles(aimebu.Web())
	if err != nil {
		t.Fatal(err)
	}
	first, err := runEsbuild(raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := runEsbuild(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.js, second.js) || !bytes.Equal(first.smap, second.smap) || len(first.chunks) != len(second.chunks) {
		t.Fatal("two builds of the same files differ")
	}
	for name, chunk := range first.chunks {
		if !bytes.Equal(chunk.body, second.chunks[name].body) {
			t.Errorf("%s differs between two builds", name)
		}
	}
	changed := map[string][]byte{}
	for name, body := range raw {
		changed[name] = body
	}
	changed["js/app.js"] = append(append([]byte(nil), raw["js/app.js"]...), []byte("\nglobalThis.__changed = 1;\n")...)
	third, err := runEsbuild(changed)
	if err != nil {
		t.Fatal(err)
	}
	id := regexp.MustCompile(`"debugId":"([^"]+)"`)
	if string(id.FindSubmatch(first.smap)[1]) == string(id.FindSubmatch(third.smap)[1]) {
		t.Error("a changed source kept the entry's debug id")
	}
	artifacts, err := BundleArtifacts(aimebu.Web())
	if err != nil || len(artifacts) < 3 || artifacts[0].DebugID == "" {
		t.Fatalf("BundleArtifacts: %d, %v", len(artifacts), err)
	}
}

func TestStampDebugID(t *testing.T) {
	t.Parallel()
	js := []byte(debugIDBanner + "\nconsole.log(1);\n//# sourceMappingURL=a.js.map\n")
	smap := []byte(`{"version":3,"mappings":";AAAA"}`)
	stamped, stampedMap, err := stampDebugID(js, smap)
	if err != nil {
		t.Fatal(err)
	}
	again, againMap, _ := stampDebugID(js, smap)
	if !bytes.Equal(stamped, again) || !bytes.Equal(stampedMap, againMap) {
		t.Error("the same files got two different debug ids")
	}
	other, _, _ := stampDebugID(js, []byte(`{"version":3,"mappings":";AAAB"}`))
	if bytes.Equal(stamped, other) {
		t.Error("a changed map kept the debug id")
	}
	var parsed map[string]any
	if err := json.Unmarshal(stampedMap, &parsed); err != nil || parsed["mappings"] != ";AAAA" || parsed["debugId"] == "" {
		t.Errorf("the stamped map: %s (%v)", stampedMap, err)
	}
	if _, _, err := stampDebugID([]byte("console.log(1);\n//# sourceMappingURL=a.js.map\n"), smap); err == nil {
		t.Error("a script without the banner was stamped")
	}
	if _, _, err := stampDebugID(js[:len(debugIDBanner)], smap); err == nil {
		t.Error("a script without a source map link was stamped")
	}
}

// The ceilings are exact boundaries on the raw byte counts: a build at one passes, one byte over fails. bundleSizeFailure has no gzip parameter, so no
// toolchain-dependent size can fail the test.
func TestTheBundleCeilingsAreExactAndReadNoGzipSize(t *testing.T) {
	if message := bundleSizeFailure(entryCeiling, allScriptsCeiling); message != "" {
		t.Errorf("a build at the ceilings is said to be over: %s", message)
	}
	if message := bundleSizeFailure(entryCeiling+1, allScriptsCeiling); !strings.Contains(message, "entry") {
		t.Errorf("one byte over the entry ceiling is not said to be over: %q", message)
	}
	if message := bundleSizeFailure(entryCeiling, allScriptsCeiling+1); !strings.Contains(message, "all scripts") {
		t.Errorf("one byte over the all-scripts ceiling is not said to be over: %q", message)
	}
}
