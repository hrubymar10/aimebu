package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
)

// The launch here-document the incident died on: the shell's own sentence
// for a write that hit a full volume, the same text Go's syscall.ENOSPC
// carries.
const diskFullLaunchSentence = "no space left on device"

// diskFullIncidentLine is the verbatim stderr line the incident died with:
// a launch.sh here-document whose temp file hit a full volume.
const diskFullIncidentLine = "harness-docker/bin/lib/launch.sh: line 65: cannot create temp file for here document: No space left on device"

func TestDiskFullRecoverySkipsTheDiagnosticAndNamesTheCause(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, true)
	ctx := context.Background()
	// A readonly-verified turn would normally take the diagnostic; the disk-full
	// path must skip it, because a diagnostic writes too.
	policy, _ := json.Marshal(TurnPolicy{Capabilities: adapter.Capabilities{ReadonlyVerified: true}})
	if _, err := s.db.Exec(`UPDATE turn SET policy_json=? WHERE id=?`, string(policy), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{
		ExitCode: 1, ErrorEvent: "fork agent: " + syscall.ENOSPC.Error(),
	}); err != nil {
		t.Fatal(err)
	}
	var diagnostics int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='diagnostic'`, f.turn.ID).Scan(&diagnostics); err != nil {
		t.Fatal(err)
	}
	if diagnostics != 0 {
		t.Fatalf("a disk-full exit raised %d diagnostic turns; a diagnostic would fail the same way", diagnostics)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	item := items[0]
	if item.Kind != "recovery" || item.RecoveryPhase != diskFullReason {
		t.Fatalf("recovery item phase=%q kind=%q", item.RecoveryPhase, item.Kind)
	}
	if strings.Join(item.Options, ",") != "Resume,Retry,Abandon" {
		t.Fatalf("options %v", item.Options)
	}
	for _, want := range []string{"out of space", diskFullLaunchSentence, "Health"} {
		if !strings.Contains(item.Question, want) {
			t.Fatalf("question %q misses %q", item.Question, want)
		}
	}
	var marked string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.disk_full') FROM event WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, f.turn.ID).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked != "1" {
		t.Fatalf("exit event carries disk_full=%q", marked)
	}
}

func TestDiskFullRecoveryStaysWithThePeople(t *testing.T) {
	t.Parallel()
	s, f, _, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{
		ExitCode: 1, StderrTail: diskFullIncidentLine,
	}); err != nil {
		t.Fatal(err)
	}
	// Every worker_recovery note counts: on the parent this death takes the ordinary failure path, which hands the recovery to the
	// worker's manager, and the disk-full classification must keep it with the people instead.
	var notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='worker_recovery'`, lead.ID).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 0 {
		t.Fatalf("the disk-full recovery was handed to the lead (%d notes); resuming into a full volume repeats the death", notes)
	}
}

func TestDiskFullStartFailureOffersRetryAlone(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{
		ExitCode: 126, StartFailure: true, DefiniteFailure: true,
		ErrorSummary: "launch failed: " + syscall.ENOSPC.Error(),
		ErrorEvent:   "launch failed: " + syscall.ENOSPC.Error(),
	}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	if strings.Join(items[0].Options, ",") != "Retry,Abandon" {
		t.Fatalf("options %v; a launch that never started has nothing to resume", items[0].Options)
	}
	if !strings.Contains(items[0].Question, "could not start") {
		t.Fatalf("question %q", items[0].Question)
	}
	if items[0].RecoveryPhase != diskFullReason {
		t.Fatalf("phase %q", items[0].RecoveryPhase)
	}
}

