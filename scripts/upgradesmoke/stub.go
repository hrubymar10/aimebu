package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	json "github.com/goccy/go-json"
)

// runStub is the stand-in `claude`: it speaks just enough of the harness protocol to hold a turn and a command across the upgrade.
//
// The server starts it for each turn, with the turn's payload on standard input and --mcp-config naming the agent toolbox. For the "old"
// probe it asks the toolbox to run a command that waits for job.release, records the job, then holds the turn until turn.release; for the
// "new" probe it answers at once. Each turn ends with the two JSON lines a real claude prints: the init event and the result.
func runStub() {
	args := os.Args
	for _, arg := range args {
		if arg == "--version" {
			fmt.Println("2.1.0")
			return
		}
	}
	if err := stubTurn(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func flagValue(args []string, name string) (string, bool) {
	for i, arg := range args {
		if arg == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func stubTurn(args []string) error {
	root, err := scratchRoot()
	if err != nil {
		return err
	}
	rawConfig, ok := flagValue(args, "--mcp-config")
	if !ok {
		return fmt.Errorf("no --mcp-config argument")
	}
	var config struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(rawConfig), &config); err != nil {
		return fmt.Errorf("mcp config: %v", err)
	}
	var url string
	for _, entry := range config.MCPServers {
		if entry.Env["AIMEBU_URL"] == "" {
			return fmt.Errorf("the toolbox entry has no AIMEBU_URL")
		}
		url = entry.Env["AIMEBU_URL"] + "/api/agent/mcp"
		break
	}
	if url == "" {
		return fmt.Errorf("the mcp config names no toolbox")
	}
	key := os.Getenv("AIMEBU_AGENT_KEY")
	session, ok := flagValue(args, "--session-id")
	if !ok {
		session = "00000000-0000-4000-8000-000000000001"
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	var payload struct {
		TurnID string `json:"turn_id"`
		Notes  []struct {
			Body      string `json:"body"`
			RoomID    string `json:"room_id"`
			MessageID string `json:"message_id"`
		} `json:"notes"`
	}
	if err := json.Unmarshal(input, &payload); err != nil {
		return err
	}
	if len(payload.Notes) == 0 {
		return fmt.Errorf("the turn has no notes")
	}
	note := payload.Notes[len(payload.Notes)-1]
	for _, candidate := range payload.Notes {
		if strings.Contains(candidate.Body, "release-probe") {
			note = candidate
			break
		}
	}
	old := strings.Contains(note.Body, "old-release-probe")
	kind := "new"
	if old {
		kind = "old"
	}
	// A log line that cannot be written fails the turn, as it did in the JS stub (fs.appendFileSync threw).
	event := func(message string) error {
		file, err := os.OpenFile(filepath.Join(root, "stub.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(file, "%s %s %s\n", time.Now().UTC().Format("2006-01-02T15:04:05Z"), kind, message); err != nil {
			file.Close()
			return err
		}
		return file.Close()
	}
	if err := event("started turn=" + payload.TurnID); err != nil {
		return err
	}
	if old {
		request := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "run_command", "arguments": map[string]any{
			"cmd":         "while [ ! -f " + filepath.Join(root, "job.release") + " ]; do sleep 0.2; done; echo job-finished",
			"request_key": "upgrade-job-1", "room_id": note.RoomID, "label": "upgrade-job", "timeout_seconds": 120}}}
		raw, err := json.Marshal(request)
		if err != nil {
			return err
		}
		httpRequest, err := http.NewRequest("POST", url, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		httpRequest.Header.Set("Authorization", "Bearer "+key)
		httpRequest.Header.Set("Content-Type", "application/json")
		client := http.Client{Timeout: 40 * time.Second}
		response, err := client.Do(httpRequest)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return err
		}
		var result struct {
			Error  any `json:"error"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return err
		}
		if result.Result.IsError || result.Error != nil {
			_ = event("job_failed " + string(body))
			os.Exit(2)
		}
		var job struct {
			ID    string `json:"id"`
			State string `json:"state"`
		}
		if len(result.Result.Content) == 0 {
			return fmt.Errorf("run_command returned no content")
		}
		if err := json.Unmarshal([]byte(result.Result.Content[0].Text), &job); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root, "job.id"), []byte(job.ID), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root, "old.turn"), []byte(payload.TurnID), 0o644); err != nil {
			return err
		}
		if err := event("job_started id=" + job.ID + " state=" + job.State); err != nil {
			return err
		}
		for {
			if _, err := os.Stat(filepath.Join(root, "turn.release")); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	} else {
		if err := os.WriteFile(filepath.Join(root, "new.turn"), []byte(payload.TurnID), 0o644); err != nil {
			return err
		}
	}
	answer := map[string]any{"messages": []any{map[string]any{"room": note.RoomID, "body": kind + "-answered", "reply_to": note.MessageID}}}
	initLine, err := json.Marshal(map[string]any{"type": "system", "subtype": "init", "session_id": session})
	if err != nil {
		return err
	}
	encodedAnswer, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	resultLine, err := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": string(encodedAnswer),
		"structured_output": answer, "session_id": session, "usage": map[string]any{"input_tokens": 5, "output_tokens": 5}})
	if err != nil {
		return err
	}
	fmt.Println(string(initLine))
	fmt.Println(string(resultLine))
	return event("answered")
}

// scratchRoot is the smoke's scratch tree: the stub sits at <root>/bin/claude. The program's own path comes from os.Executable (a bare name
// found on PATH, which os.Args[0] can be, says nothing about where the file is), with symlinks resolved.
func scratchRoot() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		return "", err
	}
	return rootOf(self)
}

// rootOf maps <root>/bin/claude to <root>, and refuses any other shape.
func rootOf(self string) (string, error) {
	bin := filepath.Dir(self)
	if filepath.Base(self) != "claude" || filepath.Base(bin) != "bin" {
		return "", fmt.Errorf("the stub runs from %s, not from <scratch>/bin/claude", self)
	}
	return filepath.Dir(bin), nil
}
