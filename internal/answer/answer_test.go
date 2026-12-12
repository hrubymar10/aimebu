package answer

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func TestParseCanonicalCandidate(t *testing.T) {
	raw := []byte(`{"messages":[{"room":"room-1","body":"answer","reply_to":"msg-1","attachments":["att-1"],"ask":{"kind":"question","text":"Which?","options":["A","B"],"free_text":true},"handoff":true}]}`)
	parsed, err := Parse(raw, false)
	if err != nil || len(parsed.Messages) != 1 || parsed.Messages[0].Ask.Kind != "question" || !parsed.Messages[0].Handoff {
		t.Fatalf("parsed=%+v error=%v", parsed, err)
	}
	if parsed, err := Parse([]byte(`{"messages":[]}`), false); err != nil || len(parsed.Messages) != 0 {
		t.Fatalf("empty completion=%+v error=%v", parsed, err)
	}
	if parsed, err := Parse([]byte(`{"messages":[],"reconciliation":{"status":"clean","findings":[]}}`), true); err != nil || parsed.Reconciliation.Status != "clean" {
		t.Fatalf("diagnostic=%+v error=%v", parsed, err)
	}
}

func TestParseAcceptsAMessageNumberAsReplyTo(t *testing.T) {
	parsed, err := Parse([]byte(`{"messages":[{"room":"room-1","body":"note","reply_to":36226},{"room":"room-1","body":"other","reply_to":"msg_1"}]}`), false)
	if err != nil || parsed.Messages[0].ReplyTo != "36226" || parsed.Messages[1].ReplyTo != "msg_1" {
		t.Fatalf("number reply_to: %+v %v", parsed, err)
	}
	for _, bad := range []string{`"reply_to":0`, `"reply_to":-3`, `"reply_to":1.5`, `"reply_to":true`, `"reply_to":[1]`} {
		if _, err := Parse([]byte(`{"messages":[{"room":"room-1","body":"note",`+bad+`}]}`), false); err == nil {
			t.Fatalf("%s was accepted", bad)
		}
	}
}

// The conversation follows reply_to, so a thread_root (a stale prompt, a turn already under way) is dropped from the answer: silently when it is
// null or empty, with a note when it names something, and the message still parses with its reply_to.
func TestParseIgnoresAStaleThreadRoot(t *testing.T) {
	parsed, err := Parse([]byte(`{"messages":[{"room":"room-1","body":"note","reply_to":"msg_1","thread_root":12},{"room":"room-1","body":"other","thread_root":null},{"room":"room-1","body":"third","thread_root":""}]}`), false)
	if err != nil || len(parsed.Messages) != 3 || parsed.Messages[0].ReplyTo != "msg_1" {
		t.Fatalf("a stale thread_root: %+v %v", parsed, err)
	}
	if len(parsed.Warnings) != 1 || !strings.Contains(parsed.Warnings[0], "message 0 ignored thread_root") {
		t.Fatalf("warnings = %q, want one for the message that named a thread_root", parsed.Warnings)
	}
	quiet, err := Parse([]byte(`{"messages":[{"room":"room-1","body":"other","thread_root":null}]}`), false)
	if err != nil || len(quiet.Warnings) != 0 || len(quiet.Messages) != 1 {
		t.Fatalf("a null thread_root is dropped silently: %+v %v", quiet, err)
	}
}

