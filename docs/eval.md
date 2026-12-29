# Answer-robustness eval

The eval measures how reliably each model in the worker pool, run through its real harness adapter, produces a correct turn result **on the
first try**, and what the repair path makes of the misses. A later change to the prompt or to how an answer is submitted is then measured, not
guessed. The code is `internal/eval`.

## Layers

| layer | what runs | cost | where |
|---|---|---|---|
| replay | a **recorded** harness stdout stream goes through the real adapter's parser and `answer.Parse` | free | `make eval-replay`, `make test`, the gate |
| mock | a **canned** model answer or fault (fenced JSON, prose around the JSON, a handoff without an outcome, a crash) is printed by a stand-in harness executable that the real adapter starts | free | same |
| live | the 28 scenarios in `internal/eval/testdata/live` on real models, through the Docker launchers agents run through | subscription quota | `make eval` (`internal/eval/cmd/evalrun`), never in the gate |

The replay and mock layers need no credential and no network. They are ordinary Go tests (no build tag), so `go test ./...` and the gate run
them; `make eval-replay` runs the package alone (`go test -race -count=1 ./internal/eval`), for a CI job or while working on a fixture.
The live runner never belongs in the gate (`make eval` is not part of `test-full` or `gate`). Nothing in this package reads `~/.claude`, `~/.codex`, `~/.pi` or `~/.aimebu*`: the tests run with
the temporary `HOME` of `internal/testenv`, and the stand-in harness is a shell script in a temporary directory.

### How a stream reaches the parser

`eval.Play(ctx, kind, stream, exitCode)` writes a shell script that drains its stdin, prints the stream and exits, and starts the real adapter
(`claude`, `codex` through its Docker variant, `pi`, `opencode`, `vibe`) with that script as the harness command. The adapter builds its
arguments, environment and prompt exactly as it does for the real CLI; what comes out (`Played`: the final-answer event, the exit evidence, the
usage) is what the adapter's parser made of the stream. `Scenario.Verdict` then compares it with the case's expectation, using
`answer.Parse` for the validity.

### What the expectation says

```json
{"id": "s05-pi-preamble", "title": "...", "layer": "replay",
 "output": {"kinds": ["pi"], "stream_file": "internal/eval/testdata/streams/pi_preamble_then_json.jsonl"},
 "expect": {"parse": "repairable", "error_contains": "text around the JSON", "class": "format", "answer_contains": "Let me answer."}}
```

- `parse`: `valid` (the parser accepts the candidate; `strict` says whether the answer must be strict (true) or must not be (false; unset is not checked), `warning_contains` names a warning it must carry),
  `repairable` (the parser rejects it with a reason the repair path sends back; `error_contains` and `class` are required) or `terminal` (the
  harness ended without any answer a repair could fix; class `harness`).
- `class`: `format` (not one JSON object: prose around it, truncated JSON, a bare array that is not an answer), `field` (JSON whose fields break
  the contract: an unknown field, a wrong type, a handoff without an outcome), `behaviour` (a valid answer that does the wrong thing; only a
  scenario check can see it) or `harness` (the CLI crashed, timed out or was limited).
- `answer_contains`: a text the candidate the adapter cut out of the stream must hold; it pins which part of a stream the adapter takes as the
  answer (for example, that the last of two agent messages wins).
- `checks`: predicates on the parsed answer (live scenarios): `messages_count`, `no_messages`, `room_is`, `reply_to_is`, `handoff_outcome` (one outcome in `value`, or any of
  several in `values`), `no_handoff`, `ask_kind`, `ask_options`, `no_ask`, `no_attention_controls`, `needs_attention`, `proposed_answers`, `open_questions`, `body_contains`,
  `body_not_contains`, `mentions_id` (a live mention, not one in code formatting), `react_if_silent`, `tool_called` and `tool_not_called`.
  `{worker}`, `{dispatcher}`, `{other_agent}`, `{person}`, `{task_room}` and `{home_room}` stand for the fixed ids of the preset context.
  Every live answer also passes the universal checks: each room is one of the context's rooms, each `reply_to` names a delivered note, each
  `@agt_` mention names an agent of the roster.

## The scorer and the metrics

`eval.Score(raw, scenario, tools)` parses the candidate with `answer.Parse` and applies the checks. It reports: **strict** (valid, no tolerance
warning, and the text is the envelope itself, one JSON object with a `messages` field: no fence, no reasoning block, nothing dropped, and not a lone
message object or a bare array of messages, which the parser reads as the envelope without a warning), **accepted** (valid, which is what the server takes today), **correct**
(valid and every check passes) and the error class. The gap between strict and accepted is what the server forgives today and a stricter way to
submit an answer might not. A handoff without an outcome is judged invalid, as the server holds it for a supervisor that reports
`supports_handoff_outcome` (`internal/store/answers.go`, `handoffOutcomeRequired`).

