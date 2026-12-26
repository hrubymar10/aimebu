package codex

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// transcribeItem writes one item of a Codex turn to the conversation log. `codex exec --json` and the app-server report the same items
// with differently spelled keys (command_execution and aggregated_output, commandExecution and aggregatedOutput), so both spellings are
// read. A tool item is a call when it starts and a result when it completes; one that is only ever reported complete is written as both.
// An item of a type this adapter does not know is written like a tool, under its own type name with the rest of the item as its input;
// an item that is not an object is noted as unreadable under the event's name.
func transcribeItem(conv *adapter.Conversation, event string, raw json.RawMessage, completed bool) {
	if !conv.Active() {
		return
	}
	var item map[string]json.RawMessage
	if json.Unmarshal(raw, &item) != nil || item == nil {
		conv.Unreadable(event)
		return
	}
	text := func(keys ...string) string {
		for _, key := range keys {
			if value := adapter.ConversationJSON(item[key]); value != "" {
				return value
			}
		}
		return ""
	}
	id := text("id")
	kind := strings.ToLower(strings.ReplaceAll(text("type"), "_", ""))
	status := text("status")
	switch kind {
	case "":
		conv.Event(event + " item (no type)")
		return
	case "usermessage", "todolist":
		return
	case "agentmessage":
		if completed {
			conv.Assistant(text("text"))
		}
		return
	case "reasoning":
		if completed {
			conv.Thinking(joinedText(text("text", "summary", "content")))
		}
		return
	case "error":
		conv.Error(text("message"))
		return
	}
	name, input, output := text("type"), "", status
	failed := status == "failed" || status == "declined"
	switch kind {
	case "commandexecution":
		name, input, output = "shell", text("command"), text("aggregated_output", "aggregatedOutput")
		if code := text("exit_code", "exitCode"); code != "" && code != "0" {
			failed = true
			output = strings.TrimRight(output, "\n") + "\n(exit " + code + ")"
		}
	case "mcptoolcall":
		name, input = text("server")+"."+text("tool"), text("arguments")
		if problem := messageOf(item["error"]); problem != "" {
			failed, output = true, problem
		} else if result := toolResultText(item["result"]); result != "" {
			output = result
		}
	case "filechange":
		name, input = "file_change", fileChanges(item["changes"])
	case "collabtoolcall", "collabagenttoolcall":
		name, input = "collab", collabInput(item)
		if tool := text("tool"); tool != "" {
			name += "." + tool
		}
		if states := text("agents_states", "agentsStates"); states != "" && states != "{}" {
			output = strings.TrimSpace(status + "\n" + states)
		}
	case "websearch":
		name, input = "web_search", text("query")
	default:
		rest := map[string]json.RawMessage{}
		for key, value := range item {
			if key != "id" && key != "type" && key != "status" {
				rest[key] = value
			}
		}
		if encoded, err := json.Marshal(rest); err == nil {
			input = string(encoded)
		}
	}
	if !completed {
		conv.ToolCall(id, name, input)
		return
	}
	if !conv.Called(id) {
		conv.ToolCall(id, name, input)
	}
	conv.ToolResult(id, name, output, failed)
}

// toolDetail names one Codex tool item and its input for a ToolEvent: the shell command, an MCP call's arguments, a file change's list,
// and so on. Both spellings Codex uses for its item types are accepted. ok is false for an item that is not a tool (model text,
// reasoning, a todo list or an error), or for an item this adapter cannot read.
func toolDetail(raw json.RawMessage) (id, name string, input json.RawMessage, ok bool) {
	var item map[string]json.RawMessage
	if json.Unmarshal(raw, &item) != nil || item == nil {
		return "", "", nil, false
	}
	text := func(keys ...string) string {
		for _, key := range keys {
			if value := adapter.ConversationJSON(item[key]); value != "" {
				return value
			}
		}
		return ""
	}
	id = text("id")
	kind := strings.ToLower(strings.ReplaceAll(text("type"), "_", ""))
	switch kind {
	case "", "agentmessage", "reasoning", "todolist", "error":
		return "", "", nil, false
	case "commandexecution":
		return id, "shell", item["command"], true
	case "mcptoolcall":
		return id, text("server") + "." + text("tool"), item["arguments"], true
	case "filechange":
		return id, "file_change", item["changes"], true
	case "collabtoolcall", "collabagenttoolcall":
		return id, "collab", item["prompt"], true
	case "websearch":
		return id, "web_search", item["query"], true
	}
	rest := map[string]json.RawMessage{}
	for key, value := range item {
		if key != "id" && key != "type" && key != "status" {
			rest[key] = value
		}
	}
	if encoded, err := json.Marshal(rest); err == nil {
		input = encoded
	}
	return id, text("type"), input, true
}

// messageOf is the text of an MCP tool's error: the message of an error object (`{"message": ...}`, what Codex reports), the string of a
// plain one, or the value as JSON.
func messageOf(raw json.RawMessage) string {
	var value struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &value) == nil && strings.TrimSpace(value.Message) != "" {
		return value.Message
	}
	return adapter.ConversationJSON(raw)
}

