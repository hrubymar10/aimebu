package server

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// While a cache keep-alive ping of an agent runs, every call made with the agent's key is refused with 403 keep_alive_scope, before any handler: a ping
// that calls a tool anyway posts nothing and changes nothing. A call that follows the lift works again; another agent's key is never affected.
func TestKeepAliveScopeRefusesTheToolbox(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	lead, key := f.createToolAgent(t, "role_leader_default")
	_, otherKey := f.createToolAgentNamed(t, "role_worker_default", "other")
	var homeID string
	rooms, err := f.db.RoomsForProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range rooms {
		if item.Kind == "home" {
			homeID = item.ID
		}
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.AddMember(homeID, "agent", lead.ID) }); err != nil {
		t.Fatal(err)
	}
	roomCount := func() int {
		all, err := f.db.RoomsForProject(t.Context(), f.project.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	read := func(response *http.Response) string {
		defer response.Body.Close()
		data, _ := io.ReadAll(response.Body)
		return string(data)
	}
	runsHere := func(string) bool { return true }
	before := roomCount()
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "r1", AgentID: lead.ID, ScopeOn: true}, runsHere)
	if ack := <-machine.sendQueue; ack.Type != protocol.KeepAliveScopeAckFrame || ack.ReqID != "r1" {
		t.Fatalf("the supervisor waits for this answer: %+v", ack)
	}
	for name, response := range map[string]*http.Response{
		"read":  f.toolRequest(t, "/api/agent/rooms", key),
		"write": f.toolPost(t, "/api/agent/rooms", key, "scoped", map[string]string{"title": "A ping must not make this"}),
		"mcp tool call": f.toolPost(t, "/api/agent/mcp", key, "scoped-mcp-call", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": "create_room", "arguments": map[string]any{"request_key": "scoped-call-key", "title": "A ping must not make this either"}}}),
	} {
		status := response.StatusCode
		body := read(response)
		if name == "mcp tool call" {
			// The MCP endpoint itself answers, the refused tool call comes back as a tool error.
			if status != 200 || !strings.Contains(body, "keep_alive_scope") || !strings.Contains(body, `"isError":true`) {
				t.Fatalf("%s during a ping: %d %s", name, status, body)
			}
			continue
		}
		if status != 403 || !strings.Contains(body, "keep_alive_scope") {
			t.Fatalf("%s during a ping: %d %s", name, status, body)
		}
	}
	// Codex connects to the toolbox and lists its tools during a ping: a 403 there is fatal to its MCP client, and the tool list is part of the cached
	// prompt prefix.
	for name, method := range map[string]string{"initialize": "initialize", "tools/list": "tools/list"} {
		response := f.toolPost(t, "/api/agent/mcp", key, "scoped-mcp-"+method, map[string]any{"jsonrpc": "2.0", "id": 1, "method": method})
		if body := read(response); response.StatusCode != 200 || strings.Contains(body, "keep_alive_scope") {
			t.Fatalf("MCP %s during a ping: %d %s", name, response.StatusCode, body)
		}
	}
	if roomCount() != before {
		t.Fatal("a refused call changed something")
	}
	if response := f.toolRequest(t, "/api/agent/rooms", otherKey); response.StatusCode != 200 {
		t.Fatalf("another agent's key is not scoped: %d", response.StatusCode)
	}
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "r2", AgentID: lead.ID, ScopeOn: false}, runsHere)
	if ack := <-machine.sendQueue; ack.ReqID != "r2" {
		t.Fatalf("the lift is answered too: %+v", ack)
	}
	if response := f.toolPost(t, "/api/agent/rooms", key, "after", map[string]string{"title": "Real work"}); response.StatusCode != 200 && response.StatusCode != 201 {
		t.Fatalf("after the lift the toolbox works: %d", response.StatusCode)
	}
	if roomCount() != before+1 {
		t.Fatal("the real call after the lift did its work")
	}
}

