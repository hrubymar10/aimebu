package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func sessionFixture(t *testing.T) (*Store, []string) {
	t.Helper()
	s, _ := testStore(t, Options{})
	for _, login := range []string{"usr_a", "usr_b"} {
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,?,'old-hash','{}','now')`, login, login); err != nil {
			t.Fatal(err)
		}
	}
	return s, nil
}

func addSession(t *testing.T, s *Store, user, hash, agent, ip string) AuthSession {
	t.Helper()
	session, err := s.CreateAuthSession(context.Background(), AuthSession{UserID: user, TokenHash: hash, CSRFToken: "csrf",
		ExpiresAt: "2099-01-01T00:00:00.000000000Z", UserAgent: agent, RemoteIP: ip})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestAuthSessionKeepsItsClientAndLastSeen(t *testing.T) {
	t.Parallel()
	s, _ := sessionFixture(t)
	ctx := context.Background()
	made := addSession(t, s, "usr_a", "h1", "Mozilla/5.0 test", "203.0.113.7")
	got, err := s.SessionByTokenHash(ctx, "h1")
	if err != nil || got.UserAgent != "Mozilla/5.0 test" || got.RemoteIP != "203.0.113.7" || got.LastSeenAt != "" {
		t.Fatalf("session %+v err=%v", got, err)
	}
	if err := s.TouchAuthSession(ctx, made.ID, "2026-11-28T10:00:00.000000000Z"); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.SessionByTokenHash(ctx, "h1"); got.LastSeenAt != "2026-11-28T10:00:00.000000000Z" {
		t.Fatalf("last seen = %q", got.LastSeenAt)
	}
}

func TestListAuthSessionsIsTheUsersOwnLiveOnes(t *testing.T) {
	t.Parallel()
	s, _ := sessionFixture(t)
	ctx := context.Background()
	a1 := addSession(t, s, "usr_a", "h1", "", "")
	a2 := addSession(t, s, "usr_a", "h2", "", "")
	addSession(t, s, "usr_b", "h3", "", "")
	gone := addSession(t, s, "usr_a", "h4", "", "")
	if err := s.RevokeAuthSession(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListAuthSessions(ctx, "usr_a", "2026-11-28T10:00:00.000000000Z")
	if err != nil || len(list) != 2 || list[0].ID != a2.ID || list[1].ID != a1.ID {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	for _, session := range list {
		if session.UserID != "usr_a" {
			t.Fatalf("another user's session listed: %+v", session)
		}
	}
	// An expired one is not active.
	if _, err := s.db.Exec(`UPDATE auth_session SET expires_at='2026-11-01T00:00:00.000000000Z' WHERE id=?`, a1.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.ListAuthSessions(ctx, "usr_a", "2026-11-28T10:00:00.000000000Z"); len(list) != 1 || list[0].ID != a2.ID {
		t.Fatalf("expired listed: %+v", list)
	}
}

func TestRevokeUserSessionIsScopedToItsOwner(t *testing.T) {
	t.Parallel()
	s, _ := sessionFixture(t)
	ctx := context.Background()
	b := addSession(t, s, "usr_b", "hb", "", "")
	if err := s.RevokeUserSession(ctx, "usr_a", b.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another user's session revoked: %v", err)
	}
	if got, _ := s.SessionByTokenHash(ctx, "hb"); got.RevokedAt.Valid {
		t.Fatal("usr_b's session was revoked by usr_a")
	}
	if err := s.RevokeUserSession(ctx, "usr_b", b.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.SessionByTokenHash(ctx, "hb"); !got.RevokedAt.Valid {
		t.Fatal("own session not revoked")
	}
	if err := s.RevokeUserSession(ctx, "usr_b", b.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("already revoked: %v", err)
	}
}

func TestChangeUserPasswordRevokesTheOtherSessionsOnly(t *testing.T) {
	t.Parallel()
	s, _ := sessionFixture(t)
	ctx := context.Background()
	keep := addSession(t, s, "usr_a", "h1", "", "")
	addSession(t, s, "usr_a", "h2", "", "")
	addSession(t, s, "usr_a", "h3", "", "")
	other := addSession(t, s, "usr_b", "h4", "", "")
	n, err := s.ChangeUserPassword(ctx, "usr_a", keep.ID, "old-hash", "new-hash", `{"p":1}`)
	if err != nil || n != 2 {
		t.Fatalf("revoked=%d err=%v", n, err)
	}
	var hash string
	if err := s.db.QueryRow(`SELECT pw_hash FROM user WHERE id='usr_a'`).Scan(&hash); err != nil || hash != "new-hash" {
		t.Fatalf("hash=%q err=%v", hash, err)
	}
	live := func(token string) bool {
		got, err := s.SessionByTokenHash(ctx, token)
		return err == nil && !got.RevokedAt.Valid
	}
	if !live("h1") || live("h2") || live("h3") || !live("h4") {
		t.Fatalf("live after change: h1=%v h2=%v h3=%v other=%v (want true false false true)", live("h1"), live("h2"), live("h3"), live("h4"))
	}
	_ = other
}

func TestChangeUserPasswordRejectsAStaleHashAndRevokedSession(t *testing.T) {
	t.Parallel()
	s, _ := sessionFixture(t)
	ctx := context.Background()
	a := addSession(t, s, "usr_a", "a", "", "198.51.100.1")
	b := addSession(t, s, "usr_a", "b", "", "198.51.100.2")
	if _, err := s.ChangeUserPassword(ctx, "usr_a", a.ID, "old-hash", "winner", `{}`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeUserPassword(ctx, "usr_a", b.ID, "old-hash", "loser", `{}`); !errors.Is(err, ErrStaleCredential) {
		t.Fatalf("revoked session: %v", err)
	}
	if _, err := s.ChangeUserPassword(ctx, "usr_a", a.ID, "old-hash", "loser", `{}`); !errors.Is(err, ErrStaleCredential) {
		t.Fatalf("stale hash: %v", err)
	}
	var hash string
	if err := s.db.QueryRow(`SELECT pw_hash FROM user WHERE id='usr_a'`).Scan(&hash); err != nil || hash != "winner" {
		t.Fatalf("password hash = %q, %v", hash, err)
	}
}

func TestRevokeOtherAuthSessions(t *testing.T) {
	t.Parallel()
	s, _ := sessionFixture(t)
	ctx := context.Background()
	keep := addSession(t, s, "usr_a", "h1", "", "")
	addSession(t, s, "usr_a", "h2", "", "")
	addSession(t, s, "usr_b", "h3", "", "")
	n, err := s.RevokeOtherAuthSessions(ctx, "usr_a", keep.ID)
	if err != nil || n != 1 {
		t.Fatalf("revoked=%d err=%v", n, err)
	}
	if got, _ := s.SessionByTokenHash(ctx, "h1"); got.RevokedAt.Valid {
		t.Fatal("the kept session was revoked")
	}
	if got, _ := s.SessionByTokenHash(ctx, "h3"); got.RevokedAt.Valid {
		t.Fatal("another user's session was revoked")
	}
	if n, _ := s.RevokeOtherAuthSessions(ctx, "usr_a", keep.ID); n != 0 {
		t.Fatalf("second call revoked %d", n)
	}
}

func TestAuthSessionClientColumnsMigrationIsReplaySafe(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version>=154`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), s.db, 0); err != nil {
		t.Fatalf("replay: %v", err)
	}
}

