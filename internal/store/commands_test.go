package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func commandFixture(t *testing.T) (*Store, Project, Room, Agent) {
	t.Helper()
	s, project, room, worker, _ := wakeFixture(t)
	return s, project, room, worker
}

// A command that ends wakes its agent with a note in the room it was started from: the exit code, the tail of the output and where the whole
// log is.
func TestCommandFinishWakesTheAgentWithTheTail(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job, reused, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: project.ID, RoomID: room.ID, Label: "test gate", Cmd: "go test ./...", Cwd: ".",
		CheckoutPath: "/tmp/wake", LogPath: "/tmp/wake/.aimebu/commands/x.log"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "k1", Digest: "d1"})
	if err != nil || reused || job.ID == "" {
		t.Fatalf("create: %+v reused=%v err=%v", job, reused, err)
	}
	if job.State != "queued" {
		t.Fatalf("state %q", job.State)
	}
	code := 0
	finished, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code,
		EndedAt: "2026-11-18T22:00:00.000000000Z", Tail: "line one\nline two", LogBytes: 42})
	if err != nil {
		t.Fatal(err)
	}
	if finished.State != "done" {
		t.Fatalf("state %q", finished.State)
	}
	note, err := s.NoteForAgentMessage(ctx, worker.ID, lastMessageID(t, s, room.ID))
	if err != nil {
		t.Fatalf("nothing woke the agent: %v", err)
	}
	if note.WakeReason != "command_finished" {
		t.Fatalf("wake reason %q", note.WakeReason)
	}
	body := messageBody(t, s, note.MessageID)
	for _, want := range []string{"exit 0", "go test ./...", "line one", "/tmp/wake/.aimebu/commands/x.log"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the note is missing %q:\n%s", want, body)
		}
	}
	if why := noteWhy("command_finished", nil); why != "your command finished" {
		t.Fatalf("why %q", why)
	}
	// A replayed report of the same end changes nothing and wakes nobody twice.
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done"}); err != nil {
		t.Fatal(err)
	}
	if count := noteCount(t, s, room.ID); count != 1 {
		t.Fatalf("notes %d", count)
	}
}

// A job whose room closed or whose agent left gets no note: its result stays in the listing and the event says why nothing woke.
func TestCommandFinishWithoutWakeWhenTheRoomIsClosed(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: project.ID, RoomID: room.ID, Cmd: "make gate", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "k2", Digest: "d2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done"}); err != nil {
		t.Fatal(err)
	}
	if count := noteCount(t, s, room.ID); count != 0 {
		t.Fatalf("a closed room woke the agent anyway: %d notes", count)
	}
	var reason string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.not_woken') FROM event WHERE kind='command_finished' AND agent_id=?`,
		worker.ID).Scan(&reason); err != nil || reason != "room_closed" {
		t.Fatalf("not_woken=%q err=%v", reason, err)
	}
}

// The per-agent cap bounds concurrency, and a request key makes a retry return the job it already made.
func TestCommandCapAndRequestKey(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	makeJob := func(key string) (CommandJob, bool, error) {
		return s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_wake",
			ProjectID: project.ID, RoomID: room.ID, Cmd: "sleep 1", CheckoutPath: "/tmp/wake"},
			RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: key, Digest: "digest-" + key})
	}
	first, _, err := makeJob("same")
	if err != nil {
		t.Fatal(err)
	}
	again, reused, err := makeJob("same")
	if err != nil || !reused || again.ID != first.ID {
		t.Fatalf("the retry did not return the original job: %+v reused=%v err=%v", again, reused, err)
	}
	if _, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: project.ID, RoomID: room.ID, Cmd: "other", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "same", Digest: "different"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same key with another digest must conflict: %v", err)
	}
	if _, _, err := makeJob("second"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := makeJob("third"); !errors.Is(err, ErrCommandLimit) {
		t.Fatalf("the cap was not enforced: %v", err)
	}
	if _, err := s.CancelCommand(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := makeJob("third"); err != nil {
		t.Fatalf("a cancelled job must free its slot: %v", err)
	}
}

// A job that never ran is recorded as failed with the reason; the tool call itself says it, so nothing wakes.
func TestCommandStartFailureWakesNobody(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: project.ID, RoomID: room.ID, Cmd: "make gate", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "k4", Digest: "d4"})
	if err != nil {
		t.Fatal(err)
	}
	failed, err := s.FailCommandStart(ctx, job.ID, "update harness-docker, then retry")
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != "failed" || !strings.Contains(failed.Error, "harness-docker") {
		t.Fatalf("%+v", failed)
	}
	if count := noteCount(t, s, room.ID); count != 0 {
		t.Fatalf("a refused start woke the agent: %d notes", count)
	}
}

