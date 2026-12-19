package prompt

import (
	"strings"
	"testing"
)

func TestQuietHoursGuidanceHasNoRepositoryPath(t *testing.T) {
	for _, path := range []string{"scripts/", ".sh"} {
		if strings.Contains(quietHours, path) {
			t.Errorf("quiet-hours guidance includes repository path %q", path)
		}
	}
}

func TestBuildOrdersSharedSentencesAroundTheDeltas(t *testing.T) {
	t.Parallel()
	got := Build(Deltas{Opening: "OPEN.", Role: "ROLE.", Attachments: "ATT.", Output: "OUT.", Ack: "ACK.", Closing: "CLOSE."})
	order := []string{"OPEN.", "Use context.you_are", "ROLE.", "Input note attachments are files; ATT.", "A note retry_notice", "OUT.", "Use either proposed_answers", "After spawning an agent", "ACK.", "Toward people: don't narrate.", "A lead with a completed review", "CLOSE."}
	last := -1
	for _, part := range order {
		at := strings.Index(got, part)
		if at <= last {
			t.Fatalf("%q is missing or out of order in %q", part, got)
		}
		last = at
	}
	if strings.Contains(Build(Deltas{Opening: "OPEN.", Attachments: "ATT.", Output: "OUT.", Ack: "ACK.", Closing: "CLOSE."}), "ROLE.") {
		t.Fatal("an empty role must leave its sentence out")
	}
	if strings.Contains(Build(Deltas{Opening: "A", Attachments: "B", Output: "C", Ack: "D", Closing: "E"}), "  ") {
		t.Fatal("an empty role must not leave a double space")
	}
}

func TestEveryPromptTellsAnAgentToAnswerHumans(t *testing.T) {
	t.Parallel()
	got := Build(Deltas{Opening: "O", Attachments: "A", Output: "U", Ack: "K", Closing: "C"})
	for _, want := range []string{"Toward people: don't narrate.", "give commands for a person ready to paste into their shell;", "When a person addresses you directly (mention, a reply to your message, a DM), always respond: answer if there is anything to say, otherwise react."} {
		if !strings.Contains(got, want) {
			t.Fatalf("the shared prompt lost %q", want)
		}
	}
}

// An agent answering a message links its answer to it, is told what the note it got answers, and never drops a direct address.
func TestPromptsAskForReplyLinksAndNoSilentDrop(t *testing.T) {
	t.Parallel()
	got := Build(Deltas{Opening: "O", Attachments: "A", Output: ReturnOneObject(false), Ack: "K", Closing: "C"})
	for _, want := range []string{
		"When your message answers a delivered message, set reply_to to its no; a reply joins that message's conversation.",
		"in_reply_to shows the message it replies to and conversation the message its conversation started with",
		"Use only a no or message_id actually present in a delivered note or verified with message_get; never invent or infer a number.",
		"If there is no verified message to answer, set reply_to:null.",
		"If only a run_command job remains and its completion will wake you, return an empty messages array; do not send a waiting update.",
		"If no one addressed you and no response or report is due, return an empty messages array.",
		"Never leave them without any sign you saw it.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("the prompt lost %q", want)
		}
	}
	if len(got) > 8192 {
		t.Fatalf("shared prompt grew to %d bytes", len(got))
	}
	if strings.Contains(ReturnOneObject(false), "Use reply_to") || strings.Contains(got, "thread_root") {
		t.Fatalf("reply_to is listed among the optional fields again, or the prompt asks for thread_root: %s", got)
	}
}

func TestHumanResponseNamesTheChoiceCount(t *testing.T) {
	t.Parallel()
	if got := HumanResponse("short choices"); !strings.Contains(got, "proposed_answers to 2-4 short choices") || strings.Contains(got, "%s") {
		t.Fatal(got)
	}
	if got := HumanResponse("choices"); !strings.Contains(got, "proposed_answers to 2-4 choices") {
		t.Fatal(got)
	}
}

