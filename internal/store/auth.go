package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
)

type User struct {
	ID         string
	Login      string
	PWHash     string
	PWParams   string
	DisabledAt sql.NullString
}

func (s *Store) UserCount(ctx context.Context) (int, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, err
	}
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM user`).Scan(&count)
	return count, err
}

func (s *Store) MachineCount(ctx context.Context) (int, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, err
	}
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM machine`).Scan(&count)
	return count, err
}

func (s *Store) IsGlobalOwner(ctx context.Context, userID string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var owner string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM user ORDER BY created_at,id LIMIT 1`).Scan(&owner)
	return owner == userID, err
}

// IsGlobalAdmin reports whether the user has the owner's reach: the owner, or an active account the owner flagged as admin.
func (s *Store) IsGlobalAdmin(ctx context.Context, userID string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var owner string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM user ORDER BY created_at,id LIMIT 1`).Scan(&owner); err != nil {
		return false, err
	}
	if owner == userID {
		return true, nil
	}
	var admin bool
	err := s.db.QueryRowContext(ctx, `SELECT admin=1 AND disabled_at IS NULL FROM user WHERE id=?`, userID).Scan(&admin)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return admin, err
}

func (s *Store) MaxPasswordIterations(ctx context.Context) (int, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, err
	}
	var iterations int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(CAST(json_extract(pw_params,'$.iterations') AS INTEGER)),0) FROM user`).Scan(&iterations)
	return iterations, err
}

func (tx *Tx) CountUsers() (int, error) {
	var count int
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM user`).Scan(&count)
	return count, err
}

func (tx *Tx) CreateUser(user User) (User, error) {
	if err := checkLoginFree(tx.ctx, tx.tx, user.Login); err != nil {
		return User{}, err
	}
	var err error
	user.ID, err = newID("usr")
	if err != nil {
		return User{}, err
	}
	_, err = tx.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at)
		VALUES (?,?,?,?,?)`, user.ID, user.Login, user.PWHash, user.PWParams, timestamp())
	if err != nil {
		return User{}, err
	}
	if _, err = tx.AppendEvent(Event{Kind: "user_created",
		PayloadJSON: payloadJSON(map[string]string{"user_id": user.ID})}); err != nil {
		return User{}, err
	}
	return user, nil
}

func (s *Store) UserByLogin(ctx context.Context, login string) (User, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return User{}, err
	}
	var user User
	err := s.db.QueryRowContext(ctx, `SELECT id,login,pw_hash,pw_params,disabled_at FROM user WHERE login=?`, login).
		Scan(&user.ID, &user.Login, &user.PWHash, &user.PWParams, &user.DisabledAt)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return user, err
	}
	count, id, err := canonicalLoginMatches(ctx, s.db, login)
	if err != nil {
		return User{}, err
	}
	if count != 1 {
		return User{}, sql.ErrNoRows
	}
	err = s.db.QueryRowContext(ctx, `SELECT id,login,pw_hash,pw_params,disabled_at FROM user WHERE id=?`, id).
		Scan(&user.ID, &user.Login, &user.PWHash, &user.PWParams, &user.DisabledAt)
	return user, err
}

func canonicalLogin(login string) string { return strings.ToLower(strings.TrimSpace(login)) }

type loginQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Use SQLite's cheap ASCII match first. A miss may be a Unicode case fold,
// which SQLite's lower() does not implement; scan login names only then.
func canonicalLoginMatches(ctx context.Context, db loginQueryer, login string) (count int, id string, err error) {
	canonical := canonicalLogin(login)
	for _, query := range []string{
		`SELECT id,login FROM user WHERE lower(trim(login))=?`,
		`SELECT id,login FROM user`,
	} {
		var rows *sql.Rows
		if query == `SELECT id,login FROM user` {
			rows, err = db.QueryContext(ctx, query)
		} else {
			rows, err = db.QueryContext(ctx, query, canonical)
		}
		if err != nil {
			return 0, "", err
		}
		count, id = 0, ""
		for rows.Next() {
			var candidateID, candidateLogin string
			if err = rows.Scan(&candidateID, &candidateLogin); err != nil {
				rows.Close()
				return 0, "", err
			}
			if canonicalLogin(candidateLogin) == canonical {
				count++
				id = candidateID
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil || count > 0 {
			return count, id, err
		}
	}
	return 0, "", nil
}

func (s *Store) UpdateUserPassword(ctx context.Context, userID, hash, params string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE user SET pw_hash=?,pw_params=? WHERE id=?`, hash, params, userID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.AppendEvent(Event{Kind: "user_password_rehashed",
			PayloadJSON: payloadJSON(map[string]string{"user_id": userID})})
		return err
	})
}