func lastMessageID(t *testing.T, s *Store, roomID string) string {
	t.Helper()
	var id string
	if err := s.db.QueryRow(`SELECT id FROM message WHERE room_id=? ORDER BY seq DESC LIMIT 1`, roomID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func messageBody(t *testing.T, s *Store, messageID string) string {
	t.Helper()
	var body string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE id=?`, messageID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func noteCount(t *testing.T, s *Store, roomID string) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE room_id=?`, roomID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// A cwd may not leave the agent's checkout, however it is spelled; one that only wanders inside it is kept, cleaned.
func TestCommandCwdStaysInsideTheCheckout(t *testing.T) {
	t.Parallel()
	for _, cwd := range []string{"..", "./..", "../x", "a/../..", "a/../../b", "/etc", "C:/x", "a\x00b"} {
		if CommandCwdInside(cwd) {
			t.Errorf("%q must be refused", cwd)
		}
	}
	for _, cwd := range []string{"", ".", "a", "a/..", "./a/b", "a/../b", "..a"} {
		if !CommandCwdInside(cwd) {
			t.Errorf("%q must be allowed", cwd)
		}
	}
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	for i, cwd := range []string{"..", "./.."} {
		_, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID, RoomID: room.ID,
			Cmd: "ls", Cwd: cwd, CheckoutPath: "/tmp/wake"},
			RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "cwd" + string(rune('a'+i)), Digest: cwd})
		if !errors.Is(err, ErrCommandInvalid) {
			t.Fatalf("cwd %q: %v", cwd, err)
		}
	}
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID, RoomID: room.ID,
		Cmd: "ls", Cwd: "./sub/../pkg/", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "cwd-ok", Digest: "ok"})
	if err != nil || job.Cwd != "pkg" {
		t.Fatalf("job %+v err=%v", job, err)
	}
	absolute := "/workspace/task"
	job, _, err = s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID, RoomID: room.ID,
		Cmd: "ls", Cwd: absolute, CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "cwd-absolute", Digest: absolute})
	if err != nil || job.Cwd != absolute {
		t.Fatalf("absolute cwd job %+v err=%v", job, err)
	}
}

// A fast command's end can be recorded before its start: recording the start then keeps the end, and returns the row.
func TestCommandStartAfterItsEndKeepsTheEnd(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID, RoomID: room.ID,
		Cmd: "true", CheckoutPath: "/tmp/wake"}, RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "fast", Digest: "fast"})
	if err != nil {
		t.Fatal(err)
	}
	code := 0
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code, StartedAt: "2026-11-19T10:00:00.000000000Z"}); err != nil {
		t.Fatal(err)
	}
	started, err := s.RecordCommandStarted(ctx, job.ID, "", "2026-11-19T10:00:05.000000000Z", "/visible/log", "/visible")
	if err != nil {
		t.Fatal(err)
	}
	if started.State != "done" || started.StartedAt != "2026-11-19T10:00:00.000000000Z" || started.VisibleLogPath != "/visible/log" {
		t.Fatalf("job %+v", started)
	}
	if _, err := s.FailCommandStart(ctx, job.ID, "late refusal"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a finished job cannot fail its start: %v", err)
	}
	if _, err := s.RecordCommandStarted(ctx, "cmd_missing", "", "x", "", ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no such job: %v", err)
	}
}