func TestDiskFullSummaryAloneDoesNotClassify(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	// A turn that succeeded while its result text merely talked about a full disk: the summary is the agent's own output, so it must not
	// classify the exit, raise a disk_full card or refuse a later Resume.
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{
		ExitCode: 0, ErrorSummary: "cleaned up after " + diskFullIncidentLine,
	}); err != nil {
		t.Fatal(err)
	}
	var marked sql.NullString
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.disk_full') FROM event WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, f.turn.ID).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked.String == "1" {
		t.Fatal("a successful turn whose summary named a full disk carries the disk_full mark")
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	s.diskVolume = func(string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/data", FreeBytes: 1 << 30, TotalBytes: 100 << 30}, nil
	}
	// The lead takes the ordinary recovery decision the summary-only exit produced; a disk-full refusal must not stand in its way.
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 {
		t.Fatalf("lead recoveries=%+v err=%v", recoveries, err)
	}
	decision, _, err := s.DecideRecoveryAsAgent(ctx, recoveries[0].ID, lead.ID, "lead-key", "resume", "", recoveries[0].Rev)
	if err != nil {
		t.Fatalf("lead resume refused: %v", err)
	}
	if decision.TurnID == "" {
		t.Fatal("lead resume produced no continuation")
	}
}

func TestDiskFullSummaryOnAFailedTurnDoesNotClassify(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	// A failed exit whose only disk-full mention is the summary: without the failure's own text naming the disk, the ordinary failure
	// path keeps the turn, no disk_full card is raised and no diagnostic is skipped.
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{
		ExitCode: 1, ErrorSummary: "the harness mentioned " + diskFullIncidentLine,
	}); err != nil {
		t.Fatal(err)
	}
	var marked sql.NullString
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.disk_full') FROM event WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, f.turn.ID).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked.String == "1" {
		t.Fatal("a failed turn classified from its summary alone carries the disk_full mark")
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	if items[0].RecoveryPhase == diskFullReason {
		t.Fatalf("phase %q came from the summary alone", items[0].RecoveryPhase)
	}
}

func TestDiskFullIncidentSentenceClassified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		exit adapter.ExitInfo
	}{
		{"error event", adapter.ExitInfo{ExitCode: 1, ErrorEvent: diskFullIncidentLine}},
		{"stderr tail", adapter.ExitInfo{ExitCode: 1, StderrTail: diskFullIncidentLine}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, owner := recoveryFixture(t, false)
			ctx := context.Background()
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, tc.exit); err != nil {
				t.Fatal(err)
			}
			items, err := s.InboxForUser(ctx, owner)
			if err != nil || len(items) != 1 {
				t.Fatalf("human inbox=%+v err=%v", items, err)
			}
			if items[0].RecoveryPhase != diskFullReason {
				t.Fatalf("phase %q", items[0].RecoveryPhase)
			}
			if !strings.Contains(items[0].Question, "here document") {
				t.Fatalf("question %q does not quote the incident sentence", items[0].Question)
			}
		})
	}
}

func TestResumeDiskFullRefusedUntilSpaceReturns(t *testing.T) {
	t.Parallel()
	s, f, owner, _ := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{
		ExitCode: 1, ErrorEvent: "write failed: " + syscall.ENOSPC.Error(),
	}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	s.diskVolume = func(string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/data", FreeBytes: 1 << 30, TotalBytes: 100 << 30}, nil
	}
	if _, _, err := s.DecideRecovery(ctx, items[0].ID, owner, "resume-key", "resume", int(items[0].Rev)); err == nil {
		t.Fatal("resume on a full volume was taken")
	} else {
		var refused *DiskFullRefusalError
		if !errors.As(err, &refused) || !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("resume err = %v, want DiskFullRefusalError", err)
		}
		for _, want := range []string{"/data", "Health"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("refusal %q misses %q", err.Error(), want)
			}
		}
	}
	s.diskVolume = func(string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/data", FreeBytes: 10 << 30, TotalBytes: 100 << 30}, nil
	}
	decision, _, err := s.DecideRecovery(ctx, items[0].ID, owner, "resume-key", "resume", int(items[0].Rev))
	if err != nil || decision.TurnID == "" {
		t.Fatalf("resume after space returned: %+v %v", decision, err)
	}
}

func TestDiskFullEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		want bool
	}{
		{syscall.ENOSPC.Error(), true},
		{"launch failed: ENOSPC while writing journal", true},
		{"fork agent: No space left on device", true},
		{diskFullIncidentLine, true},
		{"disk quota exceeded", false},
		{"the path /mnt/enospcdata is missing", false},
		{"", false},
	} {
		if got := diskFullEvidence(tc.text); got != tc.want {
			t.Fatalf("diskFullEvidence(%q) = %t", tc.text, got)
		}
	}
}
