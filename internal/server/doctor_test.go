package server

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func TestDoctorDatabaseIntegrityTimeout(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	previous := doctorIntegrityTimeout
	doctorIntegrityTimeout = 0
	t.Cleanup(func() { doctorIntegrityTimeout = previous })
	key := readDoctorKeyFile(t, root)
	status, answer := doctorRequest(t, f, func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+key) })
	if status != 200 || answer.Database == nil || answer.Database.IntegrityCheck != "timeout" {
		t.Fatalf("status=%d database=%+v", status, answer.Database)
	}
}

func TestDoctorDatabaseConcurrentRequestIsBusy(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	key := readDoctorKeyFile(t, root)
	entered := make(chan struct{})
	release := make(chan struct{})
	previous := doctorIntegrityQuery
	doctorIntegrityQuery = func(ctx context.Context, conn *sql.Conn) (string, error) {
		close(entered)
		select {
		case <-release:
			return previous(ctx, conn)
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	t.Cleanup(func() { doctorIntegrityQuery = previous })
	first := make(chan int, 1)
	go func() {
		status, _ := doctorRequest(t, f, func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+key) })
		first <- status
	}()
	select {
	case <-entered:
	case <-time.After(waitGuard):
		timedOut(t, "the first request entering the integrity check", waitGuard)
	}
	status, _ := doctorRequest(t, f, func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+key) })
	if status != http.StatusTooManyRequests {
		t.Fatalf("parallel request status=%d, want 429", status)
	}
	close(release)
	if status := <-first; status != 200 {
		t.Fatalf("first request status=%d", status)
	}
}

func TestDoctorSessionsUsesDoctorGuard(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	request := func(key string) int {
		req, err := http.NewRequest(http.MethodGet, f.http.URL+"/api/doctor/sessions", nil)
		if err != nil {
			t.Fatal(err)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if status := request(""); status != 403 {
		t.Fatalf("no key status=%d", status)
	}
	if status := request(readDoctorKeyFile(t, root)); status != 200 {
		t.Fatalf("keyed status=%d", status)
	}
}

func doctorRequest(t *testing.T, f *fixture, mutate func(*http.Request)) (int, protocol.DoctorLive) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.http.URL+"/api/doctor", nil)
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var live protocol.DoctorLive
	if resp.StatusCode == 200 {
		if err := json.NewDecoder(resp.Body).Decode(&live); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, live
}

func readDoctorKeyFile(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "server", DoctorKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func TestDoctorKeyFileIsPrivateFreshAndRemoved(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	remove, err := f.srv.EnableDoctorKey(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "server", DoctorKeyFile)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", info, err)
	}
	if dir, err := os.Stat(filepath.Dir(path)); err != nil || dir.Mode().Perm()&0o077 != 0 {
		t.Fatalf("server dir: %v %v", dir, err)
	}
	first := readDoctorKeyFile(t, root)
	if len(first) != 64 {
		t.Fatalf("key %q is not 32 random bytes in hex", first)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("a temporary file was left behind: %v", entries)
	}
	remove()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the key survived shutdown: %v", err)
	}
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	if second := readDoctorKeyFile(t, root); second == first {
		t.Fatal("a new start must write a new key")
	}
}

func TestDoctorLiveAuthentication(t *testing.T) {
	f := newFixture(t)
	if status, _ := doctorRequest(t, f, nil); status != 403 {
		t.Fatalf("no key armed: %d", status)
	}
	root := t.TempDir()
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	key := readDoctorKeyFile(t, root)
	bearer := func(value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", value) }
	}
	for name, mutate := range map[string]func(*http.Request){
		"no credentials":   nil,
		"wrong key":        bearer("Bearer " + strings.Repeat("0", 64)),
		"key without type": bearer(key),
		"empty bearer":     bearer("Bearer "),
		"relayed by proxy": func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+key)
			r.Header.Set("X-Forwarded-For", "203.0.113.9")
		},
		"a login cookie": func(r *http.Request) { r.AddCookie(f.cookie) },
	} {
		if status, _ := doctorRequest(t, f, mutate); status != 403 {
			t.Errorf("%s: status %d, want 403", name, status)
		}
	}
	if status, live := doctorRequest(t, f, bearer("Bearer "+key)); status != 200 || len(live.Machines) == 0 {
		t.Fatalf("right key from loopback: %d %+v", status, live)
	}
}