type AuthSession struct {
	ID        string
	UserID    string
	TokenHash string
	CSRFToken string
	ExpiresAt string
	RevokedAt sql.NullString
	// CreatedAt is when the session was made; its absolute lifetime counts from it, however often the expiry has slid.
	CreatedAt string
	// UserAgent and RemoteIP are what the sign-in request said about the browser and where it came from; LastSeenAt is the last time the
	// session authenticated a request, empty until it has (and for sessions that predate the column).
	UserAgent  string
	RemoteIP   string
	LastSeenAt string
}

func (s *Store) CreateAuthSession(ctx context.Context, session AuthSession) (AuthSession, error) {
	created := session.CreatedAt
	if created == "" {
		created = timestamp()
	}
	session.CreatedAt = created
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		session.ID, err = newID("ses")
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO auth_session
			(id,user_id,csrf_token,expires_at,token_hash,created_at,user_agent,remote_ip) VALUES (?,?,?,?,?,?,?,?)`,
			session.ID, session.UserID, session.CSRFToken, session.ExpiresAt, session.TokenHash, created, session.UserAgent, session.RemoteIP)
		if err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "auth_session_created",
			PayloadJSON: payloadJSON(map[string]string{"session_id": session.ID})})
		return err
	})
	return session, err
}

func (s *Store) SessionByTokenHash(ctx context.Context, tokenHash string) (AuthSession, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return AuthSession{}, err
	}
	var session AuthSession
	var lastSeen sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT s.id,s.user_id,s.token_hash,s.csrf_token,s.expires_at,s.revoked_at,s.created_at,s.user_agent,s.remote_ip,s.last_seen_at
		FROM auth_session s JOIN user u ON u.id=s.user_id WHERE s.token_hash=? AND u.disabled_at IS NULL`, tokenHash).Scan(&session.ID, &session.UserID,
		&session.TokenHash, &session.CSRFToken, &session.ExpiresAt, &session.RevokedAt, &session.CreatedAt, &session.UserAgent, &session.RemoteIP, &lastSeen)
	session.LastSeenAt = lastSeen.String
	return session, err
}

// TouchAuthSession records that the session authenticated a request at the given time. It writes no event: it runs on ordinary reads.
func (s *Store) TouchAuthSession(ctx context.Context, sessionID, seenAt string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`UPDATE auth_session SET last_seen_at=? WHERE id=? AND revoked_at IS NULL`, seenAt, sessionID)
		return err
	})
}

// ListAuthSessions returns the user's sessions that are neither revoked nor expired at now, newest first. The id is the row id, which is
// unrelated to the bearer token; the token and its hash never leave this package's callers' reach (the hash is left empty).
func (s *Store) ListAuthSessions(ctx context.Context, userID, now string) ([]AuthSession, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,user_id,expires_at,created_at,user_agent,remote_ip,last_seen_at FROM auth_session
		WHERE user_id=? AND revoked_at IS NULL AND expires_at>? ORDER BY created_at DESC,id DESC`, userID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuthSession{}
	for rows.Next() {
		var session AuthSession
		var lastSeen sql.NullString
		if err := rows.Scan(&session.ID, &session.UserID, &session.ExpiresAt, &session.CreatedAt, &session.UserAgent, &session.RemoteIP, &lastSeen); err != nil {
			return nil, err
		}
		session.LastSeenAt = lastSeen.String
		out = append(out, session)
	}
	return out, rows.Err()
}

// RevokeUserSession revokes one of the user's own sessions. A session of another user, one already revoked and one that does not exist are
// the same sql.ErrNoRows, so the caller cannot tell them apart.
func (s *Store) RevokeUserSession(ctx context.Context, userID, sessionID string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE auth_session SET revoked_at=? WHERE id=? AND user_id=? AND revoked_at IS NULL`, timestamp(), sessionID, userID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.AppendEvent(Event{Kind: "auth_session_revoked",
			PayloadJSON: payloadJSON(map[string]string{"session_id": sessionID})})
		return err
	})
}

