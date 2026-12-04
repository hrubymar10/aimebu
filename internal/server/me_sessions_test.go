package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

const ownerPassword = "correct horse battery staple"

type signedIn struct {
	cookie *http.Cookie
	csrf   string
}

// signIn opens one more session for the login, as a browser with the given User-Agent.
func (f *fixture) signIn(t *testing.T, login, password, agent string) signedIn {
	t.Helper()
	data, _ := json.Marshal(map[string]string{"login": login, "password": password})
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/login", strings.NewReader(string(data)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", agent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("sign in %s: %d", login, resp.StatusCode)
	}
	var body struct {
		CSRFToken string `json:"csrf_token"`
	}
	json.NewDecoder(resp.Body).Decode(&body)
	return signedIn{resp.Cookies()[0], body.CSRFToken}
}

func (f *fixture) as(t *testing.T, who signedIn, method, path string, body any) (int, []byte) {
	t.Helper()
	resp := f.requestAs(t, who.cookie, who.csrf, method, path, body)
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

type sessionRow struct {
	ID       string `json:"id"`
	Created  string `json:"created_at"`
	LastSeen string `json:"last_seen_at"`
	Device   string `json:"device"`
	IP       string `json:"ip"`
	Current  bool   `json:"current"`
}

func (f *fixture) sessions(t *testing.T, who signedIn) []sessionRow {
	t.Helper()
	status, data := f.as(t, who, "GET", "/api/me/sessions", nil)
	if status != 200 {
		t.Fatalf("list sessions: %d %s", status, data)
	}
	var out struct {
		Sessions []sessionRow `json:"sessions"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out.Sessions
}

const (
	chromeMac  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"
	firefoxWin = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:132.0) Gecko/20100101 Firefox/132.0"
)

func TestSessionListShowsDeviceAndNeverTheTokenOrItsHash(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	mac := f.signIn(t, "owner", ownerPassword, chromeMac)
	win := f.signIn(t, "owner", ownerPassword, firefoxWin)
	status, raw := f.as(t, win, "GET", "/api/me/sessions", nil)
	if status != 200 {
		t.Fatal(status)
	}
	for _, secret := range []string{mac.cookie.Value, win.cookie.Value, f.cookie.Value, mac.csrf} {
		sum := sha256.Sum256([]byte(secret))
		if strings.Contains(string(raw), secret) || strings.Contains(string(raw), hex.EncodeToString(sum[:])) {
			t.Fatalf("the list leaks a token, its hash or a CSRF token: %s", raw)
		}
	}
	rows := f.sessions(t, win)
	if len(rows) != 3 {
		t.Fatalf("sessions = %+v", rows)
	}
	current := 0
	devices := map[string]bool{}
	for _, row := range rows {
		if !strings.HasPrefix(row.ID, "ses_") || row.Created == "" || row.LastSeen == "" || row.IP == "" {
			t.Fatalf("row %+v", row)
		}
		if row.Current {
			current++
			if row.Device != "Firefox on Windows" {
				t.Fatalf("this device = %q", row.Device)
			}
		}
		devices[row.Device] = true
	}
	if current != 1 || !devices["Chrome on macOS"] {
		t.Fatalf("current=%d devices=%v", current, devices)
	}
}

func TestPasswordChangeNeedsTheCurrentPasswordAndFollowsThePolicy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := signedIn{f.cookie, f.csrf}
	if status, body := f.as(t, me, "POST", "/api/me/password", map[string]string{"current_password": "not it at all", "new_password": "a brand new password"}); status != 403 || !strings.Contains(string(body), "invalid_credentials") {
		t.Fatalf("wrong current = %d %s", status, body)
	}
	if status, body := f.as(t, me, "POST", "/api/me/password", map[string]string{"current_password": ownerPassword, "new_password": "short"}); status != 400 || !strings.Contains(string(body), "invalid_password") {
		t.Fatalf("weak new = %d %s", status, body)
	}
	// Without the CSRF token the same call is refused.
	resp := f.request("POST", "/api/me/password", map[string]string{"current_password": ownerPassword, "new_password": "a brand new password"}, false)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("no csrf = %d", resp.StatusCode)
	}
	// Nothing changed: the old password still signs in.
	f.signIn(t, "owner", ownerPassword, "x")
}

func TestPasswordChangeIsThrottledLikeSignIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := signedIn{f.cookie, f.csrf}
	for i := 0; i < 5; i++ {
		if status, _ := f.as(t, me, "POST", "/api/me/password", map[string]string{"current_password": "wrong guess " + string(rune('a'+i)), "new_password": "a brand new password"}); status != 403 {
			t.Fatalf("guess %d = %d", i, status)
		}
	}
	// Five free failures, then backoff: even the right password is held.
	resp := f.requestAs(t, me.cookie, me.csrf, "POST", "/api/me/password", map[string]string{"current_password": "wrong guess f", "new_password": "a brand new password"})
	resp.Body.Close()
	resp = f.requestAs(t, me.cookie, me.csrf, "POST", "/api/me/password", map[string]string{"current_password": ownerPassword, "new_password": "a brand new password"})
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("after the free guesses = %d retry-after=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

func TestPasswordChangeRevokesOtherSessionsAndKeepsThisOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := signedIn{f.cookie, f.csrf}
	other := f.signIn(t, "owner", ownerPassword, chromeMac)
	status, body := f.as(t, me, "POST", "/api/me/password", map[string]string{"current_password": ownerPassword, "new_password": "a brand new password"})
	if status != 200 || !strings.Contains(string(body), `"revoked_sessions":1`) {
		t.Fatalf("change = %d %s", status, body)
	}
	if status, _ := f.as(t, other, "GET", "/api/me", nil); status != 401 {
		t.Fatalf("the other session after the change = %d", status)
	}
	if status, _ := f.as(t, me, "GET", "/api/me", nil); status != 200 {
		t.Fatalf("this session after the change = %d", status)
	}
	data, _ := json.Marshal(map[string]string{"login": "owner", "password": ownerPassword})
	resp, err := http.Post(f.http.URL+"/api/login", "application/json", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("old password signs in: %d", resp.StatusCode)
	}
	f.signIn(t, "owner", "a brand new password", "x")
}

func TestOverlappingPasswordChangesHaveOneWinner(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
	sessions := []signedIn{
		f.signIn(t, "owner", ownerPassword, chromeMac),
		f.signIn(t, "owner", ownerPassword, firefoxWin),
	}
	type result struct {
		status   int
		body     string
		password string
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for i, who := range sessions {
		go func(i int, who signedIn) {
			password := []string{"first winning password", "second winning password"}[i]
			payload, _ := json.Marshal(map[string]string{"current_password": ownerPassword, "new_password": password})
			req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/me/password", strings.NewReader(string(payload)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", who.csrf)
			req.Header.Set("X-Forwarded-For", []string{"198.51.100.1", "198.51.100.2"}[i])
			req.AddCookie(who.cookie)
			<-start
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- result{body: err.Error()}
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			results <- result{resp.StatusCode, string(body), password}
		}(i, who)
	}
	close(start)
	a, b := <-results, <-results
	if a.status != 200 {
		a, b = b, a
	}
	// The loser is rejected, but how depends on where it was when the winner committed: 401 when the winner's revoke-others already ended
	// its session, 403 when it reached the password check after the change, 409 stale_credential when both passed those checks. The
	// 409 compare-and-set is covered without a race in internal/store (TestChangeUserPasswordRejectsAStaleHashAndRevokedSession).
	loserRejected := b.status == 401 || b.status == 403 || (b.status == 409 && strings.Contains(b.body, `"stale_credential"`))
	if a.status != 200 || !loserRejected {
		t.Fatalf("overlapping changes = %+v, %+v", a, b)
	}
	f.signIn(t, "owner", a.password, "winner")
	data, _ := json.Marshal(map[string]string{"login": "owner", "password": b.password})
	resp, err := http.Post(f.http.URL+"/api/login", "application/json", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("losing password signed in: %d", resp.StatusCode)
	}
}

func TestRevokeOneSessionKillsItOnItsNextRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := signedIn{f.cookie, f.csrf}
	other := f.signIn(t, "owner", ownerPassword, chromeMac)
	var otherID string
	for _, row := range f.sessions(t, me) {
		if !row.Current && row.Device == "Chrome on macOS" {
			otherID = row.ID
		}
	}
	if otherID == "" {
		t.Fatal("the other session is not listed")
	}
	if status, _ := f.as(t, me, "DELETE", "/api/me/sessions/"+otherID, nil); status != 204 {
		t.Fatalf("revoke = %d", status)
	}
	if status, _ := f.as(t, other, "GET", "/api/me", nil); status != 401 {
		t.Fatalf("revoked session's next request = %d", status)
	}
	if rows := f.sessions(t, me); len(rows) != 1 || !rows[0].Current {
		t.Fatalf("after revoke: %+v", rows)
	}
	if status, _ := f.as(t, me, "DELETE", "/api/me/sessions/"+otherID, nil); status != 404 {
		t.Fatalf("revoking it twice = %d", status)
	}
	current := f.sessions(t, me)[0].ID
	if status, _ := f.as(t, me, "DELETE", "/api/me/sessions/"+current, nil); status != 400 {
		t.Fatalf("revoking the session in use = %d", status)
	}
}

func TestSignOutEverywhereElse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := signedIn{f.cookie, f.csrf}
	a := f.signIn(t, "owner", ownerPassword, chromeMac)
	b := f.signIn(t, "owner", ownerPassword, firefoxWin)
	status, body := f.as(t, me, "POST", "/api/me/sessions/revoke-others", nil)
	if status != 200 || !strings.Contains(string(body), `"revoked":2`) {
		t.Fatalf("revoke others = %d %s", status, body)
	}
	for _, other := range []signedIn{a, b} {
		if status, _ := f.as(t, other, "GET", "/api/me", nil); status != 401 {
			t.Fatalf("other session = %d", status)
		}
	}
	if status, _ := f.as(t, me, "GET", "/api/me", nil); status != 200 {
		t.Fatalf("this session = %d", status)
	}
}

func TestOneUserCannotSeeOrRevokeAnothersSessions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := signedIn{f.cookie, f.csrf}
	cookie, csrf := registerSecondUser(t, f, "second")
	second := signedIn{cookie, csrf}
	ownerRows := f.sessions(t, me)
	secondRows := f.sessions(t, second)
	if len(secondRows) != 1 || len(ownerRows) != 1 || secondRows[0].ID == ownerRows[0].ID {
		t.Fatalf("owner=%+v second=%+v", ownerRows, secondRows)
	}
	if status, _ := f.as(t, second, "DELETE", "/api/me/sessions/"+ownerRows[0].ID, nil); status != 404 {
		t.Fatalf("revoking the owner's session as another user = %d", status)
	}
	if status, _ := f.as(t, me, "GET", "/api/me", nil); status != 200 {
		t.Fatalf("the owner's session was revoked: %d", status)
	}
	// Signing out everywhere else for the second user leaves the owner's session alone.
	f.signIn(t, "second", "second password", "x")
	if status, _ := f.as(t, second, "POST", "/api/me/sessions/revoke-others", nil); status != 200 {
		t.Fatal(status)
	}
	if status, _ := f.as(t, me, "GET", "/api/me", nil); status != 200 {
		t.Fatalf("the owner's session after the other user's sign-out-everywhere = %d", status)
	}
	// A password change by the second user does not touch the owner's sessions either.
	if status, body := f.as(t, second, "POST", "/api/me/password", map[string]string{"current_password": "second password", "new_password": "second password changed"}); status != 200 {
		t.Fatalf("change = %d %s", status, body)
	}
	if status, _ := f.as(t, me, "GET", "/api/me", nil); status != 200 {
		t.Fatalf("the owner's session after the other user's password change = %d", status)
	}
}

// A session revoked from itself (POST /api/logout) or on a password change stops streaming at once: its open event
// socket closes on the revocation, not at the socket's next session check, which is as long as 30s apart.
func TestEventSocketClosesWhenItsOwnSessionSignsOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// No session check at all: only the revocation can close the socket in this test.
	f.srv.SessionCheckInterval = time.Hour
	_, high, _ := f.db.EventBounds(context.Background())
	c := f.dial(t, high, f.http.URL)
	defer c.CloseNow()
	readFrame(t, c)
	if status, _ := f.as(t, signedIn{f.cookie, f.csrf}, "POST", "/api/logout", map[string]any{}); status != 204 {
		t.Fatalf("logout = %d", status)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, err := c.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation || !strings.Contains(err.Error(), "session expired or revoked") {
		t.Fatalf("revoked socket=%v", err)
	}
}

func TestEventSocketClosesWhenItsSessionIsRevokedFromElsewhere(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.SessionCheckInterval = 10 * time.Millisecond
	me := signedIn{f.cookie, f.csrf}
	other := f.signIn(t, "owner", ownerPassword, chromeMac)
	_, high, _ := f.db.EventBounds(context.Background())
	f.cookie = other.cookie
	c := f.dial(t, high, f.http.URL)
	f.cookie = me.cookie
	defer c.Close(websocket.StatusNormalClosure, "")
	readFrame(t, c)
	var otherID string
	for _, row := range f.sessions(t, me) {
		if !row.Current {
			otherID = row.ID
		}
	}
	if status, _ := f.as(t, me, "DELETE", "/api/me/sessions/"+otherID, nil); status != 204 {
		t.Fatalf("revoke = %d", status)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err := c.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation || !strings.Contains(err.Error(), "session expired or revoked") {
		t.Fatalf("revoked socket=%v", err)
	}
}

// Closing a socket waits up to the library's close-handshake timeout for the peer's reply, so the kick must not close
// under the event-sockets lock: with a stalled peer (one that never reads, so it never replies), a lock-held close
// would block every other socket's registration and unregistration for that long.
func TestKickDoesNotBlockNewSocketsWhileClosing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.SessionCheckInterval = time.Hour
	_, high, _ := f.db.EventBounds(context.Background())
	stalled := f.dial(t, high, f.http.URL)
	defer stalled.CloseNow()
	readFrame(t, stalled) // after this, the peer reads nothing: its close handshake gets no reply
	owner, err := f.db.UserByLogin(context.Background(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	kicked := make(chan struct{})
	go func() {
		f.srv.kickEventSockets(owner.ID, "", "")
		close(kicked)
	}()
	time.Sleep(300 * time.Millisecond) // let the kick reach its close while the lock is (wrongly) held
	connected := make(chan *websocket.Conn, 1)
	go func() { connected <- f.dial(t, high, f.http.URL) }()
	select {
	case fresh := <-connected:
		defer fresh.CloseNow()
		// The handshake completes before the handler registers the socket, so the lock shows up one frame later: the
		// server's ready frame is written only after the registration, so a held lock means this read times out.
		readFrame(t, fresh)
	case <-time.After(3 * time.Second):
		t.Fatal("a new event socket could not connect while a stalled peer's socket was being closed")
	}
	select {
	case <-kicked:
	case <-time.After(8 * time.Second):
		t.Fatal("the kick did not return")
	}
}

// The kick tests below use the hour-long session check: only the revocation path itself can close the sockets, so each
// asserts the targeted socket closes and a bystander's stays open.

func (f *fixture) dialSocketAs(t *testing.T, who signedIn) *websocket.Conn {
	t.Helper()
	_, high, _ := f.db.EventBounds(context.Background())
	header := http.Header{}
	header.Set("Origin", f.http.URL)
	header.Set("Cookie", who.cookie.String())
	conn, resp, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/events?after="+strconv.FormatInt(high, 10), &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dial: %v status %d", err, status)
	}
	t.Cleanup(func() { conn.CloseNow() })
	readFrame(t, conn)
	return conn
}

func expectSocketClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation || !strings.Contains(err.Error(), "session expired or revoked") {
		t.Fatalf("socket=%v, want the policy-violation close", err)
	}
}

func expectSocketStaysOpen(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	for {
		_, _, err := conn.Read(ctx)
		if err == nil {
			continue // a live event frame reaches the bystander too; only a close would matter
		}
		if websocket.CloseStatus(err) != -1 {
			t.Fatalf("bystander socket closed: %v", err)
		}
		return // the read deadline passed with no close: the socket stayed open
	}
}

func (f *fixture) userByLogin(t *testing.T, login string) store.User {
	t.Helper()
	user, err := f.db.UserByLogin(context.Background(), login)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func TestKickClosesOnlyTheRevokedSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.SessionCheckInterval = time.Hour
	primary := signedIn{f.cookie, f.csrf}
	other := f.signIn(t, "owner", ownerPassword, chromeMac)
	victim := f.dialSocketAs(t, other)
	bystander := f.dialSocketAs(t, primary)
	var victimID string
	for _, row := range f.sessions(t, primary) {
		if !row.Current {
			victimID = row.ID
		}
	}
	if status, _ := f.as(t, primary, "DELETE", "/api/me/sessions/"+victimID, nil); status != 204 {
		t.Fatalf("revoke = %d", status)
	}
	expectSocketClosed(t, victim)
	expectSocketStaysOpen(t, bystander)
}

func TestKickClosesOnlyTheOtherSessionsOnRevokeOthers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.SessionCheckInterval = time.Hour
	primary := signedIn{f.cookie, f.csrf}
	victim := f.dialSocketAs(t, f.signIn(t, "owner", ownerPassword, chromeMac))
	bystander := f.dialSocketAs(t, primary)
	if status, _ := f.as(t, primary, "POST", "/api/me/sessions/revoke-others", map[string]any{}); status != 200 {
		t.Fatalf("revoke-others = %d", status)
	}
	expectSocketClosed(t, victim)
	expectSocketStaysOpen(t, bystander)
}

func TestKickClosesOnlyTheOtherSessionsOnPasswordChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.SessionCheckInterval = time.Hour
	primary := signedIn{f.cookie, f.csrf}
	victim := f.dialSocketAs(t, f.signIn(t, "owner", ownerPassword, chromeMac))
	bystander := f.dialSocketAs(t, primary)
	body := map[string]string{"current_password": ownerPassword, "new_password": "another secure password"}
	if status, _ := f.as(t, primary, "POST", "/api/me/password", body); status != 200 {
		t.Fatalf("password change = %d", status)
	}
	expectSocketClosed(t, victim)
	expectSocketStaysOpen(t, bystander)
}

func TestKickClosesTheResetAccountOnInviteReset(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.SessionCheckInterval = time.Hour
	owner := signedIn{f.cookie, f.csrf}
	targetCookie, targetCSRF := registerSecondUser(t, f, "resetuser")
	target := signedIn{targetCookie, targetCSRF}
	victim := f.dialSocketAs(t, target)
	bystander := f.dialSocketAs(t, owner)
	reset := readInvite(t, f.request("POST", "/api/invites", map[string]string{"kind": "reset", "target_user_id": f.userByLogin(t, "resetuser").ID}, true))
	resp := userRequest(t, f, nil, "", "POST", "/api/invites/redeem", map[string]string{"token": reset, "password": "another secure password"})
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("reset redeem = %d", resp.StatusCode)
	}
	expectSocketClosed(t, victim)
	expectSocketStaysOpen(t, bystander)
}

func TestKickClosesTheAccountOnDeactivation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.srv.SessionCheckInterval = time.Hour
	owner := signedIn{f.cookie, f.csrf}
	targetCookie, targetCSRF := registerSecondUser(t, f, "goner")
	target := signedIn{targetCookie, targetCSRF}
	victim := f.dialSocketAs(t, target)
	bystander := f.dialSocketAs(t, owner)
	resp := f.request("POST", "/api/users/"+f.userByLogin(t, "goner").ID+"/deactivate", nil, true)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("deactivate = %d", resp.StatusCode)
	}
	expectSocketClosed(t, victim)
	expectSocketStaysOpen(t, bystander)
}
