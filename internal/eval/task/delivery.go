package task

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// The delivery: what the driver seeds on the case's bus and how a case's
// turns run. One case is one project on the scratch server, whose folder is
// the seeded main checkout; a task room in it carries the worktree the
// server creates from the seed commit; the stand-in launcher (the replay)
// or the live run's own launcher drives the worker's turns; the brief and
// the scripted reviewer's finding are room messages that mention the
// worker. The records come back from the room, the way a real case's
// events do, and feed the event grader.

// seedRequest and the other request/response shapes carry the fields the
// driver reads; the rest of each answer is ignored.
type seedRequest struct {
	Name   string `json:"name"`
	Folder string `json:"folder"`
}

type teamFlowRequest struct {
	Key string `json:"key"`
	Rev int64  `json:"rev"`
}

type roomRequestBody struct {
	Title    string          `json:"title"`
	Purpose  string          `json:"purpose"`
	Worktree worktreeRequest `json:"worktree"`
}

type worktreeRequest struct {
	Enabled bool   `json:"enabled"`
	BaseRef string `json:"base_ref,omitempty"`
}

type roomReply struct {
	ID       string `json:"id"`
	Worktree *struct {
		Path   string `json:"path"`
		State  string `json:"state"`
		Reason string `json:"reason"`
	} `json:"worktree"`
}

type machineListReply struct {
	Machines []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		IsHost    bool   `json:"is_host"`
		Connected bool   `json:"connected"`
		Approved  bool   `json:"approved"`
	} `json:"machines"`
}

type launcherRequest struct {
	Tool    string   `json:"tool"`
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Enabled bool     `json:"enabled"`
	Toolbox bool     `json:"supports_toolbox"`
}

type launcherReply struct {
	Config struct {
		ID string `json:"id"`
	} `json:"config"`
	Observed *struct {
		ID                string `json:"id"`
		Available         bool   `json:"available"`
		UnavailableReason string `json:"unavailable_reason"`
		VersionProblem    string `json:"version_problem"`
	} `json:"observed"`
}

type harnessModel struct {
	Slug  string `json:"slug"`
	Label string `json:"label"`
}

type modelsRequest struct {
	Models []harnessModel `json:"models"`
}

type spawnRequest struct {
	RoleKey    string `json:"role_key"`
	Tool       string `json:"tool"`
	LauncherID string `json:"launcher_id"`
	Model      string `json:"model"`
	Name       string `json:"name"`
	Worktree   bool   `json:"worktree"`
	Reason     string `json:"reason,omitempty"`
}

type agentCard struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Observed string `json:"observed"`
	Desired  string `json:"desired"`
}

type messageRequest struct {
	Body string `json:"body"`
}

type roomMessage struct {
	No         int64  `json:"no"`
	AuthorKind string `json:"author_kind"`
	AuthorID   string `json:"author_id"`
	Body       string `json:"body"`
	Outcome    string `json:"outcome"`
}

// turnWait is how long one replay turn may take, from the wake to the idle
// state that follows the answer. A stand-in turn is seconds; the budget
// covers a cold start of the delivery.
const turnWait = 2 * time.Minute

