package telemetry

import (
	"strings"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// PollingTracesSampleRate is the share of high-frequency polling reads (see pollingRequest) that is traced: a hundredth. The web UI reads the room's
// agents and members, the inbox, the limit guard and a project's rooms again after every agent event and on a timer; together they were most of the
// transactions Sentry received (and each carries up to MaxDBSpans database spans), and one sampled poll says as much as the next. A rate above the
// configured TracesSampleRate is lowered to it, never raised. The decision is made when the request starts, from its method and path, whatever its duration: a slow polling read is sampled at the polling rate too. Mutations and every other route keep TracesSampleRate.
const PollingTracesSampleRate float64 = 0.01

// pollingKey is the span attribute the middleware sets at the start of a request, because the route pattern is only known once the mux has matched
// it, after the sampling decision. It carries a yes/no, never the path.
const pollingKey = "aimebu.poll"

// pollingRequest says whether a request is one of the polling reads, by method and path (the path is only read here, never recorded). Anything
// else, and every method but GET, is not.
func pollingRequest(method, path string) bool {
	if method != "GET" || !strings.HasPrefix(path, "/api/") {
		return false
	}
	parts := strings.Split(path[len("/api/"):], "/")
	switch len(parts) {
	case 1:
		return parts[0] == "inbox" || parts[0] == "limit-guard"
	case 3:
		if parts[1] == "" {
			return false
		}
		return parts[0] == "rooms" && (parts[2] == "agents" || parts[2] == "members") || parts[0] == "projects" && parts[2] == "rooms"
	}
	return false
}

// PollingRate is the effective polling rate for a configured base rate: PollingTracesSampleRate, but never above the base rate.
func PollingRate(base float64) float64 { return min(base, PollingTracesSampleRate) }

// routeSampler samples a trace root by what it is: a polling read at PollingRate(base), anything else at base. Both are trace-id ratio samplers, so
// the polling traces are a subset of what the base rate would have kept. It is wrapped in sdktrace.ParentBased by the caller, so a parent's
// decision (a distributed trace) is honoured before this is asked. Error events do not go through a sampler at all: they are captured by the hub.
type routeSampler struct{ base, poll sdktrace.Sampler }

func newRouteSampler(base float64) sdktrace.Sampler {
	return routeSampler{base: sdktrace.TraceIDRatioBased(base), poll: sdktrace.TraceIDRatioBased(PollingRate(base))}
}

func (s routeSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	for _, attr := range p.Attributes {
		if attr.Key == attribute.Key(pollingKey) && attr.Value.AsBool() {
			return s.poll.ShouldSample(p)
		}
	}
	return s.base.ShouldSample(p)
}

func (s routeSampler) Description() string { return "aimebu route sampler" }

// thinKey is the span attribute the middleware sets when a request ends and turns out to be junk traffic (see thinnedGET); it carries a yes/no.
const thinKey = "aimebu.thin"

// thinnedGET says whether a finished request is a GET of an unknown API path: the app's catch-all route ("GET /") answers it with a 404, so its route is
// "GET /" although the path is under /api/. Such a request cannot be told from a page at the start, so it was sampled at the base rate; it is thinned
// when it ends (see keepThinned). The pages themselves ("GET /" with a path outside /api/) and every real route keep the base rate, and so does a
// request no route name was found for (route ""): the referenced-message read is dispatched ahead of the mux and is a real route.
func thinnedGET(method, path, route string) bool {
	return method == "GET" && strings.HasPrefix(path, "/api/") && route == "GET /"
}

// keepThinned says whether a thinned request is kept: by the same trace-id ratio at the polling rate, so what stays is a subset of what was sampled.
func keepThinned(base float64, traceID oteltrace.TraceID) bool {
	return sdktrace.TraceIDRatioBased(PollingRate(base)).ShouldSample(sdktrace.SamplingParameters{TraceID: traceID}).Decision == sdktrace.RecordAndSample
}