// RevokeOtherAuthSessions revokes every session of the user but keepID and returns how many it revoked.
func (s *Store) RevokeOtherAuthSessions(ctx context.Context, userID, keepID string) (int, error) {
	var revoked int
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		revoked, err = tx.revokeOtherSessions(userID, keepID)
		return err
	})
	return revoked, err
}

func (tx *Tx) revokeOtherSessions(userID, keepID string) (int, error) {
	// Expired sessions are revoked as little as the session list shows them: ListAuthSessions hides a session whose expires_at has
	// passed (internal/store/auth.go, ListAuthSessions), so counting one here would report a revocation the person cannot see.
	result, err := tx.Exec(`UPDATE auth_session SET revoked_at=? WHERE user_id=? AND id<>? AND revoked_at IS NULL AND expires_at>?`, timestamp(), userID, keepID, timestamp())
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return 0, err
	}
	_, err = tx.AppendEvent(Event{Kind: "auth_sessions_revoked",
		PayloadJSON: payloadJSON(map[string]string{"user_id": userID, "count": strconv.Itoa(int(count))})})
	return int(count), err
}

// ErrStaleCredential means the verified password or calling session changed before the update could commit.
var ErrStaleCredential = errors.New("stale credential")

// ChangeUserPassword stores a new password hash only while the verified hash and calling session are still current. In the same
// transaction it revokes every other session of the user, so a stolen session does not outlive the password.
func (s *Store) ChangeUserPassword(ctx context.Context, userID, keepID, verifiedHash, hash, params string) (int, error) {
	var revoked int
	err := s.Tx(ctx, func(tx *Tx) error {
		var sessionLive bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM auth_session WHERE id=? AND user_id=? AND revoked_at IS NULL)`,
			keepID, userID).Scan(&sessionLive); err != nil {
			return err
		}
		if !sessionLive {
			return ErrStaleCredential
		}
		result, err := tx.Exec(`UPDATE user SET pw_hash=?,pw_params=? WHERE id=? AND disabled_at IS NULL AND pw_hash=?`, hash, params, userID, verifiedHash)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return ErrStaleCredential
		}
		if revoked, err = tx.revokeOtherSessions(userID, keepID); err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "user_password_changed",
			PayloadJSON: payloadJSON(map[string]string{"user_id": userID})})
		return err
	})
	return revoked, err
}

func (s *Store) ExtendAuthSession(ctx context.Context, sessionID string, now, expiry time.Time) error {
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE auth_session SET expires_at=?
			WHERE id=? AND revoked_at IS NULL AND expires_at>?`,
			expiry.UTC().Format(timestampLayout), sessionID, now.UTC().Format(timestampLayout))
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Store) RevokeAuthSession(ctx context.Context, sessionID string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE auth_session SET revoked_at=?
			WHERE id=? AND revoked_at IS NULL`, timestamp(), sessionID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.AppendEvent(Event{Kind: "auth_session_revoked",
			PayloadJSON: payloadJSON(map[string]string{"session_id": sessionID})})
		return err
	})
}

type Machine struct {
	ID                string
	Name              string
	KeyHash           string
	Approved          bool
	RevokedAt         sql.NullString
	IsHost            bool
	LastSeen          sql.NullString
	SupervisorVersion sql.NullString
	ScopeMode         string
	AllowedProjects   []string
	Disabled          bool
	RedeemedFrom      sql.NullString
}

func (tx *Tx) CreateMachine(machine Machine) (Machine, error) {
	var err error
	machine.ID, err = newID("mch")
	if err != nil {
		return Machine{}, err
	}
	_, err = tx.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,redeemed_from) VALUES (?,?,?,?,?,?)`,
		machine.ID, machine.Name, machine.KeyHash, machine.Approved, machine.IsHost, machine.RedeemedFrom)
	if err != nil {
		return Machine{}, err
	}
	if _, err = tx.AppendEvent(Event{Kind: "machine_created",
		PayloadJSON: payloadJSON(map[string]string{"machine_id": machine.ID})}); err != nil {
		return Machine{}, err
	}
	machine.ScopeMode = "all"
	return machine, nil
}