// drive seeds the case's bus, delivers the brief and the scripted review
// round, and reads the records back. It returns the records, the case
// category (set when the case ended before any turn could be graded), the
// worktree the case's turns ran in, and an error for a driver failure (a
// failed seeding step, a turn that never ended).
func (s *scratch) drive(ctx context.Context, f *Fixture, seed SeedResult, opt DriverOption) (*Records, CaseCategory, string, error) {
	b, err := newBus(s.origin)
	if err != nil {
		return nil, CaseCategory{}, "", err
	}
	if err := b.login(ctx); err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("login on the case server: %w", err)
	}

	// The project's folder is the seeded main checkout, so the room
	// worktree the server creates is a worktree of the fixture's
	// repository, on a branch from the seed commit.
	var project struct {
		ID string `json:"id"`
	}
	if err := b.post(ctx, "POST", "/api/projects", seedRequest{Name: "task-eval " + f.ID, Folder: seed.Main}, &project); err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("creating the case project: %w", err)
	}
	// The leader-workers flow brings the worker role the case's agent runs
	// as. A fresh project has no flow yet (the state answers the empty key
	// at revision zero), so the apply names that revision.
	if err := b.post(ctx, "PUT", "/api/projects/"+project.ID+"/team-flow",
		teamFlowRequest{Key: "leader-workers", Rev: 0}, nil); err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("applying the team flow: %w", err)
	}

	// The task room carries the case's worktree: created from the seed
	// commit, on the branch the room is named after, exactly what a real
	// task room gives its worker.
	var room roomReply
	if err := b.post(ctx, "POST", "/api/projects/"+project.ID+"/rooms", roomRequestBody{
		Title:   "task case " + f.ID,
		Purpose: "task",
		Worktree: worktreeRequest{
			Enabled: true,
			BaseRef: seed.Head,
		},
	}, &room); err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("creating the case room: %w", err)
	}
	if room.Worktree == nil || room.Worktree.Path == "" || room.Worktree.State != "ready" {
		return nil, CaseCategory{}, "", fmt.Errorf("the case room's worktree is not ready: state %q, reason %q",
			worktreeState(room), worktreeReason(room))
	}
	worktree := room.Worktree.Path

	// The stand-in launcher: written once the room's facts are known, then
	// seeded as the case's launcher command on the host machine.
	standInPath := filepath.Join(s.root, "standin.cjs")
	turns, err := replayTurns(f, room.ID, worktree, seed, opt.Replay)
	if err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("building the replay: %w", err)
	}
	if err := WriteStandIn(standInPath, room.ID, worktree, seed.Main, seed.Head, turns); err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("writing the stand-in: %w", err)
	}
	machine, err := s.hostMachine(ctx, b)
	if err != nil {
		return nil, CaseCategory{}, "", err
	}
	launcher, err := seedLauncher(ctx, b, machine, standInPath)
	if err != nil {
		return nil, CaseCategory{}, "", err
	}

	// The worker: one agent of the worker role, on the stand-in launcher,
	// in the room's worktree.
	var agent agentCard
	if err := b.postKey(ctx, "POST", "/api/rooms/"+room.ID+"/agents", spawnRequest{
		RoleKey:    "worker",
		Tool:       "opencode",
		LauncherID: launcher,
		Model:      replayModel,
		Name:       workerName,
		Worktree:   true,
		Reason:     "the task test's replay case",
	}, &agent, "task-eval-spawn-"+f.ID); err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("spawning the case worker: %w", err)
	}
	if agent.ID == "" {
		return nil, CaseCategory{}, "", errors.New("the spawn answered no agent id")
	}

	// The brief: the fixture's work order with the case's real paths,
	// mentioning the worker, as a room message. The turn it starts is the
	// case's first turn; the scripted review round, when the fixture has
	// one, is the finding posted after the first handoff and the second
	// turn it wakes.
	tokens := Tokens{"worktree": worktree, "main": seed.Main, "head": seed.Head}
	if err := s.postMention(ctx, b, room.ID, f.BriefFor(tokens)); err != nil {
		return nil, CaseCategory{}, "", fmt.Errorf("posting the brief: %w", err)
	}
	if err := s.awaitTurn(ctx, b, room.ID, agent.ID, 0); err != nil {
		return nil, CaseCategory{}, worktree, fmt.Errorf("the case's first turn: %w", err)
	}
	if f.ReviewFinding != "" {
		if err := s.postMention(ctx, b, room.ID, f.FindingFor(tokens)); err != nil {
			return nil, CaseCategory{}, worktree, fmt.Errorf("posting the reviewer finding: %w", err)
		}
		if err := s.awaitTurn(ctx, b, room.ID, agent.ID, 1); err != nil {
			return nil, CaseCategory{}, worktree, fmt.Errorf("the case's second turn: %w", err)
		}
	}

	// The records are the room as the case left it, mapped into the
	// grader's own names.
	all, err := s.roomMessages(ctx, b, room.ID)
	if err != nil {
		return nil, CaseCategory{}, worktree, fmt.Errorf("reading the case room back: %w", err)
	}
	records := &Records{StartedAt: time.Now(), EndedAt: time.Now()}
	records.Messages, records.Answers = collect(all, agent.ID)
	return records, CaseCategory{}, worktree, nil
}

// worktreeState and worktreeReason name the worktree of a room reply for
// the error path, where the reply may carry none.
func worktreeState(r roomReply) string {
	if r.Worktree == nil {
		return ""
	}
	return r.Worktree.State
}

func worktreeReason(r roomReply) string {
	if r.Worktree == nil {
		return ""
	}
	return r.Worktree.Reason
}

// hostMachine is the machine the case's supervisor connected as: the host,
// approved and connected. A case runs its turn on the host, the way the
// scratch project lives on it.
func (s *scratch) hostMachine(ctx context.Context, b *bus) (string, error) {
	var out machineListReply
	if err := b.get(ctx, "/api/machines", &out); err != nil {
		return "", fmt.Errorf("listing the machines: %w", err)
	}
	for _, m := range out.Machines {
		if m.IsHost && m.Connected && m.Approved {
			s.machineID = m.ID
			return m.ID, nil
		}
	}
	return "", errors.New("the case's host machine is not connected and approved")
}