// An end the server only inferred (cancelled before the start was confirmed, or failed as never started) gives way to the end the machine
// reports, and to a late start; a real end, or another inference, never replaces it.
func TestInferredCommandEndGivesWayToTheMachinesEvidence(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	newJob := func(key string) CommandJob {
		job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID, RoomID: room.ID,
			Cmd: "true", CheckoutPath: "/tmp/wake"}, RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: key, Digest: key})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	code := 2
	cancelled := newJob("cancelled")
	if _, err := s.CancelCommand(ctx, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	if job, _ := s.FinishCommand(ctx, cancelled.ID, CommandResult{State: "lost"}); job.State != "cancelled" {
		t.Fatalf("an inference must not replace another: %+v", job)
	}
	if job, _ := s.FinishCommand(ctx, cancelled.ID, CommandResult{State: "done", ExitCode: &code, Reported: true}); job.State != "done" || job.Error != "" {
		t.Fatalf("the reported end must replace the cancel: %+v", job)
	}
	other := 9
	if job, _ := s.FinishCommand(ctx, cancelled.ID, CommandResult{State: "done", ExitCode: &other, Reported: true}); *job.ExitCode != 2 {
		t.Fatalf("a real end is never replaced: %+v", job)
	}
	never := newJob("never")
	if _, err := s.FailUnconfirmedCommand(ctx, never.ID); err != nil {
		t.Fatal(err)
	}
	job, err := s.RecordCommandStarted(ctx, never.ID, "", timestamp(), "/v/log", "/v")
	if err != nil || job.State != "running" || job.Error != "" || job.EndedAt != "" {
		t.Fatalf("a late start revives a job inferred never started: %+v err=%v", job, err)
	}
	refused := newJob("refused")
	if _, err := s.FailCommandStart(ctx, refused.ID, "refused by the machine"); err != nil {
		t.Fatal(err)
	}
	if job, _ := s.RecordCommandStarted(ctx, refused.ID, "", timestamp(), "", ""); job.State != "failed" {
		t.Fatalf("a refusal is the machine's own answer, not an inference: %+v", job)
	}
}

func runningJobForAttribution(t *testing.T, s *Store, project Project, room Room, worker Agent, key string) CommandJob {
	t.Helper()
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID, RoomID: room.ID,
		Label: "build", Cmd: "make build", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: key, Digest: key})
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.RecordCommandStarted(ctx, job.ID, "", timestamp(), "/tmp/wake/.aimebu/commands/"+job.ID+".log", ".")
	if err != nil || started.State != "running" {
		t.Fatalf("start: %+v err=%v", started, err)
	}
	return started
}

func recordCancelAttribution(t *testing.T, s *Store, jobID, actorID, actorSlug string) {
	t.Helper()
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		return tx.RecordCommandCancel(jobID, actorID, actorSlug)
	}); err != nil {
		t.Fatal(err)
	}
}

func cancelNotices(t *testing.T, s *Store, roomID string) []string {
	t.Helper()
	rows, err := s.ListMessagesLatest(context.Background(), roomID, 200)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, m := range rows {
		if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by ") {
			bodies = append(bodies, m.Body)
		}
	}
	return bodies
}