func TestDoctorLiveRejectsANonLoopbackPeer(t *testing.T) {
	f := newFixture(t)
	if _, err := f.srv.EnableDoctorKey(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, remote := range []string{"192.0.2.7:4000", "[2001:db8::1]:4000", "not-an-address"} {
		req, _ := http.NewRequest(http.MethodGet, "/api/doctor", nil)
		req.RemoteAddr = remote
		req.Header.Set("Authorization", "Bearer "+f.srv.doctorKey)
		if f.srv.doctorAuthorized(req) {
			t.Errorf("%s was accepted", remote)
		}
	}
	for _, remote := range []string{"127.0.0.1:4000", "[::1]:4000", "[::ffff:127.0.0.1]:4000"} {
		req, _ := http.NewRequest(http.MethodGet, "/api/doctor", nil)
		req.RemoteAddr = remote
		req.Header.Set("Authorization", "Bearer "+f.srv.doctorKey)
		if !f.srv.doctorAuthorized(req) {
			t.Errorf("%s was refused", remote)
		}
	}
}

func TestSameHostPeer(t *testing.T) {
	for _, tt := range []struct {
		name        string
		peer, local string
		want        bool
	}{
		{"loopback v4", "127.0.0.1", "10.8.0.1", true},
		{"loopback v6", "::1", "10.8.0.1", true},
		{"v4-mapped loopback", "::ffff:127.0.0.1", "10.8.0.1", true},
		{"the server's own VPN address", "10.8.0.1", "10.8.0.1", true},
		{"the server's own v6 address", "fd00::1", "fd00::1", true},
		{"mapped form of the own address", "::ffff:10.8.0.1", "10.8.0.1", true},
		{"another host on the same network", "10.8.0.2", "10.8.0.1", false},
		{"a remote host and a loopback-accepted connection", "203.0.113.9", "127.0.0.1", false},
		{"no local address known", "10.8.0.1", "", false},
	} {
		peer := netip.MustParseAddr(tt.peer)
		var local netip.Addr
		if tt.local != "" {
			local = netip.MustParseAddr(tt.local)
		}
		if got := sameHostPeer(peer, local); got != tt.want {
			t.Errorf("%s: sameHostPeer(%s, %s) = %v, want %v", tt.name, tt.peer, tt.local, got, tt.want)
		}
	}
}

func TestDoctorAuthorizedUsesTheConnectionsLocalAddress(t *testing.T) {
	f := newFixture(t)
	if _, err := f.srv.EnableDoctorKey(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	request := func(remote, local string) *http.Request {
		req, _ := http.NewRequest(http.MethodGet, "/api/doctor", nil)
		req.RemoteAddr = remote
		req.Header.Set("Authorization", "Bearer "+f.srv.doctorKey)
		if local != "" {
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(&net.TCPAddr{IP: net.ParseIP(local), Port: 9997})))
		}
		return req
	}
	// AIMEBU_BIND set to a VPN address: the CLI dials it, so peer and local address are the same.
	if !f.srv.doctorAuthorized(request("10.8.0.1:51000", "10.8.0.1")) {
		t.Error("a peer that connected from the server's own bind address was refused")
	}
	if f.srv.doctorAuthorized(request("10.8.0.2:51000", "10.8.0.1")) {
		t.Error("another host on the VPN was accepted")
	}
	if f.srv.doctorAuthorized(request("10.8.0.1:51000", "")) {
		t.Error("with no local address known only loopback may pass")
	}
	req := request("10.8.0.1:51000", "10.8.0.1")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	if f.srv.doctorAuthorized(req) {
		t.Error("a relayed request passed because its peer was the server's own address")
	}
}

