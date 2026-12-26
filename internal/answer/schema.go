// Package answer owns the shared final-answer envelope schema.
package answer

import "github.com/goccy/go-json"

// dispatcherResponseSchema is the answer schema for a dispatcher agent: it includes expects_replies.
const dispatcherResponseSchema = `{"type":"object","additionalProperties":false,"required":["messages"],"properties":{"messages":{"type":"array","maxItems":10,"items":{"type":"object","additionalProperties":false,"required":["room","body","reply_to","attachments","ask","handoff","outcome","force","visual_plan","appendix_pages","needs_attention","proposed_answers","open_questions","expects_replies"],"properties":{"room":{"type":"string"},"body":{"type":"string"},"reply_to":{"type":["string","null"],"description":"Use a delivered note's no or message_id, or one verified with message_get; otherwise null. Never invent a number."},"attachments":{"type":["array","null"],"items":{"type":"string"}},"ask":{"type":["object","null"],"additionalProperties":false,"required":["kind","text","options","free_text"],"properties":{"kind":{"type":"string","enum":["question","approval"]},"text":{"type":"string"},"options":{"type":"array","description":"For a blocking ask with known choices, include 2-8 concrete options; do not leave this empty.","items":{"type":"string"}},"free_text":{"type":"boolean"}}},"handoff":{"type":["boolean","null"]},"outcome":{"type":["string","null"],"enum":["done","partial","failed",null],"description":"If a required command fails and prevents completion, hand off with outcome failed and explain the cause in the body."},"force":{"type":["boolean","null"]},"visual_plan":{"type":["array","null"],"maxItems":80,"items":{"type":"object","additionalProperties":false,"required":["id","type","title","data","order"],"properties":{"id":{"type":["string","null"]},"type":{"type":"string","description":"Use chart for numeric bar, line, or stacked_bar data."},"title":{"type":["string","null"]},"data":{"type":"string","description":"For chart, JSON encode {kind,labels,series:[{name,values}],title?,x_label?,y_label?,unit?}."},"order":{"type":["integer","null"]}}}},"appendix_pages":{"type":["array","null"],"maxItems":10,"items":{"type":"object","additionalProperties":false,"required":["title","body"],"properties":{"title":{"type":["string","null"]},"body":{"type":"string"}}}},"needs_attention":{"type":["boolean","null"]},"proposed_answers":{"type":["array","null"],"maxItems":4,"description":"For a nonblocking human response, set needs_attention true and offer 2-4 concrete choices; do not combine with ask or open_questions.","items":{"type":"string"}},"open_questions":{"type":["array","null"],"maxItems":10,"items":{"type":"object","additionalProperties":false,"required":["question","description","options"],"properties":{"question":{"type":"string"},"description":{"type":["string","null"]},"options":{"type":"array","minItems":2,"maxItems":8,"items":{"type":"string"}}}}},"expects_replies":{"type":["array","null"],"description":"Dispatchers only: on an assignment message, the distinct agent IDs expected to reply; each must be a current non-self, non-lead member addressed in this room. Otherwise null.","items":{"type":"string"}}}}}}}`

var (
	// ResponseSchema is the answer schema for every non-dispatcher agent (Claude and submit_answer).
	ResponseSchema = buildResponseSchema(false)
	// DispatcherResponseSchema is the answer schema for a dispatcher agent.
	DispatcherResponseSchema = buildResponseSchema(true)
)

// IsDispatcherRole reports whether a role key is the dispatcher role that may set expects_replies.
func IsDispatcherRole(roleKey string) bool { return roleKey == "dispatcher" }

// SchemaFor returns the response schema for the agent's role: dispatcher schema when dispatcher is true, otherwise the base schema.
func SchemaFor(dispatcher bool) []byte {
	if dispatcher {
		return DispatcherResponseSchema
	}
	return ResponseSchema
}

func buildResponseSchema(dispatcher bool) []byte {
	var doc map[string]any
	if err := json.Unmarshal([]byte(dispatcherResponseSchema), &doc); err != nil {
		panic(err)
	}
	if !dispatcher {
		props := doc["properties"].(map[string]any)
		messages := props["messages"].(map[string]any)
		items := messages["items"].(map[string]any)
		required := items["required"].([]any)
		filtered := make([]any, 0, len(required))
		for _, r := range required {
			if r != "expects_replies" {
				filtered = append(filtered, r)
			}
		}
		items["required"] = filtered
		itemProps := items["properties"].(map[string]any)
		delete(itemProps, "expects_replies")
	}
	data, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return data
}
