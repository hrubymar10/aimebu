package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// The page's ~240 ES modules are one bundle. Fetched as modules they are 240 requests, and over HTTP/1.1 (the usual way a dev server or a LAN
// install is reached) a cold load cost about five seconds at 100 ms of latency, nearly all of it round trips. The server bundles the embedded
// sources itself, when it starts, with esbuild used as a library: there is no build step, no generated file to commit or embed, no node, and
// `make dev` (which rebuilds the binary when a web file changes) gets a new bundle with it. The result is kept in memory and served minified with
// an external source map; the modules stay served as they were, which is what AIMEBU_WEB_BUNDLE=off serves the page from (for debugging, and for
// the tests that reach into the app's own module instances).

// webBundleEnv turns the bundle off: "off", "0", "false" or "no" serve the page from its modules.
const webBundleEnv = "AIMEBU_WEB_BUNDLE"

// webBundleEnabled says whether the page is served from the bundle (it is, unless the environment says otherwise).
func webBundleEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(webBundleEnv))) {
	case "off", "0", "false", "no":
		return false
	}
	return true
}

// bundleEntry is the module the page starts from; the bundle is served at bundleURL, with its map beside it.
const (
	bundleEntry = "js/app.js"
	bundleURL   = "bundle/app.js"
)

// webBundle is the bundle and what is served with it.
type webBundle struct {
	js     []byte
	jsGzip []byte
	smap   []byte
	// chunks are the lazily loaded parts (code splitting): the files a dynamic import() of the entry asks for, by file name ("settings-AB12.js", "settings-AB12.js.map").
	// Their names carry a hash of their content, so they are served as cached for good under any query.
	chunks map[string]bundleChunk
	// shared are the chunks the entry (and the others) import statically: code the entry and a lazy chunk both need is moved out of the entry into
	// one of them, so the page hints them to start their fetch with the entry's rather than after it has been parsed.
	shared []string
}

// bundleChunk is one lazily loaded file: a chunk's script (packed too) or its source map.
type bundleChunk struct {
	body []byte
	gz   []byte // nil for a map
}

// bundleCache keeps a bundle for the sources it was made from: every Server of a process (a test makes hundreds) shares the one build.
var bundleCache sync.Map // sources digest -> *bundleOnce

type bundleOnce struct {
	once   sync.Once
	bundle webBundle
	err    error
}

// buildWebBundle bundles the page's modules (cached by their content, so a process does it once).
func buildWebBundle(raw map[string][]byte) (webBundle, error) {
	digest := sha256.New()
	names := make([]string, 0, len(raw))
	for name := range raw {
		if strings.HasPrefix(name, "js/") || strings.HasPrefix(name, "vendor/preact/") || name == "index.html" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		digest.Write([]byte(name))
		digest.Write(raw[name])
	}
	key := fmt.Sprintf("%x", digest.Sum(nil))
	entry, _ := bundleCache.LoadOrStore(key, &bundleOnce{})
	built := entry.(*bundleOnce)
	built.once.Do(func() { built.bundle, built.err = runEsbuild(raw) })
	return built.bundle, built.err
}

// reportBundleFailure says that the bundle could not be made and the page is served from its modules instead. It is loud on purpose: the app works,
// but its first load is slow again, and someone has to look. It is reported to Sentry too when telemetry is on.
// Each distinct failure is said once per process: the handler can be built more than once in a process (a restart of the web handler, a test), and each build would otherwise log and report
// the same failure again (a Sentry event per build).
var bundleFailuresSaid sync.Map // error text -> struct{}

func reportBundleFailure(err error) {
	if _, said := bundleFailuresSaid.LoadOrStore(err.Error(), struct{}{}); !said {
		announceBundleFailure(err)
	}
}

func announceBundleFailure(err error) {
	log.Printf("WARNING: the web UI bundle could not be built, so the page is served from its separate modules (slow to load): %v", err)
	if t := telemetry.Current(); t != nil {
		t.CaptureError(context.Background(), fmt.Errorf("web bundle: %w", err))
	}
}