func TestParseSingleMarkdownFence(t *testing.T) {
	for _, opening := range []string{"```json", "```"} {
		for _, newline := range []string{"\n", "\r\n"} {
			raw := []byte("  " + newline + opening + newline + "{\"messages\":[{\"room\":\"room-1\",\"body\":\"reviewed\"}]}" + newline + "```" + newline)
			parsed, err := Parse(raw, false)
			if err != nil || len(parsed.Messages) != 1 || parsed.Messages[0].Body != "reviewed" || len(parsed.Warnings) != 1 {
				t.Fatalf("opening=%q newline=%q parsed=%+v err=%v", opening, newline, parsed, err)
			}
		}
	}
	withInnerFence := []byte("```json\n{\"messages\":[{\"room\":\"room-1\",\"body\":\"Example:\\n```go\\nfmt.Println(1)\\n```\"}]}\n```")
	parsed, err := Parse(withInnerFence, false)
	if err != nil || !strings.Contains(parsed.Messages[0].Body, "```go") {
		t.Fatalf("embedded fence parsed=%+v err=%v", parsed, err)
	}
	for _, raw := range []string{
		"Here is the answer:\n```json\n{\"messages\":[{\"room\":\"room-1\",\"body\":\"b\"}]}\n```",
		"```json\n{\"messages\":[{\"room\":\"room-1\",\"body\":\"b\"}]}\n```\nextra",
		"```javascript\n{\"messages\":[{\"room\":\"room-1\",\"body\":\"b\"}]}\n```",
	} {
		if _, err := Parse([]byte(raw), false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted malformed fence %q: %v", raw, err)
		}
	}
}

func TestParsePiGemmaRehearsalCandidate(t *testing.T) {
	raw, err := os.ReadFile("testdata/pi_gemma_rehearsal_fenced.txt")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw, false)
	if err != nil || len(parsed.Messages) != 1 || !strings.Contains(parsed.Messages[0].Body, "Status: live rehearsal complete.") {
		t.Fatalf("rehearsal candidate=%+v err=%v", parsed, err)
	}
}

func TestAttentionControls(t *testing.T) {
	good := []byte(`{"messages":[{"room":"room-1","body":"Choose","needs_attention":true,"open_questions":[{"question":"Scope?","options":["Small","Large"]}]}]}`)
	parsed, err := Parse(good, false)
	if err != nil || !parsed.Messages[0].NeedsAttention || len(parsed.Messages[0].OpenQuestions) != 1 {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
}

func TestAnswerSizeLimit(t *testing.T) {
	block := `{"type":"markdown","data":{"markdown":"` + strings.Repeat("x", 62000) + `"}}`
	raw := []byte(`{"messages":[{"room":"room","body":"plan","visual_plan":[` + strings.Repeat(block+",", 32) + block + `]}]}`)
	if len(raw) > MaxAnswerBytes {
		t.Fatalf("fixture exceeds limit: %d", len(raw))
	}
	raw = append(raw, bytes.Repeat([]byte{' '}, MaxAnswerBytes-len(raw))...)
	if _, err := Parse(raw, false); err != nil {
		t.Fatalf("answer at limit rejected: %v", err)
	}
	if _, err := Parse(append(raw, ' '), false); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "answer too large") {
		t.Fatalf("answer over limit error = %v", err)
	}
}

