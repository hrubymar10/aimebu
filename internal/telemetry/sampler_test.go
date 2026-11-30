package telemetry

import (
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
)

func TestPollingRequest(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/rooms/room_1/agents", true},
		{"GET", "/api/rooms/room_1/members", true},
		{"GET", "/api/inbox", true},
		{"GET", "/api/limit-guard", true},
		{"GET", "/api/projects/prj_1/rooms", true},
		{"POST", "/api/rooms/room_1/agents", false}, // a mutation on a polling path keeps the base rate
		{"PUT", "/api/limit-guard", false},
		{"POST", "/api/projects/prj_1/rooms", false},
		{"DELETE", "/api/inbox", false},
		{"GET", "/api/rooms/room_1/messages", false},
		{"GET", "/api/rooms/room_1/agents/agt_1/output", false},
		{"GET", "/api/rooms//agents", false},
		{"GET", "/api/inbox/item_1", false},
		{"GET", "/api/limit-guard/claude", false},
		{"GET", "/api/projects/prj_1/members", false},
		{"GET", "/api/no/such/secret-thing", false}, // unknown: thinned when it ends, see thinnedGET
		{"GET", "/api/", false},
		{"GET", "/", false},
		{"GET", "/inbox", false},
	} {
		if got := pollingRequest(c.method, c.path); got != c.want {
			t.Errorf("pollingRequest(%s %s) = %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

func traceIDAt(share float64) oteltrace.TraceID { // a trace id whose ratio-sampler value is `share` of the range (the sampler reads the low 8 bytes shifted right by one)
	var id oteltrace.TraceID
	binary.BigEndian.PutUint64(id[8:], uint64(share*float64(math.MaxUint64)))
	return id
}

func TestThinnedGET(t *testing.T) {
	for _, c := range []struct {
		method, path, route string
		want                bool
	}{
		{"GET", "/api/no/such/secret-thing", "GET /", true},    // the catch-all answering an unknown API path
		{"GET", "/", "GET /", false},                           // the page
		{"GET", "/setup", "GET /", false},                      // the first-run page
		{"GET", "/api/messages/referenced/12", "", false},      // dispatched ahead of the mux: a real route, base rate
		{"GET", "/api/inbox", "GET /api/inbox", false},         // a real route
		{"POST", "/api/no/such/secret-thing", "POST /", false}, // not a GET
		{"GET", "/js/app.js", "GET /", false},                  // not traced at all, never an API path
	} {
		if got := thinnedGET(c.method, c.path, c.route); got != c.want {
			t.Errorf("thinnedGET(%s %s %q) = %v, want %v", c.method, c.path, c.route, got, c.want)
		}
	}
}

func decide(s sdktrace.Sampler, id oteltrace.TraceID, polling bool, parent oteltrace.SpanContext) bool {
	ctx := context.Background()
	if parent.IsValid() {
		ctx = oteltrace.ContextWithRemoteSpanContext(ctx, parent)
	}
	attrs := []attribute.KeyValue{attribute.String("http.request.method", "GET"), attribute.Bool(pollingKey, polling)}
	return s.ShouldSample(sdktrace.SamplingParameters{ParentContext: ctx, TraceID: id, Name: "x", Kind: oteltrace.SpanKindServer, Attributes: attrs}).Decision == sdktrace.RecordAndSample
}

func TestRouteSamplerRates(t *testing.T) {
	s := sdktrace.ParentBased(newRouteSampler(0.1))
	// share 0.05 is inside the base rate (0.1) but outside the polling rate (0.01); 0.005 is inside both; 0.5 is inside neither.
	for _, c := range []struct {
		share            float64
		polling, sampled bool
	}{
		{0.05, false, true}, {0.05, true, false}, {0.005, true, true}, {0.005, false, true}, {0.5, false, false}, {0.5, true, false},
	} {
		if got := decide(s, traceIDAt(c.share), c.polling, oteltrace.SpanContext{}); got != c.sampled {
			t.Errorf("share %v polling %v: sampled = %v, want %v", c.share, c.polling, got, c.sampled)
		}
	}
	// A base rate below the polling rate is never raised to it.
	low := sdktrace.ParentBased(newRouteSampler(0.001))
	if decide(low, traceIDAt(0.005), true, oteltrace.SpanContext{}) {
		t.Error("polling rate was raised above the base rate")
	}
}

func TestRouteSamplerHonoursParent(t *testing.T) {
	s := sdktrace.ParentBased(newRouteSampler(0.1))
	parent := func(flags oteltrace.TraceFlags) oteltrace.SpanContext {
		return oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: traceIDAt(0.5), SpanID: oteltrace.SpanID{1}, TraceFlags: flags, Remote: true})
	}
	if !decide(s, traceIDAt(0.5), true, parent(oteltrace.FlagsSampled)) {
		t.Error("a sampled parent must be honoured, polling or not")
	}
	if decide(s, traceIDAt(0.005), false, parent(0)) {
		t.Error("an unsampled parent must be honoured")
	}
}

func TestPollingTransactionsAreThinnedButErrorsAreSent(t *testing.T) {
	_, transport := startTest(t) // base rate 1: only the polling rate thins
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/inbox", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	mux.HandleFunc("POST /api/inbox/{id}/answer", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }) // the app's catch-all
	handler := Middleware(mux)
	const n = 300
	for i := 0; i < n; i++ {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/inbox", nil))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/inbox/i/answer", nil))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/no/such", nil))
	}
	Current().Flush(time.Second)
	counts := map[string]int{}
	errors := 0
	for _, event := range transport.sent() {
		if event.Type == "transaction" {
			counts[event.Transaction]++
		} else {
			errors++
		}
	}
	if counts["POST /api/inbox/{id}/answer"] != n {
		t.Errorf("a mutation keeps the base rate: %d of %d", counts["POST /api/inbox/{id}/answer"], n)
	}
	if counts["GET /api/inbox"] > n/10 || counts["GET /"] > n/10 {
		t.Errorf("polling reads are thinned: %v", counts)
	}
	if errors != n {
		t.Errorf("every 5xx is reported whatever the trace decision: %d of %d", errors, n)
	}
}