// Only the machine that runs an agent may scope it (and an answer is sent only then), a lift by another machine does nothing, and a scope that is
// never lifted lapses by itself.
func TestKeepAliveScopeOnlyByTheAgentsMachineAndLapses(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "x", AgentID: "agt_not_here", ScopeOn: true}, func(string) bool { return false })
	if len(machine.sendQueue) != 0 || f.srv.keepAliveScoped("agt_not_here") {
		t.Fatal("a machine scoped an agent it does not run")
	}
	f.srv.scopeKeepAlive("agt_a", "mch_one", "", true)
	f.srv.scopeKeepAlive("agt_a", "mch_two", "", false)
	if !f.srv.keepAliveScoped("agt_a") {
		t.Fatal("another machine lifted the scope")
	}
	f.srv.kaScopeMu.Lock()
	f.srv.kaScope["agt_a"] = keepAliveScopeLease{machineID: "mch_one", until: time.Now().Add(-time.Second)}
	f.srv.kaScopeMu.Unlock()
	if f.srv.keepAliveScoped("agt_a") {
		t.Fatal("a scope nobody lifted must lapse")
	}
}

// A lift with no scope recorded (an empty map after a server restart, or one the TTL lapsed) is answered all the same: the state the supervisor
// wants already holds, and it must go on to its turn instead of waiting out an answer that never comes.
func TestKeepAliveScopeLiftWithoutAScopeIsAnswered(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "lift", AgentID: "agt_unscoped", ScopeOn: false}, func(string) bool { return true })
	select {
	case ack := <-machine.sendQueue:
		if ack.Type != protocol.KeepAliveScopeAckFrame || ack.ReqID != "lift" || ack.Result == "refused" {
			t.Fatalf("the lift of a scope nobody holds is answered as a lift: %+v", ack)
		}
	default:
		t.Fatal("the lift of a scope nobody holds got no answer at all")
	}
}

// A scope frame for an agent that is not on this machine connection is refused explicitly, to a supervisor that said it reads the refusal: the
// supervisor then fails what it was starting at once, with a reason, instead of waiting out an answer that was never coming. One that did not say
// so keeps the older silence (its answer would be read as success).
func TestKeepAliveScopeRefusedForAnAgentNotHere(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	machine.supportsScopeRefusal = true
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "lift", AgentID: "agt_not_here", ScopeOn: false}, func(string) bool { return false })
	select {
	case ack := <-machine.sendQueue:
		if ack.Type != protocol.KeepAliveScopeAckFrame || ack.ReqID != "lift" || ack.Result != "refused" || ack.Message == "" {
			t.Fatalf("the refusal names itself and why: %+v", ack)
		}
	default:
		t.Fatal("a scope frame for an agent that is not here got no answer at all")
	}
	older := connectHost(t, f, true)
	f.srv.handleKeepAliveScope(older, protocol.Frame{ReqID: "lift", AgentID: "agt_not_here", ScopeOn: false}, func(string) bool { return false })
	select {
	case ack := <-older.sendQueue:
		t.Fatalf("a supervisor that did not ask for refusals keeps the older silence: %+v", ack)
	case <-time.After(50 * time.Millisecond):
	}
}

// A scope frame the server does not apply leaves one log line naming the agent, the machine and the reason, so the next dropped or refused
// frame shows up in the server log instead of a silent gap. Not parallel: it swaps the process-wide log output.
func TestKeepAliveScopeNotAppliedLogsTheReason(t *testing.T) {
	var logs lockedBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	machine.supportsScopeRefusal = true
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "lift", AgentID: "agt_not_here", ScopeOn: false}, func(string) bool { return false })
	want := "keep_alive_scope not applied: agent=agt_not_here machine=" + machine.id + " scope_on=false gen= reason=the agent is not on this machine connection"
	if got := strings.Count(logs.String(), want); got != 1 {
		t.Fatalf("want one %q line, got %d in:\n%s", want, got, logs.String())
	}
	older := connectHost(t, f, true)
	f.srv.handleKeepAliveScope(older, protocol.Frame{ReqID: "lift", AgentID: "agt_not_here", ScopeOn: false}, func(string) bool { return false })
	if got := strings.Count(logs.String(), want); got != 2 {
		t.Fatalf("the drop is logged whatever the supervisor asked for, want 2, got %d in:\n%s", got, logs.String())
	}
	empty := connectHost(t, f, true)
	f.srv.handleKeepAliveScope(empty, protocol.Frame{ReqID: "lift", ScopeOn: false}, func(string) bool { return true })
	if got := strings.Count(logs.String(), "reason=the frame names no agent"); got != 1 {
		t.Fatalf("a frame that names no agent is logged too, got %d in:\n%s", got, logs.String())
	}
}