func TestVisualPlanDropsInvalidBlocksWithReceiptWarnings(t *testing.T) {
	raw := []byte(`{"messages":[{"room":"room","body":"plan","visual_plan":[{"type":"markdown","data":{"markdown":"safe"}},{"type":"future","data":{"payload":"bad"}},{"type":"checklist","data":{"other":1}},42,{"type":"markdown","data":{"markdown":"last"}}],"appendix_pages":[{"title":"Full plan","body":"Details"}]}]}`)
	parsed, err := Parse(raw, false)
	plan := parsed.Messages[0].VisualPlan
	if err != nil || len(plan) != 2 || len(parsed.Warnings) != 3 ||
		!strings.Contains(string(plan[1]), `"order":1`) || !strings.Contains(string(plan[1]), `"id":"block-4"`) || len(parsed.Messages[0].AppendixPages) != 1 {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
	for _, w := range parsed.Warnings {
		if !strings.Contains(w, "visual_plan block") || !strings.Contains(w, "dropped") {
			t.Fatalf("warning %q does not name the field and the drop", w)
		}
	}
	big := []byte(`{"messages":[{"room":"room","body":"plan","visual_plan":[{"type":"markdown","data":{"markdown":"` + strings.Repeat("x", 66000) + `"}}]}]}`)
	parsed, err = Parse(big, false)
	if err != nil || len(parsed.Messages[0].VisualPlan) != 0 || len(parsed.Warnings) != 1 || !strings.Contains(parsed.Warnings[0], "exceeds 64 KiB") {
		t.Fatalf("unbounded plan: parsed=%+v err=%v", parsed, err)
	}
}

func TestChartBlockValidation(t *testing.T) {
	cases := []struct {
		name, data string
		valid      bool
	}{
		{"bar", `{"kind":"bar","labels":["Jan","Feb"],"series":[{"name":"Sales","values":[2,-3]}]}`, true},
		{"line", `{"kind":"line","title":"Trend","x_label":"Month","y_label":"Count","unit":"items","labels":["Jan"],"series":[{"name":"Sales","values":[0]}]}`, true},
		{"stacked", `{"kind":"stacked_bar","labels":["Jan"],"series":[{"name":"A","values":[2]},{"name":"B","values":[-1]}]}`, true},
		{"stacked negative series", `{"kind":"stacked_bar","labels":["Jan","Feb"],"series":[{"name":"A","values":[-2,-3]},{"name":"B","values":[-1,4]}]}`, true},
		{"all zero series", `{"kind":"line","labels":["Jan","Feb"],"series":[{"name":"A","values":[0,0]}]}`, true},
		{"bad kind", `{"kind":"pie","labels":["Jan"],"series":[{"name":"A","values":[1]}]}`, false},
		{"bad shape", `{"kind":"bar","labels":["Jan"],"series":[{"name":"A","values":[1,2]}]}`, false},
		{"bad number", `{"kind":"bar","labels":["Jan"],"series":[{"name":"A","values":["1"]}]}`, false},
		{"no series", `{"kind":"bar","labels":["Jan"],"series":[]}`, false},
		{"long label", `{"kind":"bar","labels":["` + strings.Repeat("x", 81) + `"],"series":[{"name":"A","values":[1]}]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validVisualPlanData("chart", []byte(tc.data)); got != tc.valid {
				t.Fatalf("valid=%t, want %t", got, tc.valid)
			}
		})
	}
	tooMany := `{"kind":"bar","labels":["x"],"series":[` + strings.Repeat(`{"name":"x","values":[1]},`, 8) + `{"name":"x","values":[1]}]}`
	if validVisualPlanData("chart", []byte(tooMany)) {
		t.Fatal("nine series accepted")
	}
	labels := strings.Repeat(`"x",`, 200) + `"x"`
	values := strings.Repeat(`1,`, 200) + `1`
	oversized := `{"kind":"line","labels":[` + labels + `],"series":[{"name":"x","values":[` + values + `]}]}`
	if validVisualPlanData("chart", []byte(oversized)) {
		t.Fatal("201 points accepted")
	}
	labels = strings.Repeat(`"x",`, 100) + `"x"`
	values = strings.Repeat(`1,`, 100) + `1`
	oversized = `{"kind":"line","labels":[` + labels + `],"series":[{"name":"a","values":[` + values + `]},{"name":"b","values":[` + values + `]}]}`
	if validVisualPlanData("chart", []byte(oversized)) {
		t.Fatal("202 values across two series accepted")
	}
	raw := []byte(`{"messages":[{"room":"room","body":"chart summary","visual_plan":[{"type":"chart","data":{"kind":"bar","labels":["x"],"series":[{"name":"x","values":[1,2]}]}}]}]}`)
	parsed, err := Parse(raw, false)
	if err != nil || len(parsed.Messages[0].VisualPlan) != 0 || len(parsed.Warnings) != 1 || !strings.Contains(parsed.Warnings[0], "visual_plan block 0 dropped") {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
}

func TestVisualPlanReceiptWarnsForBrowserFallbackShapes(t *testing.T) {
	cases := []struct {
		kind, data string
		valid      bool
	}{
		{"markdown", `{"markdown":"ok"}`, true},
		{"markdown", `{"markdown":4,"text":"ok"}`, false},
		{"file-tree", `{"root":{"name":"src","children":[{"name":7}]}}`, false},
		{"data-model", `{"entities":[{"name":"User","fields":[{"type":8}]}]}`, false},
		{"api-endpoint", `{"method":7}`, false},
		{"annotated-code", `{"code":"x","annotations":[{"text":3}]}`, false},
		{"checklist", `{"items":[{"text":7}]}`, false},
		{"checklist", `{"items":[{"text":"done","checked":true}]}`, true},
		{"question-form", `{"questions":[{"question":"Q","options":[4]}]}`, false},
		{"canvas", `{"nodes":[{"x":"outside"}]}`, false},
		{"prototype", `{"screens":[{"elements":[{"target":4}]}]}`, false},
		{"diagram", `{"mermaid":"graph TD"}`, true},
	}
	for _, tc := range cases {
		if got := validVisualPlanData(tc.kind, []byte(tc.data)); got != tc.valid {
			t.Errorf("%s %s valid=%t, want %t", tc.kind, tc.data, got, tc.valid)
		}
	}
	raw := []byte(`{"messages":[{"room":"room","body":"checklist summary","visual_plan":[{"type":"checklist","data":{"items":[{"text":7}]}}]}]}`)
	parsed, err := Parse(raw, false)
	if err != nil || len(parsed.Warnings) != 1 || !strings.Contains(parsed.Warnings[0], "visual_plan block 0 dropped") || len(parsed.Messages[0].VisualPlan) != 0 {
		t.Fatalf("receipt warnings=%+v err=%v", parsed.Warnings, err)
	}
}

// The live Haiku receipt for milo's first lead turn failed on a message-level
// "type" field. The full candidate was private, so this fixture preserves the
// observed extra field with an otherwise valid structured team question.
func TestParseHaikuQuestionMetadataWithWarning(t *testing.T) {
	raw, err := os.ReadFile("testdata/haiku_question_type.json")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw, false)
	if err != nil || len(parsed.Messages) != 1 || parsed.Messages[0].Ask == nil ||
		parsed.Messages[0].Ask.Kind != "question" || len(parsed.Warnings) != 1 ||
		!strings.Contains(parsed.Warnings[0], `"type"`) {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
}

func TestParseRejectsMalformedOrUnboundedCandidate(t *testing.T) {
	for _, raw := range []string{
		`{`, `{"messages":null}`, `{"messages":[]} trailing`,
		`{"messages":[],"extra":1}`,
		`{"messages":[{"room":"room","body":"ok","ask":{"kind":"question","text":"?","extra":1}}]}`,
		`{"messages":[{"room":"room","body":"ok","type":"question"}]}`,
		`{"messages":[{"room":"","body":"ok"}]}`,
		`{"messages":[{"room":"room","body":""}]}`,
		`{"messages":[{"room":"room","body":"ok"}],"reconciliation":{"status":"clean","findings":[]}}`,
		`{"messages":[{"room":"room","body":"ok","ask":{"kind":"bad","text":"?"}}]}`,
		`{"messages":[],"reconciliation":{"status":"bad","findings":[]}}`,
		`{"messages":[{"room":"room","body":"` + strings.Repeat("x", 32769) + `"}]}`,
	} {
		if _, err := Parse([]byte(raw), false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted invalid candidate %q: %v", raw[:min(len(raw), 100)], err)
		}
	}
	if _, err := Parse([]byte(`{"messages":[{"room":"room","body":"ok"}]}`), true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("diagnostic room output accepted: %v", err)
	}
}

func TestParseStripsLeadingReasoningBlocks(t *testing.T) {
	raw, err := os.ReadFile("testdata/opencode_glm_think_prefixed.txt")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw, false)
	if err != nil || parsed.Messages == nil || len(parsed.Messages) != 0 || len(parsed.Warnings) != 1 {
		t.Fatalf("think-prefixed candidate=%+v err=%v", parsed, err)
	}
	const body = `{"messages":[{"room":"room-1","body":"done <not reasoning>"}]}`
	for name, text := range map[string]string{
		"any element name":     "<reasoning>step one</reasoning>" + body,
		"hyphenated name":      "<scratch-pad>x</scratch-pad>\n" + body,
		"several blocks":       " <think>a</think>\n<analysis>b</analysis>\n" + body,
		"newlines in block":    "<think>\nfirst\nsecond\n</think>\n\n" + body,
		"before a JSON fence":  "<think>x</think>\n```json\n" + body + "\n```",
		"markup inside answer": "<think>x</think>" + body,
	} {
		parsed, err := Parse([]byte(text), false)
		if err != nil || len(parsed.Messages) != 1 || parsed.Messages[0].Body != "done <not reasoning>" {
			t.Fatalf("%s: parsed=%+v err=%v", name, parsed, err)
		}
	}
	for name, text := range map[string]string{
		"never closed":          "<think>no end" + body,
		"attributes":            `<think level="high">x</think>` + body,
		"prose before":          "Answer: <think>x</think>" + body,
		"text after the answer": "<think>x</think>" + body + "<think>y</think>",
		"closing tag only":      "</think>" + body,
		"reasoning only":        "<think>x</think>",
		"unrelated markup":      "<b>bold</i>" + body,
	} {
		if _, err := Parse([]byte(text), false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: accepted: %v", name, err)
		}
	}
}

// Many tiny blocks and a long run of trailing spaces, still under the size limit: the stripping must not rescan the tail once per block.
func TestStripLeadingReasoningManyBlocks(t *testing.T) {
	const body = `{"messages":[{"room":"room-1","body":"done"}]}`
	raw := []byte(strings.Repeat("<a></a>", 120_000) + body + strings.Repeat(" ", 1_000_000))
	if len(raw) >= MaxAnswerBytes {
		t.Fatalf("the input is %d bytes, over the answer limit", len(raw))
	}
	parsed, err := Parse(raw, false)
	if err != nil || len(parsed.Messages) != 1 || parsed.Messages[0].Room != "room-1" {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
}

// Comparing inputs in one run catches repeated rescans without depending on
// the absolute speed of the test machine. A quadratic scan grows about 64x
// when the input grows 8x; normal parsing has ample room below 30x.
func TestStripLeadingReasoningScalesWithInput(t *testing.T) {
	input := func(blocks int) []byte {
		const body = `{"messages":[{"room":"room-1","body":"done"}]}`
		return []byte(strings.Repeat("<a></a>", blocks) + body + strings.Repeat(" ", blocks*5))
	}
	measure := func(raw []byte) time.Duration {
		t.Helper()
		best := time.Duration(1<<63 - 1)
		for range 3 {
			start := time.Now()
			parsed, err := Parse(raw, false)
			elapsed := time.Since(start)
			if err != nil || len(parsed.Messages) != 1 {
				t.Fatalf("parsed=%+v err=%v", parsed, err)
			}
			if elapsed < best {
				best = elapsed
			}
		}
		return best
	}
	small := input(8_000)
	large := input(64_000)
	if len(large) >= MaxAnswerBytes {
		t.Fatal("large input exceeds answer limit")
	}
	measure(small) // warm up decoder and allocations before comparing runs
	smallCost := measure(small)
	largeCost := measure(large)
	if largeCost > 30*smallCost {
		t.Fatalf("8x input took more than 30x as long: %s versus %s", largeCost, smallCost)
	}
}

// Report the absolute cost alongside the relative scaling test.
func BenchmarkStripLeadingReasoningManyBlocks(b *testing.B) {
	const body = `{"messages":[{"room":"room-1","body":"done"}]}`
	raw := []byte(strings.Repeat("<a></a>", 120_000) + body + strings.Repeat(" ", 1_000_000))
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Parse(raw, false); err != nil {
			b.Fatal(err)
		}
	}
}

func TestAskDropsAttentionControlsWithAWarning(t *testing.T) {
	raw := `{"messages":[{"room":"r","body":"note","ask":{"kind":"question","text":"?"},"needs_attention":true,"proposed_answers":["a","b"],"open_questions":[{"question":"q","options":["a","b"]}]}]}`
	got, err := Parse([]byte(raw), false)
	if err != nil {
		t.Fatal(err)
	}
	m := got.Messages[0]
	if m.NeedsAttention || m.ProposedAnswers != nil || m.OpenQuestions != nil || m.Ask == nil || len(got.Warnings) != 1 {
		t.Fatalf("message=%+v warnings=%v", m, got.Warnings)
	}
}

// The shape faults the strict decoder would only report as raw JSON errors come back as fixed, room-readable reasons: they name what was
// wrong and how to fix it, and never quote what the agent wrote.
func TestParseNamesTheExactShapeFault(t *testing.T) {
	for _, c := range []struct {
		name, raw, want string
	}{
		{"text before the object", `Clearly done. {"messages":[{"room":"r","body":"b"}]}`, "text around the JSON object"},
		{"text after the object", `{"messages":[{"room":"r","body":"b"}]} hope that helps`, "after the JSON object"},
		{"an array of numbers", `[1,2]`, "the reply is a JSON array"},
		{"unknown top-level field", `{"messages":[],"source":"memory"}`, "unknown field source"},
		{"unknown field with odd characters", `{"messages":[],"a b":1}`, "unknown field a?b"},
		{"messages missing", `{}`, "needs a messages array"},
		{"messages not an array", `{"messages":{"room":"r"}}`, "messages array"},
		{"bool as text", `{"messages":[{"room":"r","body":"b","handoff":"yes"}]}`, "handoff must be true or false"},
		{"text as bool", `{"messages":[{"room":"r","body":"b","outcome":true}]}`, "outcome must be text"},
		{"array as text", `{"messages":[{"room":"r","body":"b","attachments":"att"}]}`, "attachments must be an array"},
		{"reply_to object", `{"messages":[{"room":"r","body":"b","reply_to":{"no":1}}]}`, "reply_to must be a message number"},
		{"ask as text", `{"messages":[{"room":"r","body":"b","ask":"question"}]}`, "ask must be an object"},
		{"ask kind as number", `{"messages":[{"room":"r","body":"b","ask":{"kind":3,"text":"t","options":["a","b"]}}]}`, "ask kind must be text"},
	} {
		_, err := Parse([]byte(c.raw), false)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) || strings.ContainsAny(err.Error(), `"'`) {
			t.Fatalf("%s: err=%v, want it to name %q without quoting anything", c.name, err, c.want)
		}
	}
	if _, err := Parse([]byte(`{"messages":[{"room":"r","body":"note"}]}`), false); err != nil {
		t.Fatalf("a well-shaped answer was refused: %v", err)
	}
}

// A12-9: the parser reads three near-miss reply shapes as the envelope they mean: a lone message object and a bare array of message objects
// become {"messages":[...]}, and prose around an otherwise empty {"messages":[]} counts as the empty answer itself, so it neither holds the
// reply nor raises a recovery. Prose around a non-empty answer still holds, with the exact reason.
func TestParseToleratesNearMissAnswerShapes(t *testing.T) {
	lone, err := Parse([]byte(`{"room":"room-1","body":"answer","reply_to":"msg-1"}`), false)
	if err != nil || len(lone.Messages) != 1 || lone.Messages[0].Body != "answer" || lone.Messages[0].ReplyTo != "msg-1" || len(lone.Warnings) != 0 {
		t.Fatalf("lone object: %+v %v", lone, err)
	}
	if fenced, err := Parse([]byte("```json\n{\"room\":\"room-1\",\"body\":\"fenced\"}\n```"), false); err != nil ||
		len(fenced.Messages) != 1 || fenced.Messages[0].Body != "fenced" || len(fenced.Warnings) != 1 {
		t.Fatalf("fenced lone object: %+v %v", fenced, err)
	}
	array, err := Parse([]byte(`[{"room":"room-1","body":"first"},{"room":"room-1","body":"second","handoff":true,"outcome":"done"}]`), false)
	if err != nil || len(array.Messages) != 2 || array.Messages[1].Outcome != "done" || len(array.Warnings) != 0 {
		t.Fatalf("bare array: %+v %v", array, err)
	}
	if empty, err := Parse([]byte(`[]`), false); err != nil || len(empty.Messages) != 0 {
		t.Fatalf("bare empty array: %+v %v", empty, err)
	}
	// A lone object keeps the message-level tolerances: unknown metadata is dropped with its warning and a numeric reply_to is read as text.
	numbered, err := Parse([]byte(`{"room":"room-1","body":"answer","reply_to":36226,"thread_root":"msg-9"}`), false)
	if err != nil || numbered.Messages[0].ReplyTo != "36226" || len(numbered.Warnings) != 1 || !strings.Contains(numbered.Warnings[0], "thread_root") {
		t.Fatalf("lone object tolerances: %+v %v", numbered, err)
	}
	for name, raw := range map[string]string{
		"prose before":                               `Clearly done. {"messages":[]}`,
		"prose both sides":                           `Note: {"messages":[]} that is all`,
		"prose around a fenced empty answer":         "Here is the answer:\n```json\n{\"messages\":[]}\n```",
		"a mislabelled fence around an empty answer": "```javascript\n{\"messages\":[]}\n```",
	} {
		parsed, err := Parse([]byte(raw), false)
		if err != nil || len(parsed.Messages) != 0 || len(parsed.Warnings) != 1 || !strings.Contains(parsed.Warnings[0], "prose around an empty answer") {
			t.Fatalf("%s: parsed=%+v warnings=%q err=%v", name, parsed, parsed.Warnings, err)
		}
	}
	if _, err := Parse([]byte(`Clearly done. {"messages":[{"room":"r","body":"b"}]}`), false); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "text around the JSON object") {
		t.Fatalf("prose around a non-empty answer: err=%v", err)
	}
	for _, raw := range []string{
		`[1,2]`,
		`["x"]`,
		`[{"room":"r","body":"b"},5]`,
		`[{"payload":1}]`,
	} {
		if _, err := Parse([]byte(raw), false); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "the reply is a JSON array") {
			t.Fatalf("non-message array %s accepted: %v", raw, err)
		}
	}
	// Shapes that only look near-miss keep their exact faults.
	for _, raw := range []string{
		`{}`,
		`{"messages":[]} trailing`,
		`{"source":"memory"}`,
	} {
		if _, err := Parse([]byte(raw), false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %s: %v", raw, err)
		}
	}
}