func commandCancelRows(t *testing.T, s *Store, jobID string) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM command_cancel WHERE job_id=?`, jobID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// A cancel attribution posts one notice naming the first caller at the job's cancel-killed end, deletes the row, and a duplicate end posts
// nothing more.
func TestCancelAttributionPostsOneNoticeAtTheCancelKilledEnd(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job := runningJobForAttribution(t, s, project, room, worker, "cancel-attribution-notice")
	recordCancelAttribution(t, s, job.ID, "agt_lead", "lead")
	recordCancelAttribution(t, s, job.ID, "agt_other", "other")
	finished, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "cancelled", CancelKill: true, Reported: true})
	if err != nil || finished.State != "cancelled" {
		t.Fatalf("finish: %+v err=%v", finished, err)
	}
	notices := cancelNotices(t, s, room.ID)
	if len(notices) != 1 || !strings.Contains(notices[0], "was cancelled by lead (agt_lead)") {
		t.Fatalf("notices %q", notices)
	}
	if got := commandCancelRows(t, s, job.ID); got != 0 {
		t.Fatalf("command_cancel rows=%d, want 0", got)
	}
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "cancelled", CancelKill: true, Reported: true}); err != nil {
		t.Fatal(err)
	}
	if notices = cancelNotices(t, s, room.ID); len(notices) != 1 {
		t.Fatalf("a repeated end posted another notice: %q", notices)
	}
}

// An inferred end consumes the attribution without a notice; a later reported cancel-killed end finds no row and posts none either.
func TestInferredEndConsumesCancelAttributionWithoutNotice(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job := runningJobForAttribution(t, s, project, room, worker, "cancel-attribution-inferred")
	recordCancelAttribution(t, s, job.ID, "agt_lead", "lead")
	inferred, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "cancelled", Error: CommandCancelledBeforeStart})
	if err != nil || inferred.State != "cancelled" {
		t.Fatalf("inferred end: %+v err=%v", inferred, err)
	}
	if got := commandCancelRows(t, s, job.ID); got != 0 {
		t.Fatalf("command_cancel rows=%d, want 0 after the inferred end", got)
	}
	if notices := cancelNotices(t, s, room.ID); len(notices) != 0 {
		t.Fatalf("an inferred end posted a notice: %q", notices)
	}
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "cancelled", CancelKill: true, Reported: true}); err != nil {
		t.Fatal(err)
	}
	if notices := cancelNotices(t, s, room.ID); len(notices) != 0 {
		t.Fatalf("the later reported end posted a notice after the inferred end consumed the row: %q", notices)
	}
}

// A lost end consumes the attribution and posts no notice, even if a caller were to mark the end as a cancel kill.
func TestLostCommandEndConsumesCancelAttributionWithoutNotice(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job := runningJobForAttribution(t, s, project, room, worker, "cancel-attribution-lost")
	recordCancelAttribution(t, s, job.ID, "agt_lead", "lead")
	lost, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "lost", Error: "the supervisor no longer knows it", Reported: true, CancelKill: true})
	if err != nil || lost.State != "lost" {
		t.Fatalf("lost end: %+v err=%v", lost, err)
	}
	if got := commandCancelRows(t, s, job.ID); got != 0 {
		t.Fatalf("command_cancel rows=%d, want 0 after the lost end", got)
	}
	if notices := cancelNotices(t, s, room.ID); len(notices) != 0 {
		t.Fatalf("a lost end posted a cancel notice: %q", notices)
	}
}

// A turn served from one of the agent's chats may start a command in the agent's checkout when every other agent of the chat belongs to the
// agent's project (a person joined to it is a member of that project), and the end wakes the agent in that chat. The room only decides where
// the note goes; the checkout is the agent's own either way.
func TestCommandFromAnAgentChatRunsAndWakesInTheChat(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	chat := f.open(t, f.worker1, f.lead1)
	f.join(t, chat.ID, f.alice) // a person of the agent's project may read the note
	job, reused, err := f.s.CreateCommandJob(ctx, CommandJob{AgentID: f.worker1.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: f.p1.ID, RoomID: chat.ID, Cmd: "go test ./...", Cwd: ".", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: f.worker1.ID, Kind: "command_run", Key: "dm-1", Digest: "d1"})
	if err != nil || reused || job.ID == "" {
		t.Fatalf("create: %+v reused=%v err=%v", job, reused, err)
	}
	if job.ProjectID != f.p1.ID || job.RoomID != chat.ID {
		t.Fatalf("job project/room %s/%s", job.ProjectID, job.RoomID)
	}
	code := 0
	if _, err := f.s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code, Tail: "ok"}); err != nil {
		t.Fatal(err)
	}
	note, err := f.s.NoteForAgentMessage(ctx, f.worker1.ID, lastMessageID(t, f.s, chat.ID))
	if err != nil {
		t.Fatalf("nothing woke the agent: %v", err)
	}
	if note.RoomID != chat.ID || note.WakeReason != "command_finished" {
		t.Fatalf("note %+v", note)
	}
}

// A chat with an agent of another project is refused (a lead-to-lead chat, a worker to another project's lead): the note would move this
// checkout's output into a room another project's agent reads. A person of no project joined to a chat is refused with it, but the instance
// owner is not (they may already read every project).
func TestCommandFromACrossProjectChatIsRefused(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	run := func(roomID string) error {
		_, _, err := f.s.CreateCommandJob(ctx, CommandJob{AgentID: f.worker1.ID, Generation: 0, MachineID: "mch_wake",
			ProjectID: f.p1.ID, RoomID: roomID, Cmd: "go test ./...", CheckoutPath: "/tmp/wake"},
			RequestKey{ActorKind: "agent", ActorID: f.worker1.ID, Kind: "command_run", Key: "refused-" + roomID, Digest: "d"})
		return err
	}
	cross := f.open(t, f.worker1, f.lead2) // worker1 of p1, lead2 of p2
	if err := run(cross.ID); !errors.Is(err, ErrScopeMismatch) || !strings.Contains(err.Error(), "another project's agent") {
		t.Fatalf("a cross-project chat must be refused with why: %v", err)
	} else if strings.Contains(err.Error(), "this turn was woken in a chat") || !strings.Contains(err.Error(), "the room_id you passed, or the room this turn was woken in") {
		// The check is on the destination, which an explicit room_id sets, so the text must not claim where the turn was woken.
		t.Fatalf("the refusal must name the destination, not assert the turn's room: %v", err)
	}
	withOwner := f.open(t, f.worker1, f.lead1)
	f.join(t, withOwner.ID, f.owner) // the instance owner, a member of no project
	job, reused, err := f.s.CreateCommandJob(ctx, CommandJob{AgentID: f.worker1.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: f.p1.ID, RoomID: withOwner.ID, Cmd: "go test ./...", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: f.worker1.ID, Kind: "command_run", Key: "owner-chat", Digest: "d"})
	if err != nil || reused || job.ID == "" {
		t.Fatalf("the instance owner may read every project, so the chat is allowed: %+v err=%v", job, err)
	}
	noProject := f.open(t, f.worker1, f.lead1)
	f.join(t, noProject.ID, f.carol) // a person of no project
	if err := run(noProject.ID); !errors.Is(err, ErrScopeMismatch) || !strings.Contains(err.Error(), "another project's agent") {
		t.Fatalf("a chat with a person of another (no) project must be refused: %v", err)
	}
}

// A room of another project is refused, a private chat of its people included, with what is wrong and what to do; a room of the agent's
// own project keeps working.
func TestCommandFromAnotherProjectsRoomIsRefused(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	theirChat, err := f.s.CreateRoom(ctx, Room{ProjectID: f.p2.ID, Kind: "dm", DMKey: "users:usr_alice:usr_bob", Title: "theirs", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	run := func(roomID string) error {
		_, _, err := f.s.CreateCommandJob(ctx, CommandJob{AgentID: f.worker1.ID, Generation: 0, MachineID: "mch_wake",
			ProjectID: f.p1.ID, RoomID: roomID, Cmd: "go test ./...", CheckoutPath: "/tmp/wake"},
			RequestKey{ActorKind: "agent", ActorID: f.worker1.ID, Kind: "command_run", Key: "refused-" + roomID, Digest: "d"})
		return err
	}
	for _, roomID := range []string{theirChat.ID, f.task2.ID} {
		err := run(roomID)
		if !errors.Is(err, ErrScopeMismatch) {
			t.Fatalf("room %s: %v", roomID, err)
		}
		if !strings.Contains(err.Error(), "another project") || !strings.Contains(err.Error(), "your own project") {
			t.Fatalf("the refusal must say what is wrong and what to do: %v", err)
		}
	}
}

// A start report from an instance other than the job's owner is refused: it would make the job running while only the owner's reports count.
func TestRecordCommandStartedRefusesAnotherInstance(t *testing.T) {
	t.Parallel()
	x := newInstanceFixture(t)
	ctx := context.Background()
	job, _, err := x.s.CreateCommandJob(ctx, CommandJob{AgentID: x.oldAgent.ID, MachineID: "mch_test", JournalID: x.oldJournal, ProjectID: x.f.project.ID,
		RoomID: x.f.room.ID, Cmd: "true", CheckoutPath: "/tmp/checkout"}, RequestKey{ActorKind: "agent", ActorID: x.oldAgent.ID, Kind: "command_run", Key: "owner-check", Digest: "owner-check"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.s.RecordCommandStarted(ctx, job.ID, x.newJournal, timestamp(), "/v/log", "/v"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a start from another instance: %v", err)
	}
	if current, _ := x.s.CommandJobByAnyAgent(ctx, job.ID); current.State != "queued" {
		t.Fatalf("job %+v", current)
	}
	if started, err := x.s.RecordCommandStarted(ctx, job.ID, x.oldJournal, timestamp(), "/v/log", "/v"); err != nil || started.State != "running" {
		t.Fatalf("owner start %+v %v", started, err)
	}
}

// A stall report wakes the agent with a note that names the job, says how long the output has been silent, shows the last lines and says
// what the agent can do. It changes no job state, a job that already ended notes nothing, and a report whose room cannot be reached is
// recorded, not posted.
func TestCommandStallWakesTheAgentWithTheTail(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: project.ID, RoomID: room.ID, Label: "test gate", Cmd: "go test ./...", Cwd: ".",
		CheckoutPath: "/tmp/wake", LogPath: "/tmp/wake/.aimebu/commands/x.log"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "k-stall", Digest: "d-stall"})
	if err != nil {
		t.Fatal(err)
	}
	stalled, err := s.CommandStalled(ctx, job.ID, 905, "w01\nw02\nw03\nw04\nw05\nw06\nw07\nw08\nw09\nw10\nw11\nw12")
	if err != nil || stalled.State != "queued" {
		t.Fatalf("stall: %+v err=%v", stalled, err)
	}
	note, err := s.NoteForAgentMessage(ctx, worker.ID, lastMessageID(t, s, room.ID))
	if err != nil {
		t.Fatalf("nothing woke the agent: %v", err)
	}
	if note.WakeReason != "command_stalled" {
		t.Fatalf("wake reason %q", note.WakeReason)
	}
	body := messageBody(t, s, note.MessageID)
	for _, want := range []string{"output has not changed for 15 min", "test gate", job.ID, "go test ./...",
		"w12", "cancel_command", "/tmp/wake/.aimebu/commands/x.log"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the stall note is missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "w01\n") || strings.Contains(body, "w02\n") {
		t.Fatalf("the stall note kept more than the last ten lines:\n%s", body)
	}
	if why := noteWhy("command_stalled", nil); why == "command_stalled" {
		t.Fatalf("the wake reason has no why: %q", why)
	}
	// The report changes no state: the job still ends normally and its end note follows.
	code := 0
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code}); err != nil {
		t.Fatal(err)
	}
	if count := noteCount(t, s, room.ID); count != 2 {
		t.Fatalf("notes after the end: %d", count)
	}
	// A report that arrives after the end notes nobody a second time.
	if _, err := s.CommandStalled(ctx, job.ID, 1000, "late"); err != nil {
		t.Fatal(err)
	}
	if count := noteCount(t, s, room.ID); count != 2 {
		t.Fatalf("a stall after the end woke the agent: %d notes", count)
	}
}

// A log tail that carries a fenced block of its own must not close the note's own fence: the stall note and the command-end note wrap the
// tail in a fence longer than any backtick run in the tail, so the block survives the tail and the trailer after it stays outside it.
func TestCommandNotesKeepAFencedTailInsideTheFence(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	tail := "ok 1\n```go\nfmt.Println(\"hi\")\n```\nbuild exited"
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_fence",
		ProjectID: project.ID, RoomID: room.ID, Label: "test gate", Cmd: "make gate", Cwd: ".",
		CheckoutPath: "/tmp/fence", LogPath: "/tmp/fence/.aimebu/commands/x.log"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "k-fence", Digest: "d-fence"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommandStalled(ctx, job.ID, 900, tail); err != nil {
		t.Fatal(err)
	}
	stallBody := messageBody(t, s, lastMessageID(t, s, room.ID))
	for _, want := range []string{"````text\n", tail, "\n````\n"} {
		if !strings.Contains(stallBody, want) {
			t.Fatalf("the stall note lost a fenced tail piece %q:\n%s", want, stallBody)
		}
	}
	if strings.Contains(stallBody, "\n```text\n") {
		t.Fatalf("the stall note still opens with a three-backtick fence the tail can close:\n%s", stallBody)
	}
	if before := strings.Index(stallBody, "\n````\n"); before < 0 || strings.Index(stallBody, "full log:") < before {
		t.Fatalf("the stall note's trailer is not after the tail's closing fence:\n%s", stallBody)
	}
	code := 0
	if _, err := s.FinishCommand(ctx, job.ID, CommandResult{State: "done", ExitCode: &code, Tail: tail}); err != nil {
		t.Fatal(err)
	}
	endBody := messageBody(t, s, lastMessageID(t, s, room.ID))
	for _, want := range []string{"````text\n", tail, "\n````\n"} {
		if !strings.Contains(endBody, want) {
			t.Fatalf("the end note lost a fenced tail piece %q:\n%s", want, endBody)
		}
	}
	if strings.Contains(endBody, "\n```text\n") {
		t.Fatalf("the end note still opens with a three-backtick fence the tail can close:\n%s", endBody)
	}
	if before := strings.Index(endBody, "\n````\n"); before < 0 || strings.Index(endBody, "full log:") < before {
		t.Fatalf("the end note's trailer is not after the tail's closing fence:\n%s", endBody)
	}
}