// RevokeOtherAuthSessions counts what the session list would show: a session whose expiry has passed is hidden by ListAuthSessions,
// so the bulk revocation behind a password change must neither revoke nor count it.
func TestRevokeOtherAuthSessionsCountsOnlyLiveSessions(t *testing.T) {
	t.Parallel()
	s, _ := sessionFixture(t)
	ctx := context.Background()
	keep := addSession(t, s, "usr_a", "h1", "", "")
	addSession(t, s, "usr_a", "h2", "", "")
	expired := addSession(t, s, "usr_a", "h3", "", "")
	if _, err := s.db.Exec(`UPDATE auth_session SET expires_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, expired.ID); err != nil {
		t.Fatal(err)
	}
	n, err := s.RevokeOtherAuthSessions(ctx, "usr_a", keep.ID)
	if err != nil || n != 1 {
		t.Fatalf("revoked=%d err=%v, want the one live session", n, err)
	}
	if got, _ := s.SessionByTokenHash(ctx, "h2"); !got.RevokedAt.Valid {
		t.Fatal("the live other session was not revoked")
	}
	if got, _ := s.SessionByTokenHash(ctx, "h3"); got.RevokedAt.Valid {
		t.Fatal("the expired session was revoked, but the list never shows it, so the count must not either")
	}
	if got, _ := s.SessionByTokenHash(ctx, "h1"); got.RevokedAt.Valid {
		t.Fatal("the kept session was revoked")
	}
}

// The bulk session revocation and the password change are session bookkeeping like the per-login session events: their projectless
// events stream to nobody, not even the instance owner.
func TestSessionAndPasswordBookkeepingEventsNeverStream(t *testing.T) {
	t.Parallel()
	s, _, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		for _, kind := range []string{"auth_sessions_revoked", "user_password_changed"} {
			if _, err := tx.AppendEvent(Event{Kind: kind, PayloadJSON: "{}"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var owner, other string
	for _, id := range []string{"usr_test", "usr_recovery"} {
		isOwner, err := s.IsGlobalOwner(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if isOwner {
			owner = id
		} else {
			other = id
		}
	}
	if owner == "" || other == "" {
		t.Fatalf("fixture needs one owner and one other member: owner=%q other=%q", owner, other)
	}
	count := func(events []Event, kind string) int {
		n := 0
		for _, event := range events {
			if event.Kind == kind {
				n++
			}
		}
		return n
	}
	for _, who := range []string{owner, other} {
		history, err := s.RecentSystemEvents(ctx, who, 100)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := s.EventsAfter(ctx, who, 0, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		batch, err := s.EventsBatchAfter(ctx, who, 0, 1<<40, 5000)
		if err != nil {
			t.Fatal(err)
		}
		for name, events := range map[string][]Event{"history": history, "stream": stream, "batch": batch} {
			for _, kind := range []string{"auth_sessions_revoked", "user_password_changed"} {
				if count(events, kind) != 0 {
					t.Errorf("%s: %s sees %d %s events, want none", name, who, count(events, kind), kind)
				}
			}
		}
	}
}
