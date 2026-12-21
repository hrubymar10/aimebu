package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// symlinkFixture makes a real folder, a link to it, and the two spellings of a
// folder inside it: the checkout a room stores may reach its folder through
// either.
type symlinkFixture struct {
	real, alias, realCheckout, aliasCheckout string
}

func newSymlinkFixture(t *testing.T) symlinkFixture {
	t.Helper()
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(real, "task"), 0700); err != nil {
		t.Fatal(err)
	}
	return symlinkFixture{real: real, alias: alias,
		realCheckout: filepath.Join(real, "task"), aliasCheckout: filepath.Join(alias, "task")}
}

// T1: a checkout spelled through a link is admitted by the folder it resolves
// to, and translates exactly as its resolved spelling does — through a link to
// the checkout itself and through a link to a parent of it.
func TestLauncherCheckoutAcceptsSymlinkedSpelling(t *testing.T) {
	f := newSymlinkFixture(t)
	def := protocol.LauncherDefinition{ID: "mln_link", Tool: "claude", Name: "custom", Enabled: true,
		VisibleRoots: []string{f.real},
		PathMaps:     []protocol.LauncherPathMap{{Host: f.real, Visible: "/workspace"}}}
	viaReal, err := launcherCheckout(def, f.realCheckout)
	if err != nil {
		t.Fatal(err)
	}
	viaAlias, err := launcherCheckout(def, f.aliasCheckout)
	if err != nil {
		t.Fatalf("a symlinked spelling of the checkout was refused: %v", err)
	}
	if viaAlias != viaReal || viaAlias != "/workspace/task" {
		t.Fatalf("alias translation %q, want the realpath call's %q", viaAlias, viaReal)
	}
	// A mapping whose host side is spelled through a link matches the checkout's resolved folder too.
	mapped := def
	mapped.PathMaps = []protocol.LauncherPathMap{{Host: f.alias, Visible: "/linked"}}
	viaMapped, err := launcherCheckout(mapped, f.realCheckout)
	if err != nil {
		t.Fatal(err)
	}
	if viaMapped != "/linked/task" {
		t.Fatalf("a symlinked mapping host did not match: %q", viaMapped)
	}
}

// T2: a symlink whose target the visible roots do not hold is refused for the
// folder it resolves to, and a link to a missing folder is still the gone case.
func TestLauncherCheckoutSymlinkRefusals(t *testing.T) {
	f := newSymlinkFixture(t)
	inside := filepath.Join(f.real, "inside")
	if err := os.MkdirAll(inside, 0700); err != nil {
		t.Fatal(err)
	}
	def := protocol.LauncherDefinition{ID: "mln_roots", Tool: "claude", Enabled: true, VisibleRoots: []string{inside}}
	if _, err := launcherCheckout(def, f.realCheckout); err == nil || err.Error() != "checkout is outside launcher visible roots" {
		t.Fatalf("outside-roots refusal: %v", err)
	}
	gone := filepath.Join(f.alias, "missing")
	_, err := launcherCheckout(def, gone)
	if err == nil || err.Error() != protocol.SpawnCheckoutGonePrefix+gone {
		t.Fatalf("gone refusal: %v", err)
	}
	// A path that exists but resolves nowhere names itself in the refusal: the
	// old text still claimed the path had to be canonical.
	loop := filepath.Join(f.real, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	_, err = launcherCheckout(def, loop)
	if err == nil || err.Error() != "checkout path does not resolve on this machine: "+loop {
		t.Fatalf("resolve-failure refusal: %v", err)
	}
}

// T16: ApplyLauncher fills the spec's path maps with the hosts resolved
// through their symlinks, in a slice of its own: the launcher row's own maps
// keep the spelling its owner configured, and Visible passes through exactly.
func TestApplyLauncherCanonicalizesPathMapHosts(t *testing.T) {
	f := newSymlinkFixture(t)
	row := protocol.LauncherRow{Available: true,
		PathMaps: []protocol.LauncherPathMap{{Host: f.alias, Visible: "/workspace"}}}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{Tool: "fake"}, CheckoutPath: f.realCheckout}
	if _, err := ApplyLauncher(&spec, row, f.realCheckout); err != nil {
		t.Fatal(err)
	}
	if len(spec.LauncherPathMaps) != 1 || spec.LauncherPathMaps[0].Host != f.real {
		t.Fatalf("spec host maps = %+v, want the realpath %q", spec.LauncherPathMaps, f.real)
	}
	if row.PathMaps[0].Host != f.alias {
		t.Fatalf("the launcher row's own map was rewritten: %+v", row.PathMaps)
	}
	if spec.LauncherPathMaps[0].Visible != "/workspace" {
		t.Fatalf("Visible changed: %+v", spec.LauncherPathMaps)
	}
	// A host that resolves nowhere keeps its configured spelling.
	missing := filepath.Join(f.real, "missing")
	missingRow := protocol.LauncherRow{Available: true,
		PathMaps: []protocol.LauncherPathMap{{Host: missing, Visible: "/gone"}}}
	missingSpec := adapter.TurnSpec{Agent: adapter.AgentSpec{Tool: "fake"}, CheckoutPath: f.realCheckout}
	if _, err := ApplyLauncher(&missingSpec, missingRow, f.realCheckout); err != nil {
		t.Fatal(err)
	}
	if len(missingSpec.LauncherPathMaps) != 1 || missingSpec.LauncherPathMaps[0].Host != missing {
		t.Fatalf("an unresolvable host lost its spelling: %+v", missingSpec.LauncherPathMaps)
	}
	if missingRow.PathMaps[0].Host != missing {
		t.Fatalf("the launcher row's own map was rewritten: %+v", missingRow.PathMaps)
	}
}