// addressListener serves a real socket on loopback but reports every connection as one from `remote` to a server at `local`. With the two equal
// that is what the server sees when `aimebu doctor --live` dials a VPN or LAN bind and the kernel uses the dialled address as the source too.
// Everything above the socket (net/http filling in the connection's local address, the allowlist, the doctor gate) runs as it does on that
// bind, but no packet leaves loopback: a real socket on a LAN address is what a macOS application firewall filters for a fresh unsigned test
// binary, so a dial through one times out until someone clicks Allow.
type addressListener struct {
	net.Listener
	local, remote netip.Addr
}

func (l addressListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	port := uint16(conn.RemoteAddr().(*net.TCPAddr).Port)
	return addressConn{Conn: conn, local: net.TCPAddrFromAddrPort(netip.AddrPortFrom(l.local, 9997)), remote: net.TCPAddrFromAddrPort(netip.AddrPortFrom(l.remote, port))}, nil
}

type addressConn struct {
	net.Conn
	local, remote net.Addr
}

func (c addressConn) LocalAddr() net.Addr  { return c.local }
func (c addressConn) RemoteAddr() net.Addr { return c.remote }

// A server bound to a non-loopback address of this machine, called through that address, as `doctor --live` does with AIMEBU_BIND set to
// a VPN address: the request's peer is the server's own address, and the doctor key then decides. The address is made up (a documentation
// range), so the test needs no network and runs in a container without one.
func TestDoctorLiveOverANonLoopbackBind(t *testing.T) {
	address := netip.MustParseAddr("192.0.2.7")
	f := newFixture(t)
	if _, err := f.srv.EnableDoctorKey(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	// Binding to such an address needs AIMEBU_ALLOW to let it in, as the setup docs say; the allowlist is a separate gate from the key.
	f.srv.Allow = append(f.srv.Allow, netip.PrefixFrom(address, 32))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(f.srv.Handler())
	server.Listener.Close()
	server.Listener = addressListener{Listener: listener, local: address, remote: address}
	server.Start()
	defer server.Close()
	get := func(key string) int {
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/api/doctor", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := get(f.srv.doctorKey); status != 200 {
		t.Fatalf("right key through %s: %d", address, status)
	}
	if status := get(strings.Repeat("0", 64)); status != 403 {
		t.Fatalf("wrong key through %s: %d", address, status)
	}
}

// The same listener for a peer that is not the server's own address: another host on the network is refused even with the right key.
func TestDoctorLiveRefusesAnotherHostOnANonLoopbackBind(t *testing.T) {
	f := newFixture(t)
	if _, err := f.srv.EnableDoctorKey(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	local, remote := netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("192.0.2.8")
	f.srv.Allow = append(f.srv.Allow, netip.PrefixFrom(remote, 32))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(f.srv.Handler())
	server.Listener.Close()
	server.Listener = addressListener{Listener: listener, local: local, remote: remote}
	server.Start()
	defer server.Close()
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/api/doctor", nil)
	req.Header.Set("Authorization", "Bearer "+f.srv.doctorKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("another host with the right key: %d, want 403", resp.StatusCode)
	}
}

func TestDoctorLiveReportsCapabilitiesAndLaunchers(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	key := readDoctorKeyFile(t, root)
	for _, query := range []string{
		`INSERT INTO machine_launcher(id,machine_id,tool,name,label,command,enabled,containerized) VALUES ('l1',?,'opencode','docker','OpenCode (Docker)','opencode-docker',1,1)`,
		`INSERT INTO machine_launcher(id,machine_id,tool,name,label,command,enabled) VALUES ('l2',?,'pi','custom','Pi','pi',0)`,
	} {
		if _, err := f.exec(query, f.machineID); err != nil {
			t.Fatal(err)
		}
	}
	// An old supervisor: it announces launchers and detect, nothing else.
	machine := &machineConn{id: f.machineID, done: make(chan struct{}), supportsLaunchers: true, supportsDetect: true,
		launchers: []protocol.LauncherRow{{LauncherDefinition: protocol.LauncherDefinition{ID: "l1"}, Available: true, Version: "1.0", Features: []string{"forward_env"}, FeatureProblem: "launcher too old"}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	_, live := doctorRequest(t, f, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) })
	var got *protocol.DoctorMachine
	for i := range live.Machines {
		if live.Machines[i].ID == f.machineID {
			got = &live.Machines[i]
		}
	}
	if got == nil || !got.Connected || !got.Approved {
		t.Fatalf("machine: %+v", live)
	}
	supported := map[string]bool{}
	for _, support := range got.Supports {
		supported[support.Flag] = support.Supported
		if support.Degrades == "" {
			t.Errorf("%s says nothing of what degrades", support.Flag)
		}
	}
	if supported["supports_tool_catalog_rev"] {
		t.Fatalf("capability flags: %v", supported)
	}
	if len(supported) != len(doctorCapabilities) || !supported["supports_launchers"] || !supported["supports_detect"] || supported["supports_worktree"] || supported["supports_stop_replay"] {
		t.Fatalf("capability flags: %v", supported)
	}
	byID := map[string]protocol.DoctorLauncher{}
	for _, launcher := range got.Launchers {
		byID[launcher.ID] = launcher
	}
	if l := byID["l1"]; !l.Reported || !l.Available || l.FeatureProblem != "launcher too old" || len(l.Features) != 1 || l.Version != "1.0" || !l.Containerized {
		t.Fatalf("l1: %+v", l)
	}
	if l := byID["l2"]; l.Reported || l.Enabled {
		t.Fatalf("l2: %+v", l)
	}
	// Once the machine is gone only the definitions remain: no flags.
	f.srv.machineMu.Lock()
	delete(f.srv.machines, f.machineID)
	f.srv.machineMu.Unlock()
	_, live = doctorRequest(t, f, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) })
	for _, machine := range live.Machines {
		if machine.ID == f.machineID && (machine.Connected || len(machine.Supports) != 0) {
			t.Fatalf("a disconnected machine reports capabilities: %+v", machine)
		}
	}
}

