package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func TestAttachmentPutHTTPToolStagesThroughSupervisor(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	key, err := f.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{}),
		bound: map[string]int{}, supportsAttachmentPut: true, pathPending: make(map[string]chan protocol.Frame)}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	frames := make(chan protocol.Frame, 1)
	go func() {
		frame := <-machine.sendQueue
		frames <- frame
		answer, uploadErr := agenttools.UploadAttachmentBytes(context.Background(), f.http.URL, key, frame.RoomID, "report.txt", []byte("agent report"), f.http.Client())
		response := protocol.Frame{V: protocol.Version, Type: protocol.AttachmentPutResult, ReqID: frame.ReqID, Details: answer}
		if uploadErr != nil {
			response.Code, response.Message = "upload_failed", uploadErr.Error()
		}
		machine.harnessMu.Lock()
		waiter := machine.pathPending[frame.ReqID]
		machine.harnessMu.Unlock()
		if waiter != nil {
			waiter <- response
		}
	}()
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"attachment_put","arguments":{"room_id":"` + f.room.ID + `","path":"report.txt"}}}`
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/mcp", strings.NewReader(request))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.http.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var result struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &result); err != nil || len(result.Result.Content) != 1 || result.Result.IsError || !strings.Contains(result.Result.Content[0].Text, `"id":"att_`) {
		t.Fatalf("tool response %s: %v", body, err)
	}
	frame := <-frames
	if frame.Type != protocol.AttachmentPut || frame.AgentID != agent.ID || frame.TurnID != turn.ID || frame.RoomID != f.room.ID || frame.AttachmentPath != "report.txt" {
		t.Fatalf("frame=%+v", frame)
	}
}