// ApplyLauncher carries each visible root and path-map host of a containerized launcher as both its configured spelling and the folder it
// resolves to, once each. A native launcher carries no readable roots: its checkout is the only adapter-visible root.
func TestApplyLauncherCarriesConfiguredAndResolvedReadableRoots(t *testing.T) {
	f := newSymlinkFixture(t)
	row := protocol.LauncherRow{Available: true, Containerized: true,
		VisibleRoots: []string{f.real},
		PathMaps:     []protocol.LauncherPathMap{{Host: f.alias, Visible: "/workspace"}}}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{Tool: "fake"}, CheckoutPath: f.realCheckout}
	if _, err := ApplyLauncher(&spec, row, f.realCheckout); err != nil {
		t.Fatal(err)
	}
	want := []string{f.real, f.alias}
	if !reflect.DeepEqual(spec.LauncherReadableRoots, want) {
		t.Fatalf("LauncherReadableRoots = %q, want %q", spec.LauncherReadableRoots, want)
	}
	if row.PathMaps[0].Host != f.alias {
		t.Fatalf("the launcher row's own spelling was rewritten: %+v", row)
	}

	nativeRow := protocol.LauncherRow{Available: true,
		VisibleRoots: []string{f.real},
		PathMaps:     []protocol.LauncherPathMap{{Host: f.alias, Visible: "/workspace"}}}
	nativeSpec := adapter.TurnSpec{Agent: adapter.AgentSpec{Tool: "fake"}, CheckoutPath: f.realCheckout,
		LauncherReadableRoots: []string{"stale"}}
	if _, err := ApplyLauncher(&nativeSpec, nativeRow, f.realCheckout); err != nil {
		t.Fatal(err)
	}
	if len(nativeSpec.LauncherReadableRoots) != 0 {
		t.Fatalf("a native launcher carried readable roots: %q", nativeSpec.LauncherReadableRoots)
	}
}

// T4: the launch spelling is compared as resolved forms, so the checkout may be
// named through a link and the launch through the other spelling.
func TestLaunchSpellingAcceptsSpellingsOfASymlinkedCheckout(t *testing.T) {
	f := newSymlinkFixture(t)
	other := filepath.Join(f.real, "elsewhere")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if got := launchSpelling(f.realCheckout, f.aliasCheckout); got != f.realCheckout {
		t.Fatalf("the realpath spelling of a link-named checkout: %q", got)
	}
	if got := launchSpelling(f.aliasCheckout, f.realCheckout); got != f.aliasCheckout {
		t.Fatalf("the alias spelling of a realpath checkout: %q", got)
	}
	if got := launchSpelling(f.aliasCheckout, f.aliasCheckout); got != "" {
		t.Fatalf("the checkout's own spelling needs none: %q", got)
	}
	if got := launchSpelling(other, f.realCheckout); got != "" {
		t.Fatalf("a spelling of another folder: %q", got)
	}
}