// Optional decorations that break their rule are dropped with a warning naming the field and the rule; the message itself stays valid.
func TestInvalidDecorationsAreDroppedWithAWarning(t *testing.T) {
	cases := []struct {
		name, fields, warn string
		check              func(Message) bool
	}{
		{"one proposed answer", `"proposed_answers":["only"]`, "proposed_answers dropped: it needs 2 to 4 entries, got 1", func(m Message) bool { return m.ProposedAnswers == nil }},
		{"five proposed answers", `"proposed_answers":["a","b","c","d","e"]`, "proposed_answers dropped: it needs 2 to 4 entries, got 5", func(m Message) bool { return m.ProposedAnswers == nil }},
		{"both controls", `"proposed_answers":["a","b"],"open_questions":[{"question":"q","options":["x","y"]}]`, "proposed_answers dropped: a message uses proposed_answers or open_questions, not both", func(m Message) bool {
			return m.ProposedAnswers == nil && len(m.OpenQuestions) == 1
		}},
		{"bad open question", `"open_questions":[{"question":"q","options":["x"]}]`, "open_questions dropped:", func(m Message) bool { return m.OpenQuestions == nil }},
		{"too many open questions", `"open_questions":[` + strings.Repeat(`{"question":"q","options":["x","y"]},`, 10) + `{"question":"q","options":["x","y"]}]`, "open_questions dropped: at most 10 questions, got 11", func(m Message) bool { return m.OpenQuestions == nil }},
		{"bad visual plan", `"visual_plan":[{"type":"nope","data":{}}]`, "visual_plan block 0 dropped: unknown block type", func(m Message) bool { return m.VisualPlan == nil }},
		{"bad appendix", `"appendix_pages":[{"title":"t"}]`, "appendix_pages page 0 dropped:", func(m Message) bool { return m.AppendixPages == nil }},
		{"ask and attention", `"ask":{"kind":"question","text":"?"},"needs_attention":true,"proposed_answers":["a","b"]`, "needs_attention, proposed_answers and open_questions were dropped", func(m Message) bool {
			return m.Ask != nil && !m.NeedsAttention && m.ProposedAnswers == nil
		}},
	}
	for _, tc := range cases {
		parsed, err := Parse([]byte(`{"messages":[{"room":"r","body":"note",`+tc.fields+`}]}`), false)
		if err != nil || len(parsed.Messages) != 1 || !tc.check(parsed.Messages[0]) || len(parsed.Warnings) == 0 || !strings.Contains(strings.Join(parsed.Warnings, "|"), tc.warn) {
			t.Errorf("%s: parsed=%+v err=%v", tc.name, parsed, err)
		}
	}
	// A core fault still holds.
	if _, err := Parse([]byte(`{"messages":[{"room":"r","body":"note","ask":{"kind":"bad","text":"?"}}]}`), false); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "ask kind") {
		t.Fatalf("a bad ask kind was accepted for the wrong reason: %v", err)
	}
}