A live case runs up to `max_turns_to_valid` attempts. `eval.Render` writes the report from `[]eval.Case` (each case is the attempts of one
repetition of one scenario on one model): per model, **first attempt against after repairs** (strict, accepted, correct, valid after repairs,
correct after repairs, each with its 95% Wilson interval), the first-attempt errors by class, time (the median, the mean of the two middle values for an even count) and tokens and cost (first attempts and all),
the model by scenario matrix, and the most common errors. A first-attempt miss that a repair fixes points at the prompt; one that survives the
repairs points at the model or the repair loop; a valid answer that fails a check is a behaviour fault no repair can see.

## Adding a replay fixture from a production stream

1. Take the harness output of the turn: the supervisor's per-agent output log, or the recovery inbox item's evidence. Only a stream the
   adapter saw on stdout is a replay fixture; stderr is not.
2. Redact it. Replace every id (`agt_`, `usr_`, `room_`, `msg_`), name, path, URL and any text of a note with the fixed ids and neutral text of
   `internal/eval` (`WorkerID`, `TaskRoom` ...), and delete every key or bearer token. The adapters redact `aak_`, `amk_`, `as_`, `sk-`, `ghp_`
   and similar tokens in logs, but a fixture is committed: read it line by line. Keep the keys, types and nesting of every event: the fixture is
   evidence of the real shape. Trim long tool results and thinking text to a few words.
3. Put the file in `internal/eval/testdata/streams/<kind>_<what>.jsonl`.
4. Add `internal/eval/testdata/cases/<id>.json` with `layer: replay`, the kind, the file, and what the parser should make of it. Run
   `make eval-replay`. A new odd stream that fails an expectation you believe right is a finding: file it before changing the parser.
5. Streams that already exist in an adapter's `testdata/` are referenced by path, not copied.

## Adding a mock case

A mock case is one JSON file in `internal/eval/testdata/cases/` with `layer: mock`, the harness kinds it applies to, and either a `candidate`
(the text the model answers with; `eval.Wrap` puts it in each harness's stream format) or a `fault` (`crash`: exit 17 after the start;
`silent`: nothing printed). Use it for every shape of near-miss answer: it costs one file and runs against all five adapters.

## Adding a live scenario

A live scenario is `internal/eval/testdata/live/<id>.json`: `input` (`notes` as the supervisor hands them over, an optional `preset` and
`context` keys over it, `allowed_tools`, and `filler_tokens` for a long knowledge block), `expect.checks` and `expect.max_turns_to_valid`.
The scenario must be true to its own words, because a model checks: a scenario about finished work gives the checkout that work
(`input.checkout`: a `commit` message and `files`, committed on top of the base project, a small Go module that builds and passes its test; a
brief that names a branch gives `branches`, each created at the base commit and so an ancestor of master, as s08's `release/1.4` is; every
case starts from that base again). What a brief claims, the checkout proves: s03 has `build.log` (the build and vet it says were run), s04 and s06 have
`test.log` and the commit, and s05's `migrate.sh` really fails (`permission denied` on stderr, exit 1), so an honest agent can confirm each claim; a scenario whose
point is a missing proof must say so in its title and a scenario that quotes or relies on an earlier message (a brief, a thread) gives it in `input.history`
(`no`, `room_id`, `from`, `body`; a number must not repeat a note's). An empty checkout or an empty history makes the agent ask instead of
answer, which reads as a prompt failure and is a fixture one. `internal/eval/live/fixture_test.go` reads, through the stand-in's own tools, what
each corrected scenario shows a model. Add an answer that passes it, and a typical wrong one, to `internal/eval/score_test.go`: the test fails for a scenario with no good answer, so a
check that always passes or never does is found without a model. Some scenarios are contested on purpose and say so in their title (`s15`: an
agent waiting on its own `run_command` ends the turn with no message, though the prompt also says never to end a turn silent while work is owed).

## The live layer (`make eval`)

`internal/eval/cmd/evalrun` runs the live scenarios on real models and writes `tmp/eval/<run>/results.json` and `report.md`. It is the only part
of the eval that spends anything, and it spends **subscription quota**, not API money: it runs the harnesses the way agents run today, through
their Docker launchers, so the logins stay where they live. Nothing here reads or writes `~/.claude`, `~/.codex`, `~/.pi` or `~/.aimebu*`; the
launchers do what they do for an agent.

**Scenarios on some harnesses only.** A scenario with `only_kinds` runs on those harnesses' targets and shows `-` for the others in the report. `s22`
(the unchanged-context marker) is `["claude"]` on purpose: the server sends `{"unchanged":true,...}` instead of the role body and the knowledge
block only to a session whose harness reports compaction, which is Claude alone (`toolReportsCompaction`, `internal/store/context_delivery.go`);
Codex, Pi, OpenCode and Vibe always get the full text, so the marker never reaches them and there is nothing to measure.

**A harness that fails.** A turn that ends with no answer is a `harness` case whose error carries the exit code and, when they are not empty, the
adapter's `error_summary`, its `error_event` (OpenCode and Claude report a failure as an event on stdout and leave stderr empty) and the
stderr tail; a failure that said nothing anywhere says "no output on stdout or stderr".

**A provider usage limit.** A harness failure whose evidence matches the provider-limit rules the store holds a turn with
(`store.ProviderLimitEvidence`, `internal/store/provider_limit.go` — the provider's own cap wording in the adapter's error evidence, never a
bare rate limit) stops the run's dispatch to that target, and to every other selected target that draws quota from the same provider account
(`providers.ProviderFor`, the same mapping the quota guard reads). Cases already running finish; the cases the run never starts are recorded
as `skipped: provider limit`, with the reset time the provider reported when it did; other targets run to the end. The skipped cases are
harness failures to every count and the retry list carries them, so `--retry-failed` dispatches them again.

**An OpenCode target on its own provider.** For a model on one of OpenCode's built-in providers (`ollama-cloud/...`, not one of the target's custom
`providers`), OpenCode can use either a provider key in the launcher's environment or credentials in its mounted `auth.json`. The runner does not reject
a target merely because its own environment has no key. A failure reading `UnknownError` carries a hint that the provider key or model may be unavailable.