// T3: a spawn whose checkout is spelled through a link is admitted like the
// folder itself, with the agent key written.
func TestSpawnAcceptsASymlinkedCheckout(t *testing.T) {
	f := newSymlinkFixture(t)
	j, err := openJournalForTest(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	c := NewClient("machine", "key", "http://127.0.0.1:9897", j, adapter.NewFake())
	frame := protocol.Frame{AgentID: "agt_alias", Generation: 0, AgentKey: "aak_" + strings.Repeat("a", 43), CheckoutPath: f.aliasCheckout}
	if result := c.applySpawn(frame); result.Result != "ok" {
		t.Fatalf("a symlinked checkout spawn: %+v", result)
	}
	if c.keyOf(frame.AgentID) == "" {
		t.Fatal("an accepted spawn wrote no agent key")
	}
}

// T6: a worktree target and a live turn's checkout spelled through different
// links of one folder still meet as the same folder.
func TestWorktreeProcessInUseComparesResolvedPaths(t *testing.T) {
	f := newSymlinkFixture(t)
	c := &Client{}
	c.mu.Lock()
	c.active = map[string]string{"agt_x": "turn_x"}
	c.activeTurns = map[string]activeTurn{"agt_x": {checkout: f.realCheckout}}
	c.mu.Unlock()
	if !c.worktreeProcessInUse(f.aliasCheckout) {
		t.Fatal("a target spelled through a link missed the active turn at the realpath")
	}
	c.mu.Lock()
	c.activeTurns = map[string]activeTurn{"agt_x": {checkout: f.aliasCheckout}}
	c.mu.Unlock()
	if !c.worktreeProcessInUse(f.realCheckout) {
		t.Fatal("a realpath target missed the active turn spelled through a link")
	}
}

// specRecordingFake records every spec Start receives, over the fake's own
// behaviour.
type specRecordingFake struct {
	*adapter.Fake
	mu    sync.Mutex
	specs map[string]adapter.TurnSpec
}

func newSpecRecordingFake() *specRecordingFake {
	return &specRecordingFake{Fake: adapter.NewFake(), specs: map[string]adapter.TurnSpec{}}
}

func (f *specRecordingFake) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	f.specs[spec.TurnID] = spec
	f.mu.Unlock()
	return f.Fake.Start(ctx, spec)
}

// runOneDelivery delivers one frame through a full RunOnce and answers with the
// turn's end frame.
func runOneDelivery(t *testing.T, c *Client, peer *machinePeer, delivery protocol.Delivery, turnID string) protocol.Frame {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- peer.ran(c.RunOnce(ctx)) }()
	peer.out <- protocol.DeliverFrame(delivery)
	process := peer.next(t, protocol.Process)
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("RunOnce did not return")
	}
	return process
}

// T13/T14/T8: a delivery whose checkout is spelled through a link starts the
// harness in the checkout's resolved folder, and in the launch spelling the
// server named when the checkout itself is that spelling.
func TestDeliveryResolvesSymlinkedCheckoutForTheHarness(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	f := newSymlinkFixture(t)
	peer := newMachinePeer(t, activeAck("agt_alias"))
	j, err := openJournalForTest(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	rec := newSpecRecordingFake()
	rec.ScriptDefault(adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 0}})
	c := NewClient("machine", "key", peer.server.URL, j, rec)
	c.OnError = func(error) {}
	if err := c.setAgentKey("agt_alias", "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	delivery := testDelivery("agt_alias", "turn_alias", "fake", "test", f.aliasCheckout)
	delivery.LaunchPath = f.aliasCheckout // the alias case: the session was saved under the stored spelling
	process := runOneDelivery(t, c, peer, delivery.Delivery(), "turn_alias")
	if process.TurnID != "turn_alias" || process.Exit == nil || process.Exit.ExitCode != 0 {
		t.Fatalf("the symlinked delivery did not run cleanly: %+v", process)
	}
	rec.mu.Lock()
	spec, ok := rec.specs["turn_alias"]
	rec.mu.Unlock()
	if !ok {
		t.Fatal("the adapter saw no spec")
	}
	if spec.CheckoutPath != f.realCheckout {
		t.Fatalf("the harness was started at %q, want the realpath %q", spec.CheckoutPath, f.realCheckout)
	}
	if spec.LaunchPath != f.aliasCheckout {
		t.Fatalf("the launch spelling was not kept: %q, want %q", spec.LaunchPath, f.aliasCheckout)
	}
}