func (s *Store) MachineByID(ctx context.Context, id string) (Machine, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return Machine{}, err
	}
	var machine Machine
	var scope string
	err := s.db.QueryRowContext(ctx, `SELECT id,name,key_hash,approved,revoked_at,is_host,last_seen,supervisor_version,scope_mode,
		(SELECT json_group_array(project_id) FROM machine_project_scope WHERE machine_id=machine.id),disabled,redeemed_from FROM machine WHERE id=?`, id).
		Scan(&machine.ID, &machine.Name, &machine.KeyHash, &machine.Approved, &machine.RevokedAt, &machine.IsHost, &machine.LastSeen, &machine.SupervisorVersion, &machine.ScopeMode, &scope, &machine.Disabled, &machine.RedeemedFrom)
	if err == nil {
		err = json.Unmarshal([]byte(scope), &machine.AllowedProjects)
	}
	return machine, err
}

func (s *Store) HostMachine(ctx context.Context) (Machine, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return Machine{}, err
	}
	var m Machine
	var scope string
	err := s.db.QueryRowContext(ctx, `SELECT id,name,key_hash,approved,revoked_at,is_host,last_seen,supervisor_version,scope_mode,
		(SELECT json_group_array(project_id) FROM machine_project_scope WHERE machine_id=machine.id),disabled,redeemed_from FROM machine WHERE is_host=1`).
		Scan(&m.ID, &m.Name, &m.KeyHash, &m.Approved, &m.RevokedAt, &m.IsHost, &m.LastSeen, &m.SupervisorVersion, &m.ScopeMode, &scope, &m.Disabled, &m.RedeemedFrom)
	if err == nil {
		err = json.Unmarshal([]byte(scope), &m.AllowedProjects)
	}
	return m, err
}

func (s *Store) Machines(ctx context.Context) ([]Machine, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,key_hash,approved,revoked_at,is_host,last_seen,supervisor_version,scope_mode,
		(SELECT json_group_array(project_id) FROM machine_project_scope WHERE machine_id=machine.id),disabled,redeemed_from FROM machine ORDER BY is_host DESC,name,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Machine{}
	for rows.Next() {
		var m Machine
		var scope string
		if err := rows.Scan(&m.ID, &m.Name, &m.KeyHash, &m.Approved, &m.RevokedAt, &m.IsHost, &m.LastSeen, &m.SupervisorVersion, &m.ScopeMode, &scope, &m.Disabled, &m.RedeemedFrom); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(scope), &m.AllowedProjects); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) ApproveMachine(ctx context.Context, id string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE machine SET approved=1 WHERE id=? AND approved=0 AND revoked_at IS NULL`, id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.AppendEvent(Event{Kind: "machine_approved", PayloadJSON: payloadJSON(map[string]string{"machine_id": id})})
		return err
	})
}

func (s *Store) CreateMachinePairing(ctx context.Context, hash, name, userID, expires string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		// A replacement token for the same name invalidates the earlier unredeemed one at once: a token pasted into the wrong place should
		// not stay redeemable for the rest of its life once the owner mints another for the same machine.
		if _, err := tx.Exec(`UPDATE machine_pairing SET expires_at=? WHERE name=? AND redeemed_at IS NULL`, timestamp(), name); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO machine_pairing(token_hash,name,created_by,expires_at) VALUES (?,?,?,?)`, hash, name, userID, expires)
		if err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "machine_pairing_created", PayloadJSON: payloadJSON(map[string]string{"name": name, "created_by": userID})})
		return err
	})
}