// The ensure-guard capability is named with what degrades without it: an older supervisor reports the flag false with
// the degradation text, a capable one reports it true, and both hellos carry the same flag set.
func TestDoctorWorktreeEnsureGuardCapability(t *testing.T) {
	f := newFixture(t)
	if _, err := f.srv.EnableDoctorKey(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ask := func(conn *machineConn) map[string]protocol.DoctorSupport {
		t.Helper()
		f.srv.machineMu.Lock()
		f.srv.machines[f.machineID] = conn
		f.srv.machineMu.Unlock()
		_, live := doctorRequest(t, f, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+f.srv.doctorKey) })
		supported := map[string]protocol.DoctorSupport{}
		for _, support := range live.Machines[0].Supports {
			supported[support.Flag] = support
		}
		return supported
	}
	older := ask(&machineConn{id: f.machineID, done: make(chan struct{})})
	flag, ok := older["supports_worktree_ensure_guard"]
	if !ok || flag.Supported {
		t.Fatalf("an older supervisor reported %+v", flag)
	}
	if flag.Degrades != "a clean room worktree left on another branch cannot be returned to the room branch by a spawn there, so the spawn stays refused with branch_conflict until the supervisor is updated" {
		t.Fatalf("degradation text: %q", flag.Degrades)
	}
	capable := ask(&machineConn{id: f.machineID, done: make(chan struct{}), supportsWorktree: true, supportsWorktreeEnsureGuard: true})
	if len(capable) != len(older) {
		t.Fatalf("the two hellos disagreed on the flag count: %d vs %d", len(capable), len(older))
	}
	for flagName := range older {
		if _, ok := capable[flagName]; !ok {
			t.Fatalf("the capable hello lost %s", flagName)
		}
	}
	if !capable["supports_worktree_ensure_guard"].Supported {
		t.Fatalf("a capable supervisor reported %+v", capable["supports_worktree_ensure_guard"])
	}
}
