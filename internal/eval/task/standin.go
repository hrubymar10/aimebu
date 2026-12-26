package task

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/goccy/go-json"
)

// The stand-in launcher is the harness the replay cases drive: an executable
// the driver writes into the case root and seeds as the case's launcher
// command, so the isolated server and supervisor deliver real turns to it
// through the ordinary room path. It answers --version the way a launcher
// probe expects, plays the scripted worker turns (the shell steps of a plan,
// then the plan's answer envelope as the final JSONL text the OpenCode
// adapter parses), and never reaches a provider: no paid call exists in it.
// A live run replaces the launcher row's command with a real harness and
// nothing else changes.

// StandInTurn is one scripted turn: the shell steps run in the worktree in
// order (the work the worker does), then the answer envelope the turn
// submits.
type StandInTurn struct {
	// Steps are run with sh -c in the worktree, in order. A failing step
	// ends the turn with a plain (no handoff) message naming the step and
	// its output tail.
	Steps []string
	// Messages is the turn's answer envelope: room messages, the last one
	// carrying the handoff when the turn hands off.
	Messages []AnswerMessage
}

// AnswerMessage is one message of a stand-in turn's answer envelope. The
// field set is what a turn's answer may carry; everything else stays unset.
type AnswerMessage struct {
	Room    string
	Body    string
	ReplyTo string
	Handoff bool
	Outcome string
}

// standInPlan is the JSON the generated script carries: the case's facts and
// one entry per turn, indexed by whether the turn resumed the session.
type standInPlan struct {
	Room     string           `json:"room"`
	Worktree string           `json:"worktree"`
	Main     string           `json:"main"`
	Head     string           `json:"head"`
	Session  string           `json:"session"`
	Turns    []standInTurnArc `json:"turns"`
}

type standInTurnArc struct {
	Steps    []standInStep   `json:"steps"`
	Messages []standInMarkup `json:"messages"`
}

type standInStep struct {
	Run string `json:"run"`
}

type standInMarkup struct {
	Room    string `json:"room"`
	Body    string `json:"body"`
	ReplyTo string `json:"reply_to,omitempty"`
	Handoff bool   `json:"handoff,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

// sessionPrefix is the native session handle the stand-in reports. The
// adapter takes the handle from the first event and resumes the second turn
// with it; one constant keeps the two turns one session.
const sessionPrefix = "ses_taskreplay"

// WriteStandIn writes the stand-in launcher script for one case. turns are
// the scripted turns in order: the first turn a fresh session plays, the
// second (when the case has a review round) a resumed one. The path is the
// launcher command the case's launcher row names; it must be absolute and
// hold no space, the way a launcher command must.
func WriteStandIn(path string, room, worktree, main, head string, turns []StandInTurn) error {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) {
		return fmt.Errorf("the stand-in path must be an absolute clean path: %q", path)
	}
	if len(turns) == 0 || len(turns) > 2 {
		return fmt.Errorf("a stand-in case carries one or two turns, got %d", len(turns))
	}
	plan := standInPlan{
		Room:     room,
		Worktree: worktree,
		Main:     main,
		Head:     head,
		Session:  sessionPrefix,
	}
	for _, turn := range turns {
		arc := standInTurnArc{Steps: []standInStep{}, Messages: []standInMarkup{}}
		for _, step := range turn.Steps {
			arc.Steps = append(arc.Steps, standInStep{Run: step})
		}
		for _, m := range turn.Messages {
			arc.Messages = append(arc.Messages, standInMarkup{
				Room: m.Room, Body: m.Body, ReplyTo: m.ReplyTo,
				Handoff: m.Handoff, Outcome: m.Outcome,
			})
		}
		plan.Turns = append(plan.Turns, arc)
	}
	spec, err := json.MarshalIndent(plan, "", " ")
	if err != nil {
		return err
	}
	script := "#!/usr/bin/env node\n" +
		"'use strict';\n" +
		"const plan = " + string(spec) + ";\n" +
		standInBody
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		return err
	}
	return nil
}

// standInBody is the script's fixed part: the version probe, the stdin
// drain, the turn's steps and the JSONL the adapter parses. Each step's
// output is captured, not streamed, so nothing a step prints can enter the
// JSONL stream the adapter parses; a step that fails ends the turn with a
// plain message that carries the step's output tail, so a red case names
// its reason instead of hanging or pretending.
const standInBody = `
const args = process.argv.slice(2);
if (args[0] === '--version') {
  process.stdout.write('standin-replay 1.0.0\n');
  process.exit(0);
}
const spawn = require('child_process').spawnSync;
spawn('cat', [], { stdio: ['inherit', 'ignore', 'ignore'] });
const resumed = args.includes('-s');
const arc = plan.turns[resumed ? 1 : 0] || plan.turns[plan.turns.length - 1];
let failed = '';
let failureTail = '';
let stepLog = '';
for (const step of arc.steps) {
  const done = spawn('/bin/sh', ['-c', step.run], { cwd: plan.worktree, stdio: ['ignore', 'pipe', 'pipe'], encoding: 'utf8' });
  if (done.status !== 0) {
    failed = 'step failed with exit ' + done.status + ': ' + step.run;
    failureTail = ((done.stdout || '') + '\n' + (done.stderr || '')).trim();
    if (failureTail.length > 600) {
      failureTail = failureTail.slice(failureTail.length - 600);
    }
    break;
  }
  const out = (done.stdout || '').trim();
  if (out !== '' && out.length < 200) {
    stepLog = (stepLog === '' ? '' : stepLog + '\n') + out;
  }
}
const messages = failed === ''
  ? (stepLog === '' ? arc.messages : [{ room: plan.room, body: 'Step evidence:\n' + stepLog }].concat(arc.messages.slice(0, -1), [{ ...arc.messages[arc.messages.length - 1] }])
    )
  : [{ room: plan.room, body: 'A scripted step failed: ' + failed +
       (failureTail === '' ? '' : '\nIts output tail:\n' + failureTail) }];
const envelope = { messages: messages };
const ts = Date.now();
const session = plan.session;
const line = (event) => process.stdout.write(JSON.stringify(event) + '\n');
line({ type: 'step_start', timestamp: ts, sessionID: session, part: { id: 'p1', type: 'step-start' } });
line({ type: 'text', timestamp: ts, sessionID: session, part: { id: 'p2', type: 'text', text: JSON.stringify(envelope) } });
line({ type: 'step_finish', timestamp: ts, sessionID: session, part: { id: 'p3', type: 'step-finish', reason: 'stop', tokens: { input: 100, output: 40, reasoning: 0, cache: { read: 0, write: 0 } }, cost: 0 } });
`
