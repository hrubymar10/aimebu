package task

import (
	"fmt"
	"strings"
)

// The case driver's grading seam for the tool catalog. Every case runs
// with the harness's built-in tools plus the full aimebu MCP catalog the
// worker normally gets, whose schemas mix strict and non-strict shapes, so
// the eval measures the mixed list a real worker sees (the owner's
// decision; the pi + DeepSeek refusal "Cannot use strict tool with
// non-strict tool" is the failure a no-MCP eval cannot catch). There is no
// option to run a case without MCP: the catalog is attached here, once,
// and every launcher path builds its turn on it. Only unit tests bypass
// it, by grading a recorded refusal directly.

// ToolSchemaRefused is the case category a provider's refusal of the tool
// list produces. It is not a model failure: the harness never got to
// present the mixed catalog to the model, so nothing about the model's
// ability was measured. The report carries the provider's own error text
// as evidence.
const ToolSchemaRefused = "tool_schema_refused"

// SchemaRefusalEvidence decides, from the evidence a failed turn carries,
// whether the provider refused the tool list itself. The refusal names the
// tool schema (strict/non-strict mixing, schema validation of the tool
// definitions), not the model's answer and not a rate limit. The wording
// is the providers' own; a bare "rate limit" or a model-side error never
// matches.
func SchemaRefusalEvidence(stderr, errorEvent string) (string, bool) {
	text := strings.ToLower(stderr + "\n" + errorEvent)
	for _, marker := range []string{
		"cannot use strict tool with non-strict tool",
		"strict tool with non-strict",
		"tool schema",
		"invalid schema for tool",
		"tools.0", // the providers index the offending tool in the list
		"failed to parse tool",
		"unable to parse tool",
	} {
		if strings.Contains(text, marker) {
			return marker, true
		}
	}
	return "", false
}

// SchemaRefusalCheck is the grader unit test's entry point: a recorded
// refusal's evidence (what the harness printed) goes in, and the case
// category comes out. The driver records a turn that failed this way as
// the category itself; the grader must reach the same verdict from the
// recorded evidence alone, so the two paths cannot drift.
func SchemaRefusalCheck(stderr, errorEvent string) string {
	if _, ok := SchemaRefusalEvidence(stderr, errorEvent); ok {
		return ToolSchemaRefused
	}
	return ""
}

// CaseCategory is what a case ended as: graded, or ended before any turn
// could be graded, with the reason. The driver records a schema refusal
// as its own category; the report shows these cases separately, outside
// the pass/fail denominator, the way the design shows unfinished cases.
type CaseCategory struct {
	Category string // "", ToolSchemaRefused, or a driver failure's label
	Detail   string // the provider's error text for a refusal
}

// String renders the category for the report's per-case table.
func (c CaseCategory) String() string {
	if c.Category == "" {
		return "graded"
	}
	if c.Detail != "" {
		return fmt.Sprintf("%s: %s", c.Category, tail(c.Detail, 160))
	}
	return c.Category
}