// A scope frame the server applies, but whose ack send fails (the machine's connection is gone or too slow to drain), leaves the supervisor waiting
// for an answer that never comes: it treats the ping as unstarted or the lift as unconfirmed. The failed send is logged with the agent, the machine
// and the reason, so the server log says why a confirmation never arrived. Not parallel: it swaps the process-wide log output.
func TestKeepAliveScopeAckNotSentIsLogged(t *testing.T) {
	var logs lockedBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	close(machine.done) // the machine is gone; its send answers ErrMachineUnavailable
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "lift", AgentID: "agt_a", ScopeOn: false}, func(string) bool { return true })
	want := "keep_alive_scope ack not sent: agent=agt_a machine=" + machine.id + " scope_on=false gen= reason="
	if got := strings.Count(logs.String(), want); got != 1 {
		t.Fatalf("want one %q line, got %d in:\n%s", want, got, logs.String())
	}
	// A refusal whose send fails is logged too (the refusal's own reason is in the not-applied line above it).
	gone := connectHost(t, f, true)
	gone.supportsScopeRefusal = true
	close(gone.done)
	f.srv.handleKeepAliveScope(gone, protocol.Frame{ReqID: "lift", AgentID: "agt_not_here", ScopeOn: false}, func(string) bool { return false })
	want = "keep_alive_scope ack not sent: agent=agt_not_here machine=" + gone.id + " scope_on=false gen= reason="
	if got := strings.Count(logs.String(), want); got != 1 {
		t.Fatalf("want one %q line, got %d in:\n%s", want, got, logs.String())
	}
}

// The supervisor of an unconfirmed ping renews its scope with the same "on" frame, and that extends the lease.
func TestKeepAliveScopeRenewalExtendsTheLease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.srv.scopeKeepAlive("agt_a", "mch_one", "", true)
	f.srv.kaScopeMu.Lock()
	f.srv.kaScope["agt_a"] = keepAliveScopeLease{machineID: "mch_one", until: time.Now().Add(time.Second)}
	f.srv.kaScopeMu.Unlock()
	f.srv.scopeKeepAlive("agt_a", "mch_one", "", true)
	f.srv.kaScopeMu.Lock()
	until := f.srv.kaScope["agt_a"].until
	f.srv.kaScopeMu.Unlock()
	if time.Until(until) < keepAliveScopeTTL-5*time.Second {
		t.Fatalf("a renewal must extend the lease to a whole TTL: %v left", time.Until(until))
	}
}

// A lift that names another ping than the one scoped now does not clear the scope: an owed lift of an old ping that arrives after a new ping's scope
// began is stale. A lift for the current ping clears it, and one without a ping named (an older supervisor) always does.
func TestKeepAliveScopeLateLiftOfAnOldPingDoesNotClearTheNewScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_new", true)
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_old", false)
	if !f.srv.keepAliveScoped("agt_a") {
		t.Fatal("a late lift of an older ping cleared the live scope")
	}
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_new", false)
	if f.srv.keepAliveScoped("agt_a") {
		t.Fatal("the lift of the current ping must clear the scope")
	}
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_new", true)
	f.srv.scopeKeepAlive("agt_a", "mch_one", "", false)
	if f.srv.keepAliveScoped("agt_a") {
		t.Fatal("a lift that names no ping applies")
	}
}

// Two lifts of the same ping leave the server in the same end state as one: the second lift of the same generation is a no-op, and a further lift of
// that generation after a repeated lift still leaves no lease behind.
func TestKeepAliveScopeRepeatedLiftOfTheSamePingLeavesNoLease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_x", true)
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_x", false)
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_x", false)
	if f.srv.keepAliveScoped("agt_a") {
		t.Fatal("a repeated lift of the same ping must leave the scope lifted")
	}
	f.srv.kaScopeMu.Lock()
	_, left := f.srv.kaScope["agt_a"]
	f.srv.kaScopeMu.Unlock()
	if left {
		t.Fatal("no lease is left after the repeated lift")
	}
	// A lift of the current generation after a repeated lift is still a no-op on an empty map.
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_x", false)
	f.srv.kaScopeMu.Lock()
	_, left = f.srv.kaScope["agt_a"]
	f.srv.kaScopeMu.Unlock()
	if f.srv.keepAliveScoped("agt_a") || left {
		t.Fatal("a further lift of the current generation must leave the map without the agent")
	}
	// The same holds when a scope is begun again for the generation and lifted twice.
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_x", true)
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_x", false)
	f.srv.scopeKeepAlive("agt_a", "mch_one", "ka_x", false)
	f.srv.kaScopeMu.Lock()
	_, left = f.srv.kaScope["agt_a"]
	f.srv.kaScopeMu.Unlock()
	if f.srv.keepAliveScoped("agt_a") || left {
		t.Fatal("a renewed scope lifted twice leaves no lease")
	}
}