// RedeemMachinePairing consumes the token and creates its pending machine in
// one transaction, recording the address the redeem came from. The caller
// retains the only plaintext machine key.
func (s *Store) RedeemMachinePairing(ctx context.Context, tokenHash, keyHash, now, remoteIP string) (Machine, error) {
	var machine Machine
	err := s.Tx(ctx, func(tx *Tx) error {
		var name string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT name FROM machine_pairing WHERE token_hash=? AND redeemed_at IS NULL AND expires_at>?`, tokenHash, now).Scan(&name)
		if err != nil {
			return err
		}
		machine, err = tx.CreateMachine(Machine{Name: name, KeyHash: keyHash, RedeemedFrom: sql.NullString{String: remoteIP, Valid: remoteIP != ""}})
		if err != nil {
			return err
		}
		// The redeemed_at guard with its rows-affected check keeps a second redeem whose lookup ran before the first's update from taking
		// the pairing again; the single write connection serializes transactions today, so this is a guard for that changing, not a fix
		// for a live race.
		result, err := tx.Exec(`UPDATE machine_pairing SET redeemed_at=?,machine_id=? WHERE token_hash=? AND redeemed_at IS NULL`, now, machine.ID, tokenHash)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		return err
	})
	return machine, err
}

func (s *Store) RevokeMachine(ctx context.Context, id string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE machine SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, timestamp(), id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		// Revocation must cut the machine's agents' keys in the same transaction: the key lookup joins an approved, unrevoked machine, so a
		// machine that is gone cannot keep speaking for the agents it ran, even with an aak_ key it still holds in memory. The cut covers
		// every agent the machine ran, stopped or not; the stop lifecycle below only the ones not stopped yet.
		if _, err := tx.Exec(`UPDATE agent SET key_hash='',key_machine_id=NULL,key_generation=NULL WHERE machine_id=? AND revoked_at IS NULL`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM machine_disk_threshold WHERE machine_id=?`, id); err != nil {
			return err
		}
		if err := tx.resolveSystemAlertsByPrefix(diskSpaceLowRequesterPrefix(id), "machine revoked"); err != nil {
			return err
		}
		// The machine's not-yet-stopped agents go through the same stop lifecycle a deliberate stop runs (internal/store/spawn.go), in this
		// transaction: their undispatched pending turns and queued notes are settled, their checkout writer is released, stopped_at is set
		// and their Inbox items are settled. No supervisor will ever confirm their stop, so they are marked observed 'stopped' right away.
		// Agents already stopped are left alone, so their desired_rev is not bumped again.
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id,COALESCE((SELECT state FROM agent_switch WHERE agent_id=a.id),'')
			FROM agent a WHERE a.machine_id=? AND a.revoked_at IS NULL AND a.desired<>'stopped' ORDER BY a.id`, id)
		if err != nil {
			return err
		}
		type stopping struct {
			id, switchState string
		}
		var targets []stopping
		for rows.Next() {
			var t stopping
			if err := rows.Scan(&t.id, &t.switchState); err != nil {
				rows.Close()
				return err
			}
			targets = append(targets, t)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, t := range targets {
			if _, err := tx.stopAgentLifecycle(t.id, "system (machine revoked)", t.switchState, true); err != nil {
				return err
			}
		}
		rows, err = tx.tx.QueryContext(tx.ctx, `SELECT agent_id FROM boundary_pending WHERE machine_id=? AND state='open'`, id)
		if err != nil {
			return err
		}
		var pendingAgents []string
		for rows.Next() {
			var agentID string
			if err := rows.Scan(&agentID); err != nil {
				rows.Close()
				return err
			}
			pendingAgents = append(pendingAgents, agentID)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, agentID := range pendingAgents {
			if err := tx.withdrawBoundaryPending(agentID); err != nil {
				return err
			}
		}
		_, err = tx.AppendEvent(Event{Kind: "machine_revoked",
			PayloadJSON: payloadJSON(map[string]string{"machine_id": id})})
		return err
	})
}

func (s *Store) SetMachineKeyHash(ctx context.Context, id, keyHash string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		result, err := tx.Exec(`UPDATE machine SET key_hash=? WHERE id=? AND revoked_at IS NULL`, keyHash, id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.AppendEvent(Event{Kind: "machine_key_rotated",
			PayloadJSON: payloadJSON(map[string]string{"machine_id": id})})
		return err
	})
}

func (s *Store) AgentKeyByID(ctx context.Context, id string) (keyHash string, revoked bool, err error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", false, err
	}
	var revokedAt sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT key_hash,revoked_at FROM agent WHERE id=?`, id).
		Scan(&keyHash, &revokedAt)
	return keyHash, revokedAt.Valid, err
}

