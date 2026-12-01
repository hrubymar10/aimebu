package codex

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The person's own config.toml may carry an [otel] table, and its telemetry must
// reach their collector from every kind of turn aimebu runs. The kinds differ in
// what reads that table:
//
//   - native turns (cold exec and warm app-server alike) run with a private
//     CODEX_HOME whose config.toml aimebu writes, so the person's [otel] never
//     applies on its own: the table is copied into that private config
//     (otelFragment, prepareRuntime).
//   - a cold Docker turn runs `codex exec --ignore-user-config`
//     (internal/adapter/codex/codex.go). A header value would
//     sit in the process list there, so header values travel in the per-signal
//     variables otelSignalHeaders names (OTEL_EXPORTER_OTLP_TRACES_HEADERS and
//     _METRICS_HEADERS, verified against the installed Codex) through the
//     launcher's environment-forwarding list, the way the agent key travels.
//     A table the overrides cannot reproduce whole is carried not at all (see
//     otelValidate).
//   - a warm Docker app-server reads the container's mounted config.toml, so the
//     table applies as written; only a loopback endpoint has to be rewritten,
//     because the container's loopback is not the host's (otelWarmDockerArgs).
//
// Codex 0.172 exports on a batch timer (~10 s) and flushes at a clean shutdown,
// and its exported logs and spans carry conversation.id and turn.id attributes,
// so different turns stay distinguishable (verified against the installed binary
// on a loopback OTLP sink; see the live tests in otel_live_test.go).

// readOtelTable returns the [otel] table of a config.toml. A missing table, a
// value that is not a table, or a file that is not valid TOML gives nil: the
// callers treat that as "no host telemetry to carry", which is what a turn
// without this file does too.
func readOtelTable(path string) map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		log.Printf("codex: the [otel] table of %s is not carried: %v", path, err)
		return nil
	}
	table, ok := doc["otel"].(map[string]any)
	if !ok {
		if _, present := doc["otel"]; present {
			log.Printf("codex: the [otel] table of %s is not carried: it is not a table", path)
		}
		return nil
	}
	return table
}