// Through the real toolbox gate: while a ping is held in quarantine its supervisor renews the scope, so the toolbox stays refused (403) past the point
// where the first lease would have lapsed; a late lift of an older ping does not open it; the lift of the quarantined ping does.
func TestKeepAliveScopeStays403ThroughAQuarantineByRenewal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	lead, key := f.createToolAgent(t, "role_leader_default")
	runsHere := func(string) bool { return true }
	status := func(string) int {
		response := f.toolRequest(t, "/api/agent/rooms", key)
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode
	}
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "a", AgentID: lead.ID, ScopeOn: true, ScopeGen: "ka_stuck"}, runsHere)
	<-machine.sendQueue
	// The first lease is about to lapse (the ping ran, then its quarantine began): the supervisor renews it.
	f.srv.kaScopeMu.Lock()
	lease := f.srv.kaScope[lead.ID]
	lease.until = time.Now().Add(250 * time.Millisecond)
	f.srv.kaScope[lead.ID] = lease
	f.srv.kaScopeMu.Unlock()
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "b", AgentID: lead.ID, ScopeOn: true, ScopeGen: "ka_stuck"}, runsHere)
	<-machine.sendQueue
	time.Sleep(400 * time.Millisecond) // past the first lease
	if got := status("renewed"); got != 403 {
		t.Fatalf("a renewed scope must still refuse the toolbox after the first lease's end: %d", got)
	}
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "c", AgentID: lead.ID, ScopeOn: false, ScopeGen: "ka_older"}, runsHere)
	<-machine.sendQueue
	if got := status("late lift"); got != 403 {
		t.Fatalf("a late lift of an older ping must not open the toolbox: %d", got)
	}
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "d", AgentID: lead.ID, ScopeOn: false, ScopeGen: "ka_stuck"}, runsHere)
	<-machine.sendQueue
	if got := status("lifted"); got != 200 {
		t.Fatalf("the quarantine's lift opens the toolbox: %d", got)
	}
}

// A scope lift does not wait behind a transaction holding the store's single writer: the membership check reads from the read-only pool, so the ack
// arrives while the writer is busy. Red on the parent, where the check runs AgentRuntimeByID on the writer connection.
func TestKeepAliveScopeLiftIsAnsweredWhileTheStoreWriterIsBusy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	conn, _ := dialInstance(t, f, "scope-busy-writer", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- f.db.Tx(context.Background(), func(tx *store.Tx) error {
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("the writer transaction did not start")
	}
	released := false
	unblock := func() {
		if !released {
			released = true
			close(release)
		}
	}
	t.Cleanup(func() {
		unblock()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("writer transaction: %v", err)
			}
		case <-time.After(machineWaitGuard):
			t.Error("the writer transaction did not end after release")
		}
	})
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.KeepAliveScopeFrame, ReqID: "lift-busy", AgentID: agent.ID, ScopeOn: false})
	ack := waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.KeepAliveScopeAckFrame && frame.ReqID == "lift-busy"
	}, machineWaitGuard, "keep-alive scope lift ack while the store writer is busy")
	if ack.Result == protocol.ScopeRefused {
		t.Fatalf("the lift of an agent on this connection was refused: %+v", ack)
	}
	unblock()
}

// The supervisor recognises the refusal by this exact body (see keepAliveScopeRefusalBody there); it is written here as the supervisor expects it.
func TestKeepAliveScopeRefusalBodyIsStable(t *testing.T) {
	rec := httptest.NewRecorder()
	refuseKeepAliveScope(rec)
	const want = `{"error":"keep_alive_scope","message":"this is a cache keep-alive, not work: the toolbox is not available"}`
	if got := strings.TrimSpace(rec.Body.String()); got != want || rec.Code != 403 {
		t.Fatalf("refusal = %d %s, want 403 %s", rec.Code, got, want)
	}
}