// AgentKeyValidFor reports whether the agent's stored key can still
// authenticate for the row as it stands: a hash is stored, the agent is not
// revoked, and a recorded binding (migration 172) still matches the row's
// machine and generation. A supervisor whose copy of the key no longer
// authenticates holds nothing, so a caller that skips re-granting on that
// account would leave the agent without a working key.
func (s *Store) AgentKeyValidFor(ctx context.Context, id string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var valid int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE id=? AND revoked_at IS NULL AND key_hash<>''
		AND (key_machine_id IS NULL OR (key_machine_id=machine_id AND key_generation=generation)))`, id).Scan(&valid)
	return valid == 1, err
}

// SetAgentKeyBound stores a freshly issued key hash together with the binding
// it was issued for: the agent's current machine and generation, read from the
// row in the same transaction, so a hash can never be stored without the
// machine and generation it authenticates. A key whose binding no longer
// matches the row (the agent moved machine or changed generation) stops
// resolving as a toolbox identity; every transition that raises the generation
// or moves the machine clears the stored key instead of leaving a stale
// binding behind.
func (s *Store) SetAgentKeyBound(ctx context.Context, id, keyHash string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var machineID string
		var generation int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT machine_id,generation FROM agent WHERE id=? AND revoked_at IS NULL`, id).Scan(&machineID, &generation); err != nil {
			return err
		}
		result, err := tx.Exec(`UPDATE agent SET key_hash=?,key_machine_id=?,key_generation=? WHERE id=? AND revoked_at IS NULL`, keyHash, machineID, generation, id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.AppendEvent(Event{Kind: "agent_key_rotated", AgentID: id,
			PayloadJSON: payloadJSON(map[string]string{"agent_id": id})})
		return err
	})
}

func (s *Store) RevokeAgent(ctx context.Context, id string) error {
	return s.Tx(ctx, func(tx *Tx) error { return tx.revokeAgent(id, nil) })
}

// revokeAgent marks an agent revoked: its key stops working, and every query that looks for a live agent (a role's slot, a slug, a checkout's
// writer) skips it. extra adds fields to the event's payload.
func (tx *Tx) revokeAgent(id string, extra map[string]string) error {
	result, err := tx.Exec(`UPDATE agent SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, timestamp(), id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	// A revoked agent can no longer be switched by the pool: if it was the last one the project's pool card listed, the card is withdrawn.
	var projectID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, id).Scan(&projectID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if projectID != "" {
		if err := tx.syncPoolChange(projectID); err != nil {
			return err
		}
	}
	if err := tx.cancelDispatcherRoundsForRevokedResponder(id); err != nil {
		return err
	}
	payload := map[string]string{"agent_id": id}
	for key, value := range extra {
		payload[key] = value
	}
	_, err = tx.AppendEvent(Event{Kind: "agent_revoked", AgentID: id, PayloadJSON: payloadJSON(payload)})
	return err
}