// T13 (legacy copy): the v1 session copy of a delivery spelled through a link
// stages into the checkout's resolved folder.
func TestDeliveryCopiesLegacySessionIntoTheResolvedCheckout(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	f := newSymlinkFixture(t)
	source := t.TempDir()
	handle := "legacy-1"
	if err := os.WriteFile(filepath.Join(source, "sess_"+handle+".jsonl"), []byte("session\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", source)
	peer := newMachinePeer(t, activeAck("agt_alias"))
	j, err := openJournalForTest(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	rec := newSpecRecordingFake()
	rec.ScriptDefault(adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 0}})
	c := NewClient("machine", "key", peer.server.URL, j, rec)
	c.OnError = func(error) {}
	c.ConfigDir = t.TempDir()
	if err := c.setAgentKey("agt_alias", "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	delivery := testDelivery("agt_alias", "turn_copy", "pi", "test", f.aliasCheckout)
	delivery.ImportLegacySession = true
	delivery.NativeSessionStarted = true
	delivery.NativeSessionHandle = handle
	process := runOneDelivery(t, c, peer, delivery.Delivery(), "turn_copy")
	if process.TurnID != "turn_copy" || process.Exit == nil || process.Exit.ExitCode != 0 {
		t.Fatalf("the copy delivery did not run cleanly: %+v", process)
	}
	sum := sha256.Sum256([]byte("agt_alias"))
	staged := filepath.Join(f.realCheckout, ".aimebu", "pi-sessions", hex.EncodeToString(sum[:]), "sess_"+handle+".jsonl")
	data, err := os.ReadFile(staged)
	if err != nil {
		t.Fatalf("the session was not staged under the resolved checkout: %v", err)
	}
	if string(data) != "session\n" {
		t.Fatalf("staged session = %q", data)
	}
}

// T9: a command on a checkout spelled through a link starts, its server-named
// log path is rewritten onto the resolved folder, and the guard names the
// resolved checkout.
func TestCommandStartResolvesSymlinkedCheckoutAndLogPath(t *testing.T) {
	guardTestClient(t)
	c, _, _ := commandTestClient(t)
	f := newSymlinkFixture(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	// The server names the log under the checkout as it stored it; the file does not exist yet.
	storedLog := filepath.Join(f.aliasCheckout, ".aimebu", "commands", "cmd_link.log")
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_link", AgentID: "agt_one", Generation: 1,
		CheckoutPath: f.aliasCheckout, Cmd: "env", TimeoutSeconds: 60, LogPath: storedLog})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	if result.LogPath == storedLog || !strings.HasPrefix(result.LogPath, f.realCheckout+string(filepath.Separator)) {
		t.Fatalf("log path %q was not rewritten onto the resolved checkout %q", result.LogPath, f.realCheckout)
	}
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "AIMEBU_GUARD_CHECKOUT="+f.realCheckout) {
		t.Errorf("the guard env does not name the resolved checkout")
	}
	// The log is readable by the server's own spelling too: the link resolves there.
	if _, err := os.ReadFile(storedLog); err != nil {
		t.Errorf("the log is not readable through the stored spelling: %v", err)
	}
}

// A launcher's version probe runs from the checkout as spelled; a symlinked
// spelling inspects like the folder itself.
func TestLauncherVersionProbeRunsFromASymlinkedCheckout(t *testing.T) {
	f := newSymlinkFixture(t)
	command := filepath.Join(f.real, "launcher")
	if err := testenv.WriteExecutable(command, []byte("#!/bin/sh\necho fake 1.0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	def := protocol.LauncherDefinition{ID: "mln_probe", Tool: "claude", Name: "probe", Command: command, Enabled: true}
	row, err := inspectLauncher(def, f.aliasCheckout)
	if err != nil || !row.Available || row.Version != "fake 1.0" {
		t.Fatalf("row=%+v err=%v", row, err)
	}
}