func TestNonblockingChoicesGuidanceFitsPrompt(t *testing.T) {
	got := Build(Deltas{Opening: "O", Attachments: "A", Output: HumanResponse("choices"), Ack: "K", Closing: "C"})
	for _, want := range []string{"needs_attention:true and proposed_answers to 2-4 choices", "do not combine them with ask or open_questions"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if len(got) > 8192 {
		t.Fatalf("shared prompt grew to %d bytes", len(got))
	}
}

func TestBlockingAskOptionsGuidanceFitsPrompt(t *testing.T) {
	got := Build(Deltas{Opening: "O", Attachments: "A", Output: HumanResponse("choices"), Ack: "K", Closing: "C"})
	if !strings.Contains(got, "A blocking ask with known choices must include 2-8 concrete options; do not leave options empty.") {
		t.Fatal("blocking ask guidance missing")
	}
	if len(got) > 8192 {
		t.Fatalf("shared prompt grew to %d bytes", len(got))
	}
}

func TestFailedCommandHandoffGuidanceFitsPrompt(t *testing.T) {
	got := Build(Deltas{Opening: "O", Attachments: "A", Output: "U", Ack: "K", Closing: "C"})
	if !strings.Contains(got, `If a required command failed and the task cannot be completed, report that failure with handoff:true, outcome:"failed", and the cause in the body.`) {
		t.Fatal("failed-command handoff guidance missing")
	}
	if len(got) > 8192 {
		t.Fatalf("shared prompt grew to %d bytes", len(got))
	}
}

func TestOverridesReplaceOnlyTheirSentenceAndFallBack(t *testing.T) {
	t.Parallel()
	d := Deltas{Opening: "O", Attachments: "A", Output: "OUT", Ack: "K", Closing: "C"}
	shipped := Build(d)
	got := BuildWith(d, map[string]string{"mentions": "  MY MENTIONS  ", "tail": "", "human_reply": "   ", "output": "ignored", "unknown": "x"})
	if !strings.Contains(got, "MY MENTIONS") || strings.Contains(got, "After spawning an agent") {
		t.Fatalf("the override replaces its sentence: %q", got)
	}
	for _, kept := range []string{"A lead with a completed review", "Toward people: don't narrate.", "OUT", "K", "C"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%q must survive: an empty, blank or unknown override changes nothing", kept)
		}
	}
	if strings.Contains(got, "ignored") || strings.Contains(got, "  ") {
		t.Errorf("an unknown slot is never used, and no double space appears: %q", got)
	}
	if BuildWith(d, nil) != shipped || BuildWith(d, map[string]string{}) != shipped {
		t.Fatal("no overrides gives the shipped bytes")
	}
}

func TestEverySlotIsOverridableAndOrdered(t *testing.T) {
	t.Parallel()
	d := Deltas{Opening: "O", Attachments: "A", Output: "OUT", Ack: "K", Closing: "C"}
	overrides := map[string]string{}
	for _, slot := range Slots() {
		if slot.Default == "" || slot.Title == "" || !ValidSlot(slot.Key) {
			t.Fatalf("incomplete slot %+v", slot)
		}
		overrides[slot.Key] = "<<" + slot.Key + ">>"
		if !strings.Contains(Build(d), slot.Default) {
			t.Errorf("slot %s default is not in the shipped prompt", slot.Key)
		}
	}
	got := BuildWith(d, overrides)
	last := -1
	for _, slot := range Slots() {
		at := strings.Index(got, "<<"+slot.Key+">>")
		if at <= last {
			t.Fatalf("slot %s is missing or out of order", slot.Key)
		}
		last = at
		if strings.Contains(got, slot.Default) {
			t.Errorf("slot %s default survived its override", slot.Key)
		}
	}
	if ValidSlot("output") || ValidSlot("") || ValidSlot("opening") {
		t.Error("the output contract and adapter parts are not slots")
	}
}

func TestForContextReadsPromptOverrides(t *testing.T) {
	t.Parallel()
	d := Deltas{Opening: "O", Attachments: "A", Output: "OUT", Ack: "K", Closing: "C"}
	shipped := Build(d)
	for _, context := range []string{"", "{", `{"role_body":"x"}`, `{"prompt_overrides":{}}`, `{"prompt_overrides":null}`, `{"prompt_overrides":"nope"}`} {
		if got := ForContext(d, shipped, []byte(context)); got != shipped {
			t.Errorf("context %q should give the shipped prompt", context)
		}
	}
	got := ForContext(d, shipped, []byte(`{"role_body":"r","prompt_overrides":{"tail":"MY TAIL"}}`))
	if !strings.Contains(got, "MY TAIL") || strings.Contains(got, "A lead with a completed review") {
		t.Errorf("the context's override is applied: %q", got)
	}
}

func TestWithoutOverridesDropsOnlyThatKey(t *testing.T) {
	t.Parallel()
	got := WithoutOverrides([]byte(`{"role_body":"x","prompt_overrides":{"tail":"t"},"rooms":[1]}`))
	if string(got) != `{"role_body":"x","rooms":[1]}` {
		t.Fatalf("stripped: %s", got)
	}
	for _, same := range []string{`{"role_body":"x"}`, `not json`, ``} {
		if got := WithoutOverrides([]byte(same)); string(got) != same {
			t.Fatalf("%q must come back untouched: %q", same, got)
		}
	}
}

// Only a dispatcher's output contract names expects_replies; a worker's contract omits it entirely.
func TestReturnOneObjectRoleSchemas(t *testing.T) {
	worker := ReturnOneObject(false)
	dispatcher := ReturnOneObject(true)
	if strings.Contains(worker, "expects_replies") {
		t.Fatalf("worker prompt mentions expects_replies: %q", worker)
	}
	if !strings.Contains(dispatcher, "expects_replies") || !strings.Contains(dispatcher, "distinct addressed agent IDs") {
		t.Fatalf("dispatcher prompt lacks expects_replies guidance: %q", dispatcher)
	}
}
