package supervisor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func TestAttachmentPutMapsDockerPathAndConfinesIt(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "report.txt"), []byte("agent report"), 0600); err != nil {
		t.Fatal(err)
	}
	var uploads int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads++
		if r.URL.Path != "/api/agent/rooms/room_one/attachments" || r.Header.Get("Authorization") != "Bearer aak_agent" {
			t.Errorf("unexpected upload: %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
		}
		data, _ := io.ReadAll(file)
		if string(data) != "agent report" {
			t.Errorf("uploaded %q", data)
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"att_uploaded"}`))
	}))
	defer server.Close()
	launcher := protocol.LauncherRow{LauncherDefinition: protocol.LauncherDefinition{ID: "lch_docker", Containerized: true,
		PathMaps: []protocol.LauncherPathMap{{Host: checkout, Visible: "/workspace"}}}}
	c := &Client{ServerURL: server.URL, HTTPClient: server.Client(), Launchers: []protocol.LauncherRow{launcher},
		active: map[string]string{"agt_a": "turn_live"}, agentKeys: map[string]string{"agt_a": "aak_agent"}}
	c.noteActiveTurn("agt_a", activeTurn{turnID: "turn_live", mode: adapter.ModeNormal, checkout: checkout, launcherID: launcher.ID})
	frame := protocol.Frame{V: protocol.Version, Type: protocol.AttachmentPut, ReqID: "req", AgentID: "agt_a", TurnID: "turn_live", RoomID: "room_one", AttachmentPath: "/workspace/report.txt"}
	result := c.putAttachment(t.Context(), frame)
	if result.Code != "" || !strings.Contains(string(result.Details), "att_uploaded") || uploads != 1 {
		t.Fatalf("result=%+v uploads=%d", result, uploads)
	}
	for _, path := range []string{"/elsewhere/report.txt", "../report.txt"} {
		frame.AttachmentPath = path
		if result := c.putAttachment(t.Context(), frame); result.Code != "invalid_path" {
			t.Fatalf("path %q result=%+v", path, result)
		}
	}
	if uploads != 1 {
		t.Fatalf("escape uploaded: %d", uploads)
	}
}