func TestResponseSchemaExplainsNonblockingChoices(t *testing.T) {
	if !strings.Contains(string(ResponseSchema), `"description":"For a nonblocking human response, set needs_attention true and offer 2-4 concrete choices; do not combine with ask or open_questions."`) {
		t.Fatal("proposed_answers guidance missing from response schema")
	}
	if len(ResponseSchema) > 4096 {
		t.Fatalf("response schema grew to %d bytes", len(ResponseSchema))
	}
}

func TestResponseSchemaExplainsBlockingAskOptions(t *testing.T) {
	if !strings.Contains(string(ResponseSchema), `"description":"For a blocking ask with known choices, include 2-8 concrete options; do not leave this empty."`) {
		t.Fatal("blocking ask guidance missing from response schema")
	}
	if len(ResponseSchema) > 4096 {
		t.Fatalf("response schema grew to %d bytes", len(ResponseSchema))
	}
}

func TestResponseSchemaExplainsFailedCommandHandoff(t *testing.T) {
	if !strings.Contains(string(ResponseSchema), `"description":"If a required command fails and prevents completion, hand off with outcome failed and explain the cause in the body."`) {
		t.Fatal("failed-command handoff guidance missing from response schema")
	}
	if len(ResponseSchema) > 4096 {
		t.Fatalf("response schema grew to %d bytes", len(ResponseSchema))
	}
}

