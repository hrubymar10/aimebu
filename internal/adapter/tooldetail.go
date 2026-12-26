package adapter

import (
	"strings"

	"github.com/goccy/go-json"
)

const (
	// ToolNameLimit bounds the tool name a ToolEvent carries: a harness's name is short, and a report should not be given a wall of text.
	ToolNameLimit = 120
	// ToolCommandLimit bounds the command line (or argument summary) a ToolEvent carries: enough to recognise the call in a notice, not
	// the whole argument document.
	ToolCommandLimit = 500
)

// ToolOverview bounds and redacts what a ToolEvent says about a call: the harness's name for the tool, and the command line for a shell
// tool or a short summary of its arguments otherwise.
func ToolOverview(name, command string) (string, string) {
	return CleanConversationText(strings.TrimSpace(name), ToolNameLimit), CleanConversationText(strings.TrimSpace(command), ToolCommandLimit)
}

// ToolArgsSummary renders a tool call's arguments as one short line: a "command" (or "cmd") string when the arguments carry one, else
// compact JSON. It is the fallback for a harness that reports arguments as a JSON object rather than a plain command line.
func ToolArgsSummary(args json.RawMessage) string {
	if len(args) == 0 || string(args) == "null" {
		return ""
	}
	var fields struct {
		Command json.RawMessage `json:"command"`
		Cmd     string          `json:"cmd"`
	}
	if json.Unmarshal(args, &fields) == nil {
		if command := ToolCommandArg(fields.Command); command != "" {
			return command
		}
		if fields.Cmd != "" {
			return fields.Cmd
		}
	}
	return ConversationJSON(args)
}

// ToolCommandArg reads a shell command argument: a JSON string, a list of strings joined by spaces, or the raw value as JSON. It is how a
// harness that puts a command in its arguments reaches a ToolEvent's Command.
func ToolCommandArg(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return strings.Join(many, " ")
	}
	return ConversationJSON(raw)
}