// importMapAliases reads the page's import map (the one source of what "preact" and the others mean), so the bundle resolves a bare specifier as the page
// would, to the same vendored file.
func importMapAliases(index []byte) (map[string]string, error) {
	block := importMap.Find(index)
	if block == nil {
		return nil, fmt.Errorf("index.html has no import map")
	}
	body := block[bytes.IndexByte(block, '>')+1 : bytes.LastIndex(block, []byte("</script>"))]
	var parsed struct {
		Imports map[string]string `json:"imports"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("index.html import map: %w", err)
	}
	return parsed.Imports, nil
}

// runEsbuild bundles the embedded sources entirely in memory: the files are read from raw (a plugin answers esbuild's file system questions), nothing
// is written, and nothing outside the embedded web directory can be read.
func runEsbuild(raw map[string][]byte) (webBundle, error) {
	aliases, err := importMapAliases(raw["index.html"])
	if err != nil {
		return webBundle{}, err
	}
	memory := api.Plugin{Name: "embedded-web", Setup: func(build api.PluginBuild) {
		// Everything is a path inside the embedded web directory ("/js/app.js" and "js/app.js" are the same file); a bare specifier is the import map's.
		build.OnResolve(api.OnResolveOptions{Filter: `.*`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			spec := args.Path
			if mapped, ok := aliases[spec]; ok {
				spec = mapped
			}
			switch {
			case strings.HasPrefix(spec, "/vendor/") && !strings.HasPrefix(spec, "/vendor/preact/"):
				// A file the page fetches itself when it needs it (the editor, the highlighter): left as the URL it is.
				return api.OnResolveResult{Path: spec, External: true}, nil
			case strings.HasPrefix(spec, "/"):
				return resolveEmbedded(raw, strings.TrimPrefix(spec, "/"), spec)
			case args.Kind == api.ResolveEntryPoint:
				return resolveEmbedded(raw, strings.TrimPrefix(spec, "/"), spec)
			case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
				dir := ""
				if args.Namespace == embeddedNamespace {
					dir = path.Dir(args.Importer)
				}
				return resolveEmbedded(raw, path.Join(dir, spec), spec)
			}
			return api.OnResolveResult{}, fmt.Errorf("the page imports %q, which is neither a file of the app nor in its import map", args.Path)
		})
		build.OnLoad(api.OnLoadOptions{Filter: `.*`, Namespace: embeddedNamespace}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			contents := string(raw[args.Path])
			return api.OnLoadResult{Contents: &contents, Loader: api.LoaderJS, ResolveDir: "/"}, nil
		})
	}}
	result := api.Build(api.BuildOptions{
		EntryPoints:       []string{bundleEntry},
		Bundle:            true,
		Format:            api.FormatESModule,
		Target:            api.ES2022,
		MinifyWhitespace:  true,
		MinifyIdentifiers: true,
		MinifySyntax:      true,
		// Function and class names are kept: a stack frame in an error report names the function, so a report is readable even where its map was not
		// uploaded. When it was, the debug id every file carries (see stampDebugID) is what ties a frame to the map that symbolicates it.
		KeepNames: true,
		Sourcemap: api.SourceMapLinked,
		// Every script starts with the snippet that registers its debug id. esbuild writes it before the code and moves the map's mappings for the line it adds,
		// so frames still point at the right source; stampDebugID then swaps the placeholder for the file's own id.
		Banner: map[string]string{"js": debugIDBanner},
		// Splitting puts what only a lazily imported module needs (Settings, the wizards, ...) in chunks the page fetches when it opens them.
		Splitting:  true,
		Outdir:     "/bundle",
		EntryNames: "app",
		ChunkNames: "[name]-[hash]",
		Write:      false,
		Plugins:    []api.Plugin{memory},
		LogLevel:   api.LogLevelSilent,
		// The legal comments of the vendored libraries stay in the file (their licenses ask for it).
		LegalComments: api.LegalCommentsEndOfFile,
	})
	for _, message := range result.Errors {
		return webBundle{}, fmt.Errorf("bundling the web modules: %s%s", message.Text, locationOf(message))
	}
	bundle := webBundle{chunks: map[string]bundleChunk{}}
	files := map[string][]byte{}
	for _, out := range result.OutputFiles {
		files[path.Base(out.Path)] = append([]byte(nil), out.Contents...)
	}
	for name, contents := range files {
		if mapBody, ok := files[name+".map"]; ok && strings.HasSuffix(name, ".js") {
			stamped, stampedMap, err := stampDebugID(contents, mapBody)
			if err != nil {
				return webBundle{}, fmt.Errorf("%s: %w", name, err)
			}
			files[name], files[name+".map"] = stamped, stampedMap
		}
	}
	for name, contents := range files {
		switch {
		case name == "app.js.map":
			bundle.smap = contents
		case name == "app.js":
			bundle.js = contents
		case strings.HasSuffix(name, ".map"):
			bundle.chunks[name] = bundleChunk{body: contents}
		case strings.HasSuffix(name, ".js"):
			packed, err := gzipBytes(contents)
			if err != nil {
				return webBundle{}, err
			}
			bundle.chunks[name] = bundleChunk{body: contents, gz: packed}
		}
	}
	for _, found := range staticChunkImport.FindAllSubmatch(bundle.js, -1) {
		if _, ok := bundle.chunks[string(found[1])]; ok {
			bundle.shared = append(bundle.shared, string(found[1]))
		}
	}
	sort.Strings(bundle.shared)
	if len(bundle.js) == 0 {
		return webBundle{}, fmt.Errorf("bundling the web modules produced no output")
	}
	if bundle.jsGzip, err = gzipBytes(bundle.js); err != nil {
		return webBundle{}, err
	}
	return bundle, nil
}

// debugIDBanner is the first line of every script of the bundle: it records the file's debug id under the stack it was evaluated from, which is where the
// Sentry browser SDK looks (`_sentryDebugIds`) to name the map of a frame's file in the event. It does what the snippet Sentry's own tooling injects does, in fewer bytes (every script carries it, and the size ceilings count them). The all-zero
// id is a placeholder of the id's own length, replaced once the file is known (stampDebugID).
const (
	debugIDPlaceholder = "00000000-0000-0000-0000-000000000000"
	debugIDBanner      = `(globalThis._sentryDebugIds??={})[new Error().stack]="` + debugIDPlaceholder + `";`
)

// stampDebugID gives a script and its map one debug id, so that Sentry can find the map of a file an error came from by that id (the url of the file is
// no help: the page is served from the person's own host, which Sentry cannot reach). The id is made from the two files, so the same sources always get
// the same id and a changed file gets a new one. It is written in the banner (where the browser reports it), in a `//# debugId=` comment before the
// source map's link and in the map's `debugId` member (where Sentry reads it); the comment goes after the last mapped line, so no mapping moves.
func stampDebugID(js, smap []byte) ([]byte, []byte, error) {
	sum := sha256.Sum256(append(append([]byte(nil), js...), smap...))
	raw := hex.EncodeToString(sum[:16])
	id := raw[:8] + "-" + raw[8:12] + "-4" + raw[13:16] + "-a" + raw[17:20] + "-" + raw[20:32]
	if bytes.Count(js, []byte(debugIDPlaceholder)) != 1 {
		return nil, nil, fmt.Errorf("the debug id banner is missing or not alone")
	}
	link := bytes.LastIndex(js, []byte("\n//# sourceMappingURL="))
	if link < 0 || len(smap) == 0 || smap[0] != '{' {
		return nil, nil, fmt.Errorf("no source map link to put the debug id before")
	}
	stamped := bytes.Replace(js, []byte(debugIDPlaceholder), []byte(id), 1)
	link = bytes.LastIndex(stamped, []byte("\n//# sourceMappingURL="))
	stamped = append(stamped[:link:link], append([]byte("\n//# debugId="+id), stamped[link:]...)...)
	return stamped, append([]byte(`{"debugId":"`+id+`",`), smap[1:]...), nil
}

// BundleArtifact is one script of the web bundle with its source map and the debug id the two share (name is the file name under /bundle/).
type BundleArtifact struct {
	Name    string
	DebugID string
	Script  []byte
	Map     []byte
}

// BundleArtifacts builds the bundle of the given web files as the server does when it starts and returns every script with its map, sorted by name.
// scripts/uploadsourcemaps sends them to Sentry at a release; the bundle is the one any install of the same sources serves (the build is
// deterministic, and so are the debug ids).
func BundleArtifacts(files fs.FS) ([]BundleArtifact, error) {
	assets, err := prepareWebAssets(files, true)
	if err != nil {
		return nil, err
	}
	if assets.bundle == nil {
		return nil, fmt.Errorf("the web bundle was not built")
	}
	out := []BundleArtifact{{Name: "app.js", Script: assets.bundle.js, Map: assets.bundle.smap}}
	for name, chunk := range assets.bundle.chunks {
		if strings.HasSuffix(name, ".js") {
			out = append(out, BundleArtifact{Name: name, Script: chunk.body, Map: assets.bundle.chunks[name+".map"].body})
		}
	}
	for index := range out {
		var parsed struct {
			DebugID string `json:"debugId"`
		}
		if err := json.Unmarshal(out[index].Map, &parsed); err != nil || parsed.DebugID == "" {
			return nil, fmt.Errorf("the map of %s has no debug id (%v)", out[index].Name, err)
		}
		out[index].DebugID = parsed.DebugID
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// embeddedNamespace is the esbuild namespace of the embedded files.
const embeddedNamespace = "embedded"

func resolveEmbedded(raw map[string][]byte, name, spec string) (api.OnResolveResult, error) {
	name = path.Clean(name)
	if _, ok := raw[name]; !ok {
		return api.OnResolveResult{}, fmt.Errorf("%q is not a file of the app", spec)
	}
	// The path is the file's name in the embedded directory; esbuild writes the namespace in front of it in a source map ("embedded:js/app.js").
	return api.OnResolveResult{Path: name, Namespace: embeddedNamespace}, nil
}

func locationOf(message api.Message) string {
	if message.Location == nil {
		return ""
	}
	return fmt.Sprintf(" (%s:%d)", strings.TrimPrefix(message.Location.File, embeddedNamespace+":"), message.Location.Line)
}

// isChunk says whether name ("bundle/settings-AB12.js", or its ".map") is one of the bundle's lazily loaded files.
func (b *webBundle) isChunk(name string) bool {
	rest, ok := strings.CutPrefix(name, "bundle/")
	if !ok {
		return false
	}
	_, ok = b.chunks[rest]
	return ok
}

// staticChunkImport finds the chunks the entry imports at load (`import"./chunk.js"` or `from"./chunk.js"`, as esbuild writes them minified); a dynamic
// import() of a chunk is not one.
var staticChunkImport = regexp.MustCompile(`(?:^|[;}\s])(?:import|from)\s*"\./([A-Za-z0-9_-]+\.js)"`)