func TestResponseSchemaExplainsVerifiedReplyTarget(t *testing.T) {
	if !strings.Contains(string(ResponseSchema), `"description":"Use a delivered note's no or message_id, or one verified with message_get; otherwise null. Never invent a number."`) {
		t.Fatal("verified reply target guidance missing from response schema")
	}
	if len(ResponseSchema) > 4096 {
		t.Fatalf("response schema grew to %d bytes", len(ResponseSchema))
	}
}

// An ask option that carries an approval marker must be the marker alone: the person's click posts the option as the answer, and the
// spawn gate reads only a line that is the whole marker. Prose beside the marker is refused here, when the ask is written, with the fix.
func TestAskOptionMixingMarkerWithProseIsRefused(t *testing.T) {
	for _, option := range []string{
		"approve-model tool=claude variant=default model=claude-opus-5-5 — start now",
		"Yes, approve-role role=reviewer",
		"approve-model tool=claude variant=docker model=claude-opus-5-5\napprove-role role=reviewer",
	} {
		raw, _ := json.Marshal(map[string]any{"messages": []any{map[string]any{"room": "r", "body": "ask", "ask": map[string]any{
			"kind": "question", "text": "Approve?", "options": []string{option, "Not now"}}}}})
		_, err := Parse(raw, false)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "put the marker alone in the option") {
			t.Fatalf("option %q: err=%v, want ErrInvalid naming the fix", option, err)
		}
	}
}

// A bare marker option is accepted, quoted values included, and so is an option with no marker at all.
func TestAskOptionBareMarkerIsAccepted(t *testing.T) {
	raw := `{"messages":[{"room":"r","body":"ask","ask":{"kind":"question","text":"Approve?","options":["approve-model tool=claude variant=docker model=claude-opus-5-5","approve-model tool=claude variant=docker model=\"Opus 5.5\"","approve-role role=reviewer standing=true","Not now: approve later"]}}]}`
	if _, err := Parse([]byte(raw), false); err != nil {
		t.Fatalf("bare marker options refused: %v", err)
	}
}