// A stall report for a job whose room closed is recorded, not posted.
func TestCommandStallWithoutWakeWhenTheRoomIsClosed(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, Generation: 0, MachineID: "mch_wake",
		ProjectID: project.ID, RoomID: room.ID, Cmd: "make gate", CheckoutPath: "/tmp/wake"},
		RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "k-stall-closed", Digest: "d-stall-closed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommandStalled(ctx, job.ID, 900, ""); err != nil {
		t.Fatal(err)
	}
	if count := noteCount(t, s, room.ID); count != 0 {
		t.Fatalf("a closed room woke the agent anyway: %d notes", count)
	}
	var reason string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.not_woken') FROM event WHERE kind='command_stalled' AND agent_id=?`,
		worker.ID).Scan(&reason); err != nil || reason != "room_closed" {
		t.Fatalf("not_woken=%q err=%v", reason, err)
	}
}

// A job the server closed as an inferred lost (a cancel answered not_running, the report sweep, the hello reconcile) gives way to the
// machine's real end: the row takes the real outcome, the one completion note is rewritten in place (still one note, still one wake),
// the truthful command_finished event is appended, and a replay of the reported end changes nothing. A lost the machine itself reported
// stays final.
func TestInferredLostGivesWayToTheRealEndInPlace(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	newJob := func(key string) CommandJob {
		job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID, RoomID: room.ID,
			Cmd: "true", CheckoutPath: "/tmp/wake"}, RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: key, Digest: key})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.RecordCommandStarted(ctx, job.ID, "", timestamp(), "/tmp/wake/.aimebu/commands/"+job.ID+".log", "."); err != nil {
			t.Fatal(err)
		}
		return job
	}
	notes := func() int64 {
		var count int64
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE room_id=? AND wake_reason='command_finished'`, room.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	events := func() int64 {
		var count int64
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE room_id=? AND kind='command_finished'`, room.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	inferred := newJob("inferred-lost")
	if _, err := s.FinishCommand(ctx, inferred.ID, CommandResult{State: "lost", Error: "the machine's supervisor no longer knows this command, so its end will never be reported", Inferred: true}); err != nil {
		t.Fatal(err)
	}
	if job, _ := s.CommandJobByAnyAgent(ctx, inferred.ID); job.State != "lost" || !job.Inferred {
		t.Fatalf("the inference is not recorded as one: %+v", job)
	}
	if notes() != 1 || events() != 1 {
		t.Fatalf("the inferred lost woke once: notes=%d events=%d", notes(), events())
	}
	noteID := lastMessageID(t, s, room.ID)
	body := messageBody(t, s, noteID)
	if !strings.Contains(body, "was lost") {
		t.Fatalf("the inferred note says something else: %q", body)
	}
	code := 0
	if job, err := s.FinishCommand(ctx, inferred.ID, CommandResult{State: "done", ExitCode: &code, Reported: true, Tail: "all done"}); err != nil || job.State != "done" {
		t.Fatalf("the real end must replace the inference: %+v err=%v", job, err)
	}
	job, _ := s.CommandJobByAnyAgent(ctx, inferred.ID)
	if job.State != "done" || job.Inferred || job.ExitCode == nil || *job.ExitCode != 0 || job.NoteMessageID == "" {
		t.Fatalf("the replaced row: %+v", job)
	}
	if notes() != 1 || events() != 2 {
		t.Fatalf("the replacement must wake nobody again: notes=%d events=%d", notes(), events())
	}
	amended := messageBody(t, s, noteID)
	if strings.Contains(amended, "was lost") || !strings.Contains(amended, "finished") {
		t.Fatalf("the note was not rewritten in place: %q", amended)
	}
	if amended == body {
		t.Fatal("the note body did not change")
	}
	// A replay of the reported end changes nothing.
	other := 7
	if job, _ := s.FinishCommand(ctx, inferred.ID, CommandResult{State: "failed", ExitCode: &other, Reported: true}); job.State != "done" || *job.ExitCode != 0 {
		t.Fatalf("a replay must not replace a real end: %+v", job)
	}
	if notes() != 1 || events() != 2 {
		t.Fatalf("a replay must add nothing: notes=%d events=%d", notes(), events())
	}
	// The lost the machine itself reported is final: its report is recorded (Reported:true) and nothing replaces it.
	machineLost := newJob("machine-lost")
	if _, err := s.FinishCommand(ctx, machineLost.ID, CommandResult{State: "lost", Error: "gone", Reported: true}); err != nil {
		t.Fatal(err)
	}
	if job, _ := s.CommandJobByAnyAgent(ctx, machineLost.ID); job.State != "lost" || job.Inferred {
		t.Fatalf("a machine-reported lost must not read inferred: %+v", job)
	}
	if job, _ := s.FinishCommand(ctx, machineLost.ID, CommandResult{State: "done", ExitCode: &code, Reported: true}); job.State != "lost" {
		t.Fatalf("a real end must never replace a machine-reported lost: %+v", job)
	}
	_ = project
	_ = worker
}