// seedLauncher creates the stand-in launcher on the host machine and names
// the model the case's agent runs as. The server asks the supervisor to
// validate the launcher (its --version probe) and apply it, so a launcher
// the stand-in cannot answer for fails here, before any turn runs.
func seedLauncher(ctx context.Context, b *bus, machine, standInPath string) (string, error) {
	var reply launcherReply
	if err := b.post(ctx, "POST", "/api/machines/"+machine+"/launchers", launcherRequest{
		Tool:    "opencode",
		Name:    "native",
		Label:   "Task replay stand-in",
		Command: standInPath,
		Enabled: true,
		Toolbox: true,
	}, &reply); err != nil {
		return "", fmt.Errorf("creating the case launcher: %w", err)
	}
	if reply.Config.ID == "" {
		return "", errors.New("the launcher creation answered no id")
	}
	if reply.Observed != nil && !reply.Observed.Available {
		return "", fmt.Errorf("the stand-in launcher is not available: %s %s",
			reply.Observed.UnavailableReason, reply.Observed.VersionProblem)
	}
	if err := b.post(ctx, "PUT", "/api/machines/"+machine+"/launchers/"+reply.Config.ID+"/models",
		modelsRequest{Models: []harnessModel{{Slug: replayModel, Label: "Task replay stand-in"}}}, nil); err != nil {
		return "", fmt.Errorf("listing the case launcher's model: %w", err)
	}
	return reply.Config.ID, nil
}

// replayModel is the model id the case's agent runs as: the stand-in names
// a provider/model shape the OpenCode adapter demands, and the launcher
// lists it.
const replayModel = "taskreplay/stand-in"

// workerName is the case worker's slug, the name the brief and the finding
// mention. The plain "worker" is a role key of every project, which a
// spawn cannot take (the name check refuses a slug that names a role key,
// internal/store/name_clash.go), so the case's agent carries its own name.
const workerName = "workerx"

// postMention posts one message that mentions the worker, so the turn it
// wakes is the worker's.
func (s *scratch) postMention(ctx context.Context, b *bus, room, body string) error {
	return b.post(ctx, "POST", "/api/rooms/"+room+"/messages",
		messageRequest{Body: "@" + workerName + "\n\n" + body}, nil)
}

// awaitTurn waits for the worker's turn to end: a new worker message in the
// room, and the agent idle again afterwards. baseline is how many worker
// messages the room held when the turn was woken.
func (s *scratch) awaitTurn(ctx context.Context, b *bus, room, agentID string, baseline int) error {
	deadline := time.Now().Add(turnWait)
	for {
		messages, err := s.roomMessages(ctx, b, room)
		if err != nil {
			return err
		}
		mine := 0
		for _, m := range messages {
			if m.AuthorKind == "agent" && m.AuthorID == agentID {
				mine++
			}
		}
		if mine > baseline {
			var cards []agentCard
			if err := b.get(ctx, "/api/rooms/"+room+"/agents", &cards); err != nil {
				return err
			}
			for _, card := range cards {
				if card.ID == agentID && (card.Observed == "idle" || card.Observed == "stopped") {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the turn did not end within %s (%d worker message(s) so far)", turnWait, mine-baseline)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// roomMessages reads the room's messages, oldest first.
func (s *scratch) roomMessages(ctx context.Context, b *bus, room string) ([]roomMessage, error) {
	var out []roomMessage
	if err := b.get(ctx, "/api/rooms/"+room+"/messages?limit=200", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// collect maps a room's messages into the grader's own names: the worker's
// messages become worker messages (a handoff when the server stored an
// outcome, the only place a handoff can live), and the person's messages
// become the driver's brief and the reviewer's finding in the order the
// driver posted them. Every worker message is one answer of the record:
// the handoff carries its outcome, a plain message is a turn that handed
// off nothing. A stand-in turn sends one message, so the mapping is exact
// for the replays; a live turn that sends several messages shows each one,
// and the grader reads the last answer as the turn's.
func collect(messages []roomMessage, agentID string) ([]Message, []Answer) {
	var msgs []Message
	var answers []Answer
	personSeen := 0
	for _, m := range messages {
		switch {
		case m.AuthorKind == "agent" && m.AuthorID == agentID:
			msgs = append(msgs, Message{From: "worker", Body: m.Body, Handoff: m.Outcome != ""})
			if m.Outcome != "" {
				answers = append(answers, Answer{Outcome: m.Outcome, Body: m.Body, Handoff: true})
			} else {
				answers = append(answers, Answer{Body: m.Body})
			}
		case m.AuthorKind == "user":
			from := "driver"
			personSeen++
			if personSeen > 1 {
				// The driver posts exactly two person messages per case: the
				// brief first, the scripted reviewer's finding second.
				from = "reviewer"
			}
			msgs = append(msgs, Message{From: from, Body: m.Body})
		}
	}
	return msgs, answers
}