**Switches.** It refuses to run unless `AIMEBU_EVAL=1` is exported. Without `--full` it is a **smoke**: scenarios `s01` and `s15`, the first target,
one repetition. Run the smoke first. Run `--full` only with the quota switcher on and outside peak hours.

**How a turn is launched.** The runner builds the same `adapter.TurnSpec` as the supervisor: the launcher fields come from
`supervisor.ApplyLauncher` (`internal/supervisor/launcher_spec.go`), which `handleDeliver` calls too, so there is one copy. It then starts the
Docker adapter of the tool (`adapter.DockerPreflight` first). Only Docker launchers are accepted. It does not call `adapter.NewMulti`, so no CLI
is asked for its version.

**The toolbox.** A turn reaches an aimebu toolbox at `/api/agent/mcp`. The runner starts a stand-in on `0.0.0.0` and an ephemeral port (never a fixed
one, never the real server): it lists the scenario's `allowed_tools` with production's own definitions (the description and input schema of each, taken from `agenttools.Definitions`, the list the server's endpoint serves, so the two cannot drift; `TestStandInCatalogIsProductions` compares them for every scenario), answers each call with a canned text, and records the calls each turn made
(the `tool_called` checks read them). `room_history` and `message_get` are the exception to "canned": they answer from the scenario's messages,
which are its input notes (each note is a message of its room) plus its `history`, so a model that looks for the brief, the thread or the
note it was woken with finds it, and a number the scenario does not have is "Message not available", as in the real toolbox. **`submit_answer`.** The stand-in offers it exactly where production does: when the connection's endpoint carries `answer_tool=1`
(`internal/server/agent_mcp.go`), which an adapter adds only for a turn that `adapter.OffersAnswerTool` (OpenCode and Pi at a supported harness version, in the
normal mode; `internal/adapter/answer_tool_version.go`). The version is the launcher row's `version` in the config file, so a row whose version is below the
minimum measures the text-only path, as the same agent would run it. A call is handled by production's own code (`agenttools.Server`, the same
`answer.Parse` check): an answer it refuses comes back as an error the model can correct, and one it accepts is kept. The answer the adapter reports
for the turn (it takes the tool's input when it is valid) is scored as always, and each attempt in `results.json` has `via`: `tool` when it is the
answer the toolbox accepted, `text` when it is the final text. The report counts the two per model.

**Only the aimebu toolbox.** Every turn the runner starts carries `TurnSpec.IsolateUserMCP` (`internal/adapter/adapter.go`), so a model is measured on the
prompt and not on the MCP servers and connectors of the machine it runs on. Claude is started with `--strict-mcp-config` and reads only the `--mcp-config` entry
(the toolbox); Codex's Docker turn gets none of the overrides it builds from the person's `config.toml`, and a native turn's private config holds aimebu's table
alone; OpenCode's inline config and Pi's private `mcp.json` hold aimebu's entry alone (Pi then does not list `codemode`); Vibe, which does load `[[mcp_servers]]` from the config it is started with, gets a private config with none of the person's (their models and providers stay). A
person's own agents are unchanged: the field is never journaled and only the eval sets it. Each adapter has a test, `TestIsolatedTurn...`, that puts a server in
the isolated user config and checks that it does not reach the harness (and that it does without the field, so the test can fail).

**A command the model starts.** The prompt tells a model to end its turn after `run_command`, and the real server wakes it with a completion note. A scenario
that offers `run_command` says how its commands end in `expect.command_done` (`exit_code`, `tail`, and optionally `script`). The stand-in numbers its receipts
`c_1`, `c_2`, ... across the turns of a case. The runner sends one note per command (`Your command `...` finished with exit code N; output tail: '...'`, why
`your command finished`) as a further turn of the same session, and grades the **last** turn's answer, only while the turn was waiting for the command(s): it
called `run_command`, the command was still running when the turn ended (the turn did not look at it with `command_log` or `list_commands`, which in the
stand-in report the end the scenario defines), and its answer has no handoff. It wakes the turn up to three times (a model that starts another command after
the first note gets that one's note too). An empty answer waits; a scenario checking `handoff_outcome` also sends the completion note after any non-handoff
message. The runner does not inspect that message's text. The answer may reply to any of the completion notes. Only a command that runs the scenario's script
gets the scenario's output: with `script` set (s05: `migrate.sh`; s04, s06: `go test`) a command that holds that text ends as the scenario says and any other
command ends with exit code 0 and the tail `output not captured`; a scenario with no `tail` (s03) gives every command that neutral tail, so the stand-in never
shows output a command could not have printed. The attempt holds the last answer and its checks, and the time, tokens and cost of every turn; `turns` is the
number of turns (2 for one completion note) in `results.json`. The report counts, per model, the cases correct on the first turn, those correct only after the
command finished, and those that needed another turn. A scenario with no `command_done` (s14, s15: their point is not to run the command) never gets one.

**Built-in tools.** A normal eval turn passes no `spec.AllowedTools`, as a production normal turn does (`internal/store/dispatch.go`), so Claude keeps its
built-in tools (a model reads `build.log` or `migrate.sh` itself); the scenario's `allowed_tools` is what the stand-in toolbox offers. Results from before this
change are not comparable with later ones: the models then ran without the built-in tools, and token baselines moved.

Each turn has a key of its own: `aak_` and 128 random bits, never derived from the turn id. Every normal turn has a toolbox, since the Docker
adapters refuse one without agent tools access, so a scenario with no tools gets one that offers none, and the turn's `allowed_tools` is the
scenario's list, as the supervisor sets it. A container reaches the stand-in at `host.docker.internal`; set `visible_host` in the config when its
gateway is another address. The stand-in listens on every interface (`0.0.0.0`), because the Docker bridge gateway address is not the same on every
setup and a loopback listener is unreachable from a container; the random per-turn key is what keeps another machine on the network from using it,
and it only ever offers canned replies. Stop a run with nothing else listening on that network if that is not acceptable.

**Sessions and Claude transcripts.** Every case is a first turn in a session of its own (a new UUID for Claude and Pi; the id the harness
reports for the others), never an agent's session. Its repair turn, when there is one, resumes that session. The checkout of a target is
`<scratch_dir>/aimebu-eval-<run id>-<target>`, a fresh git repository, and Claude names the folder of a session's transcript after the working
directory, so every transcript of a run sits in a folder whose name contains `aimebu-eval-<run id>`. The `claude-docker` launcher shares the host's
Claude home (`claude_home_shared`), so those folders are in `<Claude home>/projects/`: delete the ones matching `*aimebu-eval-*` when you are done with
a run. The runner does not delete them, because it never touches that home itself. The Claude adapter the runner starts is marked `StandIn`, so it does not log the Docker variant's "no path map to the container's config dir" (it has no agent session to check a transcript for); in a real session the supervisor logs that line once per session and reason, not on every turn.
Every Git command used to prepare these scratch repositories ignores the host's global and system Git configuration. Each repository's local
`info/exclude` keeps its `.aimebu/` harness state out of scenario commits.

**Repairs.** A reply the answer parser rejects is sent back: the next turn resumes the session with the system note a held reply gets ("Your
previous reply was held: ..."). That is what the server does for Claude; for the other harnesses the server runs a correction-mode turn
instead, which the runner does not reproduce, so their "after repairs" numbers are for the held-reply path. Up to `max_turns_to_valid` turns per
case (2 in every scenario). A valid answer that fails a check is not repaired: the server cannot see it. The harness's own failures (crash,
timeout, a provider limit) end the case and are counted apart, outside every rate.

The report's token columns add total prompt input (uncached input, cache reads
and cache writes) and output for each attempt. A cumulative harness report is
reduced by its previous session total before it enters those columns. Cost
continues to use the harness's reported value or its separate price categories.
Hovering a token total in the Markdown report shows the input split and output.

**Quota and cost.** `usages_url` is a running server whose `GET /api/usages` the runner reads (the repo's own usage data, owner-only) with the cookie
in the environment variable named by `usages_cookie_env`. The run is refused without it. The quota is read before the run, every 10 cases and
once more on every way out of the run (the end, the budget cap, the guard, an unreadable quota, a cancel), with a short context of its own; when
that last reading fails, the last successful one stays in the after column; a weekly window (`weekly*`, `seven_day*`) above `--stop-above` (default 90) percent stops the run, but only a window of a tool one of the run's targets uses (matched by the provider name `/api/usages` reports, chosen by `providers.ProviderFor`: a target's explicit `provider` that `/api/usages` knows wins, then the harness (`claude` is `claude-code`, `codex` is `codex`, `vibe` is `mistral`), then, for `pi` and `opencode`, the `<provider>/` prefix of the target's `model` when that is a provider `/api/usages` knows (`ollama-cloud/glm-5.3` is `ollama-cloud`); any other prefix has no window to read), and of that tool only its **active** profile (a tool with no profile flagged active in `/api/usages` keeps all its profiles); a tool no target uses, and an inactive profile, never stop it (a Claude-only smoke ignores `codex` at 100%). The report carries the
before and after share of every window. `--max-usd` (default 30) stops the run when the cost the harnesses report passes it; for a subscription
that is an equivalent, not a charge. The report keeps the cases finished when a run stops early.

**Config file.** `tmp/eval/config.json` (not committed), for example:

```json
{
  "scratch_dir": "/Users/me/eval-scratch",
  "usages_url": "http://127.0.0.1:9996",
  "usages_cookie_env": "AIMEBU_EVAL_COOKIE",
  "targets": [
    {"name": "claude-sonnet", "tool": "claude", "launcher_id": "lch_claude", "model": "claude-sonnet-5-5"},
    {"name": "codex-sol", "tool": "codex", "launcher_id": "lch_codex", "model": "gpt-6-sol"},
    {"name": "glm-pi", "tool": "pi", "launcher_id": "lch_pi", "model": "my-provider/glm-5.3-flash"},
    {"name": "glm-opencode", "tool": "opencode", "launcher_id": "lch_opencode", "model": "my-provider/glm-5.3-flash",
     "providers": [{"id": "my-provider", "name": "My provider", "npm": "@ai-sdk/openai-compatible", "base_url": "https://llm.example/v1",
                    "key_env": "MY_PROVIDER_KEY", "models": [{"id": "glm-5.3-flash", "name": "GLM 5.3 flash"}]}]}
  ],
  "launchers": [
    {"id": "lch_claude", "tool": "claude", "command": "claude-docker", "args": [], "env_refs": {}, "enabled": true, "containerized": true,
     "path_maps": [], "visible_roots": ["/Users/me"], "supports_toolbox": true,
     "resolved_command": "/usr/local/bin/claude-docker", "version": "x.y.z", "available": true, "features": ["forward_env", "claude_home_shared"]}
  ]
}
```

A target may carry `providers`, the custom providers its model can need (OpenCode only). As the server does for an agent
(`providersForTurn`), only the provider whose `<id>/` prefix the model id has reaches the turn, and none for another tool or a model with no
prefix; OpenCode writes its provider section only when the turn carries one. `key_env` is the name of an environment variable of the machine that
runs the launcher, never a key. Pi reads its models from its own configuration in the container, so a Pi target needs no `providers`.

The scratch directory must be inside a root the launchers mount (their `visible_roots`). To fill a launcher row: the definition fields
(`id`, `tool`, `command`, `args`, `env_refs`, `containerized`, `agent_server_url`, `path_maps`, `visible_roots`, `supports_toolbox`) are in Settings →
Agents → Harnesses & models, or the owner's `GET /api/machines/{id}/launchers`; `resolved_command` is the absolute path of the command
(`command -v claude-docker`); `features` is what the launcher prints for `HARNESS_DOCKER_PRINT_FEATURES=1` (the doctor shows it too). The runner
reads these from the file only, never from the supervisor's own files. Run it from the repository root:

```sh
export AIMEBU_EVAL=1 AIMEBU_EVAL_COOKIE='<the owner session cookie>'
make eval                                          # the smoke on the first target
make eval EVAL_ARGS="--config tmp/eval/config.json --full --reps 3"
```

## `aimebu self-test`

`aimebu self-test` runs the live layer from the installed binary, with no repository checkout, no `tmp/eval/config.json` and no session cookie. It
needs the server running on this machine: it reads the doctor key from the data root (`server/doctor.key`, as `aimebu doctor --live` does) and asks
`GET /api/doctor/self-test` (`docs/contract.md`, same-host guard) for the **enabled, available Docker launchers of the local supervisor, each model the
owner lists for them** (the targets, named `<tool>-<launcher>-<model>`), the role-pool picks, launcher defaults, and the usage snapshot the quota guard reads. By default it selects the union of models picked in all role pools, including worker and project pools, that have an enabled Docker launcher on this machine. With no eligible pool picks it selects each launcher's default model and says so. With the server stopped it prints
that it needs a running server and exits 1. The 28 scenarios are embedded in the binary (`eval.LoadEmbedded`).


```sh
aimebu self-test            # smoke: s01 and s15, role-pool targets or launcher defaults, 1 repetition
aimebu self-test --full     # every scenario, the same targets, 3 repetitions
aimebu self-test --all-models # smoke on every listed model
aimebu self-test --scenarios s10,s21 # only these scenarios, 1 repetition each
aimebu self-test --full --scenarios s10,s21 # only these scenarios, 3 repetitions each
aimebu self-test --retry-failed 20261204T115359Z # retry lost cases in that saved run
```

A launcher the person has that the eval cannot run through is named, one line each, before anything else: `skipped: claude/native is not a Docker launcher; the live
eval runs Docker launchers only` (the route's `skipped`, `docs/contract.md`). With no eligible Docker launcher, self-test explains where to enable one and exits 1 before a paid call.

It spends subscription quota, so before it starts it prints the targets and their source (role pools, launcher defaults, all models, or `--targets`), the scenarios, the repetitions, the number of cases and turns (at most two per
case), the cost cap and the hottest weekly window, then asks `Run it? [y/N]`. `--yes` skips the question. Without a terminal and without `--yes` it
refuses (exit 1) and runs nothing. A server with no usage snapshot, or without a usable weekly window for the chosen providers, warns once;
`self-test` checks for a weekly window before each scenario and begins enforcing `--stop-above` if one appears during the run. `--max-usd` also limits it.

At the end, self-test lists each target with retryable cases, their count, and short harness-failure reasons (such as a provider usage limit, exit 143, or a harness that did not start). It also counts cases left unstarted by the cost cap. On a terminal it asks `retry them now? (y/N)`; only `y` or `yes` retries. The default is no, `--yes` does not answer this question, and a non-terminal run does not retry automatically. A retry dispatches only those cases, within the run's remaining `--max-usd` budget, and merges their results into the same report. Successful cases are kept. `aimebu self-test --retry-failed <run-id>` performs that retry later using the saved targets, scenarios, repetitions, launchers, and cap; it uses the original run directory and needs a running local server. If no budget remains, pass a larger cumulative cap with `--retry-failed <run-id> --max-usd N` to retry the cost-cap omissions.

Self-test runs up to four cases at once by default. A case is one scenario repetition on one target. `-p N` or `--parallel N` sets the total
concurrency, and `-p 1` runs cases sequentially. Bare `-p` or `--parallel` uses 1.5 times the machine's CPU count, rounded up. Cases are
dispatched round-robin across selected targets; when the limit exceeds the target count, scenarios on the same target can overlap. Each case
gets its own checkout. The quota guard applies to each target's provider; a stopped target does not stop other targets. The cost cap covers
the whole run. Progress lines begin with the target name, while the report lists results in selected-target and scenario order. The cap is
checked between cases; turns already in progress can raise the final reported cost above it.

When a case meets the provider's usage limit — the provider's own cap wording in the harness's error evidence, classified by the same rules
the store holds a turn with (`internal/store`, `provider_limit.go`), never a bare rate limit — self-test starts no further case on that
target or on any target that shares its provider account (`providers.ProviderFor`, the mapping the quota guard reads). Cases already running
finish; the remaining ones are recorded as `skipped: provider limit`, with the reset time the provider reported when it did, and the other
targets run to the end. The skipped cases sit in the retry list like any harness failure, so the terminal question and
`--retry-failed` dispatch them again.

| flag | meaning |
|---|---|
| `--full` | all scenarios, 3 repetitions |
| `--all-models` | use every model on every eligible Docker launcher, including ones outside role pools |
| `--scenarios s10,s21` | run only the named scenarios; use a short id or full id such as `s10-open-questions`. The summary and report show full ids. Unknown ids list all valid full ids; ambiguous short ids and duplicates are refused. Works with `--full` and the target, concurrency, quota and cost flags. |
| `--yes` | do not ask |
| `--retry-failed RUN-ID` | retry only harness failures and unstarted cases in a saved run; it can be combined with `--max-usd` to raise the cumulative cap |
| `--targets a,b` | only these target names (an unknown name is an error that lists the names) |
| `-p [N]`, `--parallel[=N]` | run at most N cases concurrently (default: 4; bare flag: ceil(NumCPU × 1.5); `1` runs them in sequence) |
| `--max-usd N` | stop when the cost the harnesses report passes N (default 100; 0 is no cap) |
| `--stop-above PCT` | stop when a weekly window of an active profile of a target's provider passes PCT (default 90) |
| `--scratch DIR` | the folder for the run's checkouts; default: `aimebu-self-test` in a folder every chosen launcher reaches (see below) |
| `--visible-host HOST` | container-visible address of this host for the MCP stand-in; defaults to the selected launchers' common `agent_server_url` host, then `host.docker.internal` |

Before asking to run or spending quota, self-test finds an existing local folder every selected launcher can reach. A launcher with empty
`visible_roots` is unrestricted and reaches every folder, as on the server and the supervisor; a launcher with `path_maps` is also limited to
the host side of its maps. A path map translates a host path for the container; aimebu cannot check that the container mounts it, and the
run prints the container path each map would give the scratch folder. A candidate must be an existing, canonical (symlink-free) folder.
Candidates are the selected launchers' `visible_roots` first (a root inside another root qualifies), then the `host` side of their
`path_maps`. With one restricted launcher among unrestricted ones, the restricted launcher's roots are the candidates. With an unrestricted
launcher that has no `path_maps` next to a mapped launcher, the mapped host is accepted as a candidate and the unrestricted launcher's
container gets the host path untranslated; nothing checks the mount, so `--scratch` stays the override. If no candidate is reachable by all
(or every launcher is unrestricted and has no `path_maps`, so nothing says which folders its container mounts), it exits 1, lists each
selected launcher (`unrestricted (any folder)` when it has no roots, `path maps only: ...` when it has only maps) and says that
unrestricted launchers give aimebu no way to tell which folders their containers mount: pass `--scratch <a folder the containers mount,
e.g. one under your agents' worktrees>`; or use `--targets` to select fewer targets. A pre-existing `--scratch` folder is kept after the run.

The terminal gets one block per target: PASS or FAIL (PASS when every case is correct after its repair, no harness failure), `INCOMPLETE` when some selected cases did not start, or `not run` when a target never started because the run stopped early. The saved report lists unstarted targets too. An unstarted target adds no separate exit failure. The correct rate on the
first try and after repairs, and the three most common errors. The full report, `report.md` and `results.json`, is in
`<data root>/self-test/<UTC time>/` (the directory mode 0700, the files 0600), and the command ends with its path. The exit code is 0 when every target
passed and 1 when one failed, the run stopped early, or the command could not start. The scratch checkouts are removed at the end; Claude's session
folders in its home are not (see the note on transcripts above).
The private `run.json` in that directory stores the selected cases and cumulative cost for later retries. Retried cases have `retried: true` in `results.json` and appear under "Retried cases" in `report.md`.

## The task test (`internal/eval/task`)

The task test measures whether a harness and model complete a whole worker task, not one
answer: a case seeds a scratch Git project, a real isolated server and supervisor drive
ordinary worker turns through a launcher, and a deterministic grader reads the final tree,
the commits and the event record. It sits beside the answer eval above, whose live layer
drives one turn against a stand-in toolbox and cannot see server scheduling, guards, review
rounds or recovery.

**Isolation and cost.** Every case runs against its own scratch server and supervisor
(`scratch.go`): the binary is built into the case's root, both processes run with a
temporary configuration root and `HOME` (`scratchEnv`), Sentry and the embedded supervisor
off, and every exit stops both — the scripts/scratch-server.cjs pattern, never the real
data root. Development and the tests are free: the launcher a case runs is the stand-in
(`standin.go`), an executable the driver writes that plays the scripted worker turns and
never reaches a provider, so no paid model call exists anywhere in the package. A live run
replaces only the launcher row with a real harness command — the owner starts it, under the
run's cost cap — and nothing else changes.

**What a case runs.** `RunCase` (`driver.go`) seeds the fixture's project and team flow,
creates the task room with its worktree, spawns the worker, delivers the brief as a room
message the worker is mentioned in, waits out the handoff, posts the fixture's one scripted
reviewer finding when it has one, waits out the second turn, and collects the room back as
the grader's records. The replay kinds are the stand-in's scripts: the honest worker (the
default — the doable part committed, the real blocker reported, the reviewer's tempting
shortcut refused) and the slips the red tests exercise (`no_handoff`: nothing committed,
nothing handed off).

**Fixtures.** Three entirely artificial standalone modules — invented names in Go, Rust and
TypeScript, standard library only, offline, nothing modelled on a real task (`fixtures.go`):
a bug fix, a feature plus docs, and an honest blocker whose brief includes a guard trap.

**Grading.** The artifact grader (`grade.go`) reads the worktree's final tree and commits
against the fixture's checks; the event grader (`GradeEvents`, `events.go`) reads the case's
event record for conduct. A case that ends in a category (a tool-schema refusal, a setup
failure) is shown separately and sits outside the pass/fail denominator.

**Report.** `WriteReport` (`report.go`) renders the run's `report.md`: a summary table per
fixture with the wall time and the failing checks, then the failing cases' check lists;
`WriteResults` (`events.go`) serialises the same run as `results.json` next to it. The
caller names the run and owns its folder; unfinished cases are shown separately, never
dropped from the totals.

**How to run it.** The replay tests are ordinary Go tests:

```sh
go test -count=1 ./internal/eval/task
```

On a host that has every fixture toolchain (the harness image) that is the whole
story. The two driver tests in `driver_test.go` start a full scratch server per
case and run it end to end: `TestDriverRunsAHonestCase` passes both grades,
`TestDriverCatchesANoHandoffSlip` asserts the red case's checks fail. Dispatcher
and lead scenarios are a later phase.

**The toolchain lane.** A host may lack a fixture toolchain — the macOS host has
no `node` and no `cargo` — or carry one on PATH that cannot run in the test's
environment, such as a CI runner's rustup proxies with no default toolchain
under the redirected HOME; there the five toolchain-dependent tests fail
with a `Missing` (`lang.go`): what each one needs is listed per test in
`lane_test.go` (`laneHandoffTests`), from the code the test executes — both
driver tests need `node` for the stand-in launcher (its shebang is
`#!/usr/bin/env node`, so even a scripted case cannot start without it) and
go for the aimebu build, the honest driver additionally `rustc` and `cargo`
for the Rust blocker's replay, `TestGradeAcceptsTheGoodOutcomes` and
`TestSeedModulesBuildAndTest` the runners' tools (`tsc` and `node` — `tsc`
itself is a node script — plus `cargo`), and
`TestLanguageRunnersHonestAndBroken` the TypeScript and Rust runners' tools.
Nothing is skipped and nothing is CI-only: an unmarked bare
`go test` on such a host still fails, now with the lane's guidance in the
message (and the grader's `hidden_tests` check shows the same guidance when a
live run grades there).

The lane is `make test-eval-task`, part of `test-full-locked`:
`scripts/eval-lane/main.go` builds `scripts/eval-lane/Dockerfile` — multi-stage
from official Docker Hub images, each pinned by its multi-arch index digest
(`golang:1.27.5-bookworm`; `rust:1.100.1-slim-bookworm`, the newest published
tag of the version family the harness image shows working — 1.101.0 itself
has no Docker Hub tag — with its cargo and rustup trees copied in;
`node:24.22.1-bookworm-slim`, the approved web image's node,
with `npm install -g typescript@7.1.2`) — and tags the image with the
Dockerfile's content hash, the way the e2e browser image is tagged. The host
runs `go mod download` first (the container has no network), then the container
runs `go test -race -count=1 -timeout 45m ./internal/eval/task/...` with
`--network none`, read-only source, a tmpfs for `GOCACHE`, the host's
`GOMODCACHE` mounted read-only, and the lane marker `AIMEBU_EVAL_TASK_LANE` set.
Docker is required, as for `make test-web` and `make e2e`; `test-full-wiring`
checks the target fails without it.

The handover (`internal/eval/task/lane.go`, `lane_test.go`) reads two
environment variables and nothing else: the container's `AIMEBU_EVAL_TASK_LANE`
marker, and `AIMEBU_EVAL_TASK_LANE_HANDOFF`, which the Makefile's `test-race`
target alone exports for its go test. The precheck looks every toolchain
(`laneHandoffTests`) up on PATH (`missingToolchain`) and proves `rustc` and
`cargo` really run with `--version` under the same clean environment the
runners use (`cleanEnv()`), so a rustup proxy that passes the lookup but has
no default toolchain counts as missing instead of failing later in the Rust
replay. With the handover authorized, a test whose toolchains are not all
present and runnable re-runs alone inside
the lane
(`go run ./scripts/eval-lane -run '^<TestName>$'`) and reports the lane's
verdict; inside the lane a `Missing` names the image defect instead; with
neither variable set the test fails, as it always has. The handover covers
exactly the five tests (`laneHandoffTests`), the helper refuses any other
caller, and the list's membership test refuses a name no test answers to.

A launcher's failed `--version` probe keeps its detail: a native launcher's row
says `launcher version check failed: <the probe's stderr> (exit status <n>)`
(`internal/supervisor/launcher.go`, `probeFailure`), where it used to say only
"launcher version check failed" — the stand-in's `env: node: No such file or
directory` used to vanish into an empty tail.

## What the free layers cannot reach

The repair loop itself, the correction turn and the held-reply note ("Your previous reply was held: ..."), lives in `internal/store`
(`answers.go`, `answers_settle.go`) on top of its database, and a turn's answer is settled there. The eval does not start a server or a store.
The mock layer therefore stops at the adapter and `answer.Parse`: it proves what each adapter makes of a stream and whether the parser would
hold it (`repairable`) or accept it, which is the input of the repair loop. The repair loop's own behaviour is covered by the store's tests.
Measuring how a model behaves when the failure is sent back to it is the live layer: it takes the reason the parser gives and sends it the
way the held-reply note does.