// toolResultText is the text of an MCP tool's result: its text content blocks joined, then its structured content (structured_content or
// structuredContent), then the result itself as JSON when neither is there to read. A result that mixes text with other blocks (an image,
// a resource) and has no structured content keeps its text, with one placeholder line per other block in its place (omittedBlock), so the
// log shows that the tool returned more than the text without dumping the block.
func toolResultText(raw json.RawMessage) string {
	var value struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Structured      json.RawMessage `json:"structured_content"`
		StructuredCamel json.RawMessage `json:"structuredContent"`
	}
	if json.Unmarshal(raw, &value) != nil {
		return adapter.ConversationJSON(raw)
	}
	var parts []string
	text, other := false, false
	for _, block := range value.Content {
		if block.Type == "text" {
			parts = append(parts, block.Text)
			text = true
		} else {
			parts = append(parts, omittedBlock(block.Type))
			other = true
		}
	}
	if text && !other {
		return strings.Join(parts, "\n")
	}
	if structured := adapter.ConversationJSON(value.Structured); structured != "" {
		return structured
	}
	if structured := adapter.ConversationJSON(value.StructuredCamel); structured != "" {
		return structured
	}
	if text {
		return strings.Join(parts, "\n")
	}
	return adapter.ConversationJSON(raw)
}

// omittedBlockType bounds the length of a block type a placeholder names.
const omittedBlockType = 32

// omittedBlock is the placeholder for a non-text content block of a tool result: "[image omitted]", "[<type> omitted]" with the type cut to
// omittedBlockType runes and its control and format characters and brackets removed (it comes from the tool), "[block omitted]" for a block with no type.
func omittedBlock(kind string) string {
	var clean strings.Builder
	runes := 0
	for _, r := range kind {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError || r == '[' || r == ']' {
			continue
		}
		if runes == omittedBlockType {
			break
		}
		clean.WriteRune(r)
		runes++
	}
	kind = strings.TrimSpace(clean.String())
	if kind == "" {
		kind = "block"
	}
	return "[" + kind + " omitted]"
}

// fileChanges is the input of a file_change item: one line per change, its kind and path (the kind a string in `codex exec --json`, an
// object with a type in the app-server). Changes of another shape are written as JSON.
func fileChanges(raw json.RawMessage) string {
	var changes []struct {
		Kind json.RawMessage `json:"kind"`
		Path string          `json:"path"`
	}
	if json.Unmarshal(raw, &changes) != nil {
		return adapter.ConversationJSON(raw)
	}
	lines := make([]string, 0, len(changes))
	for _, change := range changes {
		var kind struct {
			Type string `json:"type"`
		}
		label := adapter.ConversationJSON(change.Kind)
		if json.Unmarshal(change.Kind, &kind) == nil && kind.Type != "" {
			label = kind.Type
		}
		if change.Path == "" {
			return adapter.ConversationJSON(raw)
		}
		lines = append(lines, strings.TrimSpace(label+" "+change.Path))
	}
	return strings.Join(lines, "\n")
}

// collabInput is the input of a collab tool call (Codex's sub-agent tool: spawn, send_input, wait): its prompt and the threads it
// addresses, whichever it has.
func collabInput(item map[string]json.RawMessage) string {
	input := map[string]json.RawMessage{}
	for _, key := range []string{"prompt", "receiver_thread_ids", "receiverThreadIds"} {
		if value := item[key]; len(value) > 0 && string(value) != "null" && string(value) != "[]" && string(value) != `""` {
			input[key] = value
		}
	}
	if len(input) == 0 {
		return ""
	}
	if len(input) == 1 {
		for _, value := range input {
			return adapter.ConversationJSON(value)
		}
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// joinedText is the text of a reasoning item: its text, or the strings of its summary list.
func joinedText(value string) string {
	var parts []string
	if strings.HasPrefix(value, "[") && json.Unmarshal([]byte(value), &parts) == nil {
		return strings.Join(parts, "\n")
	}
	if value == "[]" {
		return ""
	}
	return value
}

// reconnectNotice matches the transient "Reconnecting... N/5" notice Codex prints as an error event while it retries a dropped stream.
var reconnectNotice = regexp.MustCompile(`(?i)^\s*re-?connecting\b[\s.\x{2026}:]*\d+\s*/\s*\d+`)

// failureMessage is the message an error or turn.failed event carries, or the event itself when it has none ("" for null).
func failureMessage(raw json.RawMessage) string {
	var value struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &value)
	switch {
	case value.Error.Message != "":
		return value.Error.Message
	case value.Message != "":
		return value.Message
	case string(raw) != "null":
		return string(raw)
	}
	return ""
}

// transientError says whether an error event is a transient notice (a reconnect attempt), not a failure.
func transientError(message string) bool { return reconnectNotice.MatchString(message) }

// transcribeFailure writes a turn.failed or error event as an error record: the message it carries, or the event itself when it has none.
func transcribeFailure(conv *adapter.Conversation, raw json.RawMessage) {
	if conv.Active() {
		conv.Error(failureMessage(raw))
	}
}

// transcribeNotice writes an error event as a warning when it is transient (or the caller knows the turn goes on), else as an error.
func transcribeNotice(conv *adapter.Conversation, raw json.RawMessage, warning bool) {
	if !conv.Active() {
		return
	}
	message := failureMessage(raw)
	if warning || transientError(message) {
		conv.Warning(message)
		return
	}
	conv.Error(message)
}

// itemOf is the item of an item event.
func itemOf(raw json.RawMessage) json.RawMessage {
	var value struct {
		Item json.RawMessage `json:"item"`
	}
	_ = json.Unmarshal(raw, &value)
	return value.Item
}

// quietNotifications are app-server notifications that say nothing the log keeps: the state of the thread, the account and the MCP
// servers.
var quietNotifications = map[string]bool{
	"thread/started": true, "thread/status/changed": true, "thread/compacted": true,
	"account/rateLimits/updated": true, "mcpServer/startupStatus/updated": true,
}