// A never-started `failed` the server inferred gives way the same way: the real end rewrites the "was never started" note in place and
// wakes nobody again. A refused start (FailCommandStart) is the machine's own answer, not an inference, and stays final.
func TestInferredNeverStartedGivesWayToTheRealEndInPlace(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID,
		RoomID: room.ID, Cmd: "true", CheckoutPath: "/tmp/wake"}, RequestKey{ActorKind: "agent", ActorID: worker.ID, Kind: "command_run", Key: "never-amend", Digest: "never-amend"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FailUnconfirmedCommand(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	stored, _ := s.CommandJobByAnyAgent(ctx, job.ID)
	if stored.State != "failed" || !stored.Inferred || stored.NoteMessageID == "" {
		t.Fatalf("the inferred never-started end: %+v", stored)
	}
	code := 3
	if job, err := s.FinishCommand(ctx, stored.ID, CommandResult{State: "failed", ExitCode: &code, Error: "exit status 3", Reported: true}); err != nil || job.State != "failed" || *job.ExitCode != 3 {
		t.Fatalf("the real end must replace the inference: %+v err=%v", job, err)
	}
	var notes int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE room_id=? AND wake_reason='command_finished'`, room.ID).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 1 {
		t.Fatalf("the replacement must wake nobody again: notes=%d", notes)
	}
	body := messageBody(t, s, stored.NoteMessageID)
	if !strings.Contains(body, "(exit 3)") {
		t.Fatalf("the note was not rewritten with the real outcome: %q", body)
	}
}

// The queued jobs a stop with cancel_commands closes read inferred too: the machine may have started one all the same, so its real end
// replaces the stop's `cancelled` row (whatever reason the stop wrote). The stop's closure posted no note (the event says not_woken), so
// the replacement wakes the agent exactly once with the real outcome.
func TestAgentStopCancelOfAQueuedJobGivesWayToTheRealEndInPlace(t *testing.T) {
	t.Parallel()
	s, project, room, worker := commandFixture(t)
	ctx := context.Background()
	notes := func() int64 {
		var count int64
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE room_id=? AND wake_reason='command_finished'`, room.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	newJob := func(key string) CommandJob {
		job, _, err := s.CreateCommandJob(ctx, CommandJob{AgentID: worker.ID, MachineID: "mch_wake", ProjectID: project.ID,
			RoomID: room.ID, Cmd: "true", CheckoutPath: "/tmp/wake"}, RequestKey{ActorKind: "agent", ActorID: worker.ID,
			Kind: "command_run", Key: key, Digest: key})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	for _, reason := range []string{CommandCancelledBeforeStart, "agent_stopped"} {
		before := notes()
		job := newJob("stop-cancel-" + reason)
		if err := s.Tx(ctx, func(tx *Tx) error { return tx.CancelAgentQueuedCommands(worker.ID, reason) }); err != nil {
			t.Fatal(err)
		}
		stored, _ := s.CommandJobByAnyAgent(ctx, job.ID)
		if stored.State != "cancelled" || stored.Error != reason || !stored.Inferred {
			t.Fatalf("a queued job the stop closed must read inferred for reason %q: %+v", reason, stored)
		}
		if notes() != before {
			t.Fatalf("the stop's closure must wake nobody (reason %q): notes=%d", reason, notes()-before)
		}
		code := 5
		if job, err := s.FinishCommand(ctx, stored.ID, CommandResult{State: "done", ExitCode: &code, Reported: true}); err != nil ||
			job.State != "done" || job.ExitCode == nil || *job.ExitCode != 5 || job.Error != "" {
			t.Fatalf("the real end must replace the stop's closure: %+v err=%v", job, err)
		}
		if notes() != before+1 {
			t.Fatalf("the replacement must wake the agent exactly once (reason %q): notes=%d", reason, notes()-before)
		}
		body := messageBody(t, s, lastMessageID(t, s, room.ID))
		if !strings.Contains(body, "finished (exit 5") || strings.Contains(body, "was cancelled") {
			t.Fatalf("the replacement note must carry the real outcome (reason %q): %q", reason, body)
		}
	}
}