// otelTOMLFragment writes a table back out as the TOML text of [otel], for a
// private config.toml. A table that cannot be written gives an error and nothing.
func otelTOMLFragment(table map[string]any) (string, error) {
	if len(table) == 0 {
		return "", nil
	}
	out, err := toml.Marshal(map[string]any{"otel": table})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// otelSignalHeaders are the per-signal header variables of the OpenTelemetry
// exporter convention, which the installed Codex reads (verified: a value set
// on OTEL_EXPORTER_OTLP_TRACES_HEADERS reaches only the trace exporter's
// requests, _METRICS_HEADERS only the metrics exporter's). Per signal, because
// two exporters usually point at two collectors: a merged variable would hand
// one exporter's credentials to the other's collector. The legacy `exporter`
// field has no signal of its own, so a headers table under it is refused.
var otelSignalHeaders = map[string]string{"trace_exporter": "OTEL_EXPORTER_OTLP_TRACES_HEADERS", "metrics_exporter": "OTEL_EXPORTER_OTLP_METRICS_HEADERS"}

// otelDockerArgs writes a host [otel] table as -c overrides a container can be
// given with --ignore-user-config, one "-c", value pair per override. Header
// values never go through the argument list (ps shows those to every local
// user); they travel in the per-signal header variables otelSignalHeaders
// names, one entry per exporter that has headers. A key whose path segment
// cannot be given on a command line (see bareKey) is an error, and so is a
// value the installed Codex would refuse: unlike a config.toml, which Codex
// reads with a warning and defaults, an invalid -c value kills the process at
// startup (verified against the installed binary), so a malformed host table
// is carried not at all rather than breaking every cold Docker turn.
func otelDockerArgs(table map[string]any) (args []string, headersEnv map[string]string, err error) {
	if err := otelValidate(table, "otel"); err != nil {
		return nil, nil, err
	}
	args, headers, err := otelLeaves(table, "otel", "", nil)
	if err != nil {
		return nil, nil, err
	}
	headersEnv = map[string]string{}
	for signal, variable := range otelSignalHeaders {
		if value := otelHeadersEnv(headers[signal]); value != "" {
			headersEnv[variable] = value
		}
	}
	return args, headersEnv, nil
}

// otelDockerCodexArgs is the single assembly of the otel overrides a cold
// Docker launch and the live tests share: each override rides in its own
// "-c", value pair, the way every neighbour of this table in the launch
// arguments is given.
func otelDockerCodexArgs(table map[string]any) (args []string, headersEnv map[string]string, err error) {
	overrides, headersEnv, err := otelDockerArgs(table)
	if err != nil {
		return nil, nil, err
	}
	for _, override := range overrides {
		args = append(args, "-c", override)
	}
	return args, headersEnv, nil
}

// otelExporterVariants are the values of the installed Codex's exporter fields
// (trace_exporter, metrics_exporter, and the legacy exporter), verified
// against the binary's own error message.
var otelExporterVariants = map[string]bool{"none": true, "statsig": true, "otlp-http": true, "otlp-grpc": true}

// otelProtocols are the values of an otlp exporter's protocol field.
var otelProtocols = map[string]bool{"binary": true, "json": true}

// otelValidate checks the shapes the -c path cannot carry safely: an exporter
// scalar outside the known variants, an exporter table with an unknown variant
// or an otlp-http entry without a string endpoint and protocol, or a header
// entry that is not a string. Unknown keys pass: Codex ignores them, in an
// override as in a file (verified).
func otelValidate(table map[string]any, prefix string) error {
	names := make([]string, 0, len(table))
	for name := range table {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		path := prefix + "." + name
		switch name {
		case "trace_exporter", "metrics_exporter", "exporter":
			if err := otelValidateExporter(table[name], path); err != nil {
				return err
			}
		default:
			if sub, ok := table[name].(map[string]any); ok {
				if err := otelValidate(sub, path); err != nil {
					return err
				}
			} else if name == "headers" {
				// A scalar headers value would reach the argument list through
				// the generic leaf path below (F004/MUST FIX 2): refused here,
				// so the whole table is carried not at all.
				return fmt.Errorf("otel %s is not a table", path)
			}
		}
	}
	return nil
}

func otelValidateExporter(value any, path string) error {
	switch v := value.(type) {
	case string:
		if !otelExporterVariants[v] {
			return fmt.Errorf("otel %s has an unknown exporter variant %q", path, v)
		}
		return nil
	case map[string]any:
		names := make([]string, 0, len(v))
		for name := range v {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if !otelExporterVariants[name] {
				return fmt.Errorf("otel %s has an unknown exporter variant %q", path, name)
			}
			entry, ok := v[name].(map[string]any)
			if !ok {
				if v[name] == nil {
					continue
				}
				return fmt.Errorf("otel %s.%s is not a table", path, name)
			}
			if name == "otlp-http" {
				endpoint, ok := entry["endpoint"].(string)
				if !ok || endpoint == "" {
					return fmt.Errorf("otel %s.otlp-http has no endpoint", path)
				}
				protocol, ok := entry["protocol"].(string)
				if !ok || !otelProtocols[protocol] {
					return fmt.Errorf("otel %s.otlp-http has no known protocol", path)
				}
			}
			if raw, present := entry["headers"]; present {
				headers, ok := raw.(map[string]any)
				if !ok {
					return fmt.Errorf("otel %s.%s.headers is not a table", path, name)
				}
				for header, item := range headers {
					value, ok := item.(string)
					if !ok {
						return fmt.Errorf("otel %s.%s.headers.%s is not a string", path, name, header)
					}
					// The header variables are name=value, comma-separated
					// lists: a comma in a value would split it into another
					// entry, so such a table is not carried (F004).
					if strings.Contains(value, ",") {
						return fmt.Errorf("otel %s.%s.headers.%s contains a comma", path, name, header)
					}
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("otel %s is not an exporter value", path)
	}
}

// otelWarmDockerArgs rewrites the loopback endpoints of a host [otel] table for
// a process inside a container: the container's loopback is not the host's, the
// way an MCP server address is rewritten for a container (agentHTTPMCP). The
// rest of the table applies from the mounted config.toml itself, and headers
// stay in that file, so nothing but the endpoints is overridden.
func otelWarmDockerArgs(table map[string]any) (args []string, err error) {
	return otelEndpointRewrites(table, "otel", nil)
}

// otelHeadersEnv writes a headers table as the value of one per-signal header
// variable of the OpenTelemetry exporter convention (name=value,
// comma-separated), which the installed Codex reads. A value with a comma is
// refused upstream, so no value can split into another entry.
func otelHeadersEnv(headers map[string]any) string {
	if len(headers) == 0 {
		return ""
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	pairs := make([]string, 0, len(names))
	for _, name := range names {
		value, ok := headers[name].(string)
		if !ok {
			continue
		}
		pairs = append(pairs, name+"="+value)
	}
	return strings.Join(pairs, ",")
}

// otelLeaves flattens a table into dotted overrides, one per value, and
// collects the headers tables it meets on the way, per exporter field, so each
// signal's headers reach only that signal's collector. An endpoint value whose
// host is loopback is rewritten to the address a container reaches the host on.
func otelLeaves(table map[string]any, prefix string, signal string, headers map[string]map[string]any) ([]string, map[string]map[string]any, error) {
	if headers == nil {
		headers = map[string]map[string]any{}
	}
	names := make([]string, 0, len(table))
	for name := range table {
		names = append(names, name)
	}
	sort.Strings(names)
	args := make([]string, 0, len(names))
	for _, name := range names {
		if !bareKey.MatchString(name) {
			return nil, nil, fmt.Errorf("otel key %q cannot be given on a command line", prefix+"."+name)
		}
		path := prefix + "." + name
		switch value := table[name].(type) {
		case map[string]any:
			if name == "headers" {
				if signal == "" {
					return nil, nil, fmt.Errorf("otel %s has headers but no signal to give them to", path)
				}
				signalHeaders := headers[signal]
				if signalHeaders == nil {
					signalHeaders = map[string]any{}
				}
				for header, item := range value {
					text, ok := item.(string)
					if !ok {
						return nil, nil, fmt.Errorf("otel %s.%s is not a string", path, header)
					}
					signalHeaders[header] = text
				}
				headers[signal] = signalHeaders
				continue
			}
			child := signal
			if _, isExporter := otelSignalHeaders[name]; isExporter {
				child = name
			}
			before := len(args)
			sub, _, err := otelLeaves(value, path, child, headers)
			if err != nil {
				return nil, nil, err
			}
			args = append(args, sub...)
			if len(args) == before {
				// An empty variant table selects the variant itself: without
				// the override the field would stay unset, because the host
				// config this table came from is not read at all.
				args = append(args, path+"={}")
			}
		default:
			if name == "headers" {
				return nil, nil, fmt.Errorf("otel %s is not a table", path)
			}
			if name == "endpoint" {
				if raw, isString := value.(string); isString {
					value = otelVisibleEndpoint(raw)
				}
			}
			encoded, ok := otelTOMLValue(value)
			if !ok {
				return nil, nil, fmt.Errorf("otel key %q has a value the override cannot carry", path)
			}
			args = append(args, path+"="+encoded)
		}
	}
	return args, headers, nil
}

// otelEndpointRewrites overrides only the loopback endpoints of a table.
func otelEndpointRewrites(table map[string]any, prefix string, args []string) ([]string, error) {
	names := make([]string, 0, len(table))
	for name := range table {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !bareKey.MatchString(name) {
			return nil, fmt.Errorf("otel key %q cannot be given on a command line", prefix+"."+name)
		}
		path := prefix + "." + name
		switch value := table[name].(type) {
		case map[string]any:
			if name == "headers" {
				// The mounted config.toml carries the headers as written; an
				// endpoint under them must never become a warm argument,
				// where a header value could be a credential (MUST FIX 2).
				continue
			}
			var err error
			if args, err = otelEndpointRewrites(value, path, args); err != nil {
				return nil, err
			}
		case string:
			if name != "endpoint" {
				continue
			}
			rewritten := otelVisibleEndpoint(value)
			if rewritten == value {
				continue
			}
			args = append(args, path+"="+strconv.Quote(rewritten))
		}
	}
	return args, nil
}

// otelVisibleEndpoint rewrites a loopback endpoint to the one a container
// reaches this host on, the way the MCP server address is rewritten for a
// container (internal/adapter/docker.go, agentHTTPMCP): 127.0.0.1, localhost
// and ::1 become host.docker.internal, port and path kept. Any other address
// is returned unchanged.
func otelVisibleEndpoint(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return endpoint
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
	default:
		return endpoint
	}
	port := u.Port()
	u.Host = "host.docker.internal"
	if port != "" {
		u.Host += ":" + port
	}
	return u.String()
}

// otelTOMLValue writes a scalar as the value half of a -c assignment, in the
// TOML the Codex -c parser reads (the same spelling plainServer uses for a
// server's url).
func otelTOMLValue(value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "{}", true // TOML reads an empty [a.b] header as a nil table
	case string:
		return strconv.Quote(v), true
	case bool:
		return strconv.FormatBool(v), true
	case int64:
		return fmt.Sprintf("%d", v), true
	case int:
		return strconv.Itoa(v), true
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64), true
	default:
		return "", false
	}
}

// otelForTurn reads the host [otel] table of one turn. ok is false when there
// is nothing to carry: no table, or a value that is not a table (a warm turn is
// refused before this point in that case, see warmDockerConfig). A Docker turn
// reads only the home its launcher reported: falling back to the server's own
// Codex home would carry a stranger's telemetry settings.
func (a *Adapter) otelForTurn(spec adapter.TurnSpec) (table map[string]any, ok bool) {
	var path string
	if a.variant() == "docker" {
		if spec.LauncherCodexHome == "" {
			return nil, false
		}
		path = filepath.Join(spec.LauncherCodexHome, "config.toml")
	} else {
		if a.AuthPath == "" {
			return nil, false
		}
		path = filepath.Join(filepath.Dir(a.AuthPath), "config.toml")
	}
	table = readOtelTable(path)
	return table, table != nil
}

// otelNativeFragment writes the host [otel] table as the TOML text a private
// config.toml carries (native turns, cold and warm alike). An empty string
// means there is nothing to carry.
func (a *Adapter) otelNativeFragment(spec adapter.TurnSpec) string {
	table, ok := a.otelForTurn(spec)
	if !ok {
		return ""
	}
	fragment, err := otelTOMLFragment(table)
	if err != nil {
		log.Printf("codex: the [otel] table of the host config is not carried: %v", err)
		return ""
	}
	return strings.TrimSuffix(fragment, "\n")
}
