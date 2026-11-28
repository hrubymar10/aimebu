package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

func TestHandledHTTP500LogsAndReportsTheScrubbedErrorChain(t *testing.T) {
	transport := &captureTransport{}
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	root := errors.New("database token=verysecret failed")
	handler := http.NewServeMux()
	handler.HandleFunc("POST /api/rooms/{room}/agents", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, fmt.Errorf("spawn agent: %w", root))
	})
	response := httptest.NewRecorder()
	telemetry.Middleware(handler).ServeHTTP(response, httptest.NewRequest("POST", "/api/rooms/room1/agents", nil))
	if response.Code != 500 {
		t.Fatalf("status = %d", response.Code)
	}
	if text := logged.String(); !strings.Contains(text, "spawn agent:") || !strings.Contains(text, "database token=[redacted] failed") || strings.Contains(text, "verysecret") {
		t.Fatalf("server log lost cause or leaked token: %q", text)
	}
	telemetry.Current().Flush(time.Second)
	var captured, generic bool
	transport.mu.Lock()
	for _, event := range transport.events {
		if strings.HasPrefix(event.Message, "HTTP 500") {
			generic = true
		}
		for _, exception := range event.Exception {
			if strings.Contains(exception.Value, "spawn agent") && strings.Contains(exception.Value, "database token=[redacted] failed") {
				captured = true
			}
			if strings.Contains(exception.Value, "verysecret") {
				t.Errorf("Sentry leaked token: %q", exception.Value)
			}
		}
	}
	transport.mu.Unlock()
	if !captured || generic {
		t.Fatalf("underlying error captured=%t generic report=%t", captured, generic)
	}
}

func TestFailDistinguishesClientAndServerCancellation(t *testing.T) {
	transport := &captureTransport{}
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()
	handler := telemetry.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fail(w, fmt.Errorf("rooms lookup: %w", context.Canceled))
	}))
	clientCtx, cancel := context.WithCancel(context.Background())
	cancel()
	client := httptest.NewRecorder()
	handler.ServeHTTP(client, httptest.NewRequest("GET", "/api/rooms", nil).WithContext(clientCtx))
	if client.Code != 499 {
		t.Fatalf("cancelled client status = %d", client.Code)
	}
	server := httptest.NewRecorder()
	handler.ServeHTTP(server, httptest.NewRequest("GET", "/api/rooms", nil))
	if server.Code != 500 {
		t.Fatalf("server cancellation status = %d", server.Code)
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	var exceptions, generic int
	for _, event := range transport.events {
		if len(event.Exception) > 0 {
			exceptions++
		}
		if strings.HasPrefix(event.Message, "HTTP 500") {
			generic++
		}
	}
	if exceptions != 1 || generic != 0 {
		t.Fatalf("cancellation reports: exceptions=%d generic=%d", exceptions, generic)
	}
}
