package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"unicode/utf8"
)

// RecordCredentialAlert records an operator-facing credential event (a login
// was imported, a refresh needs a human, a token is about to expire) as a
// project-less system event, which only the owner sees. detail never contains
// credential material: the credential pieces only pass profile names and file
// basenames, and the server's alert sink redacts anything token-shaped in the
// text before it reaches here.
func (s *Store) RecordCredentialAlert(ctx context.Context, kind, detail string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "credential_alert",
			PayloadJSON: payloadJSON(map[string]string{"kind": kind, "detail": detail})})
		return err
	})
}

// recordClaudeLoginAlert raises the credential_alert a claude turn's rejected login earns (kind login_revoked): the supervisor's
// re-delivery needs a newer token to reach the credentials file, and when none did within its wait, or the turn failed another way
// entirely, this is the owner's sign to log in again. One per agent and hour: a retry chain whose every turn fails the same way must
// not flood the feed. summary is the harness's own error sentence, already sanitized by the caller; it is bounded like every detail.
func (tx *Tx) recordClaudeLoginAlert(agentID, summary string) error {
	const kind = "login_revoked"
	var latest sql.NullString
	// Only the agent's latest login_revoked alert gates the window: another kind (say, a needs-relogin notice the credential pieces
	// raised in between) must not silence this one. The payload's kind field is read as JSON, not matched as a substring.
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT created_at FROM event WHERE kind='credential_alert' AND agent_id=? AND json_extract(payload_json,'$.kind')=? ORDER BY seq DESC LIMIT 1`, agentID, kind).Scan(&latest)
	if !errors.Is(err, sql.ErrNoRows) {
		if err != nil {
			return err
		}
		cutoff := time.Now().UTC().Add(-credentialAlertWindow).Format(timestampLayout)
		if latest.String >= cutoff {
			return nil
		}
	}
	detail := summary
	if len(detail) > 300 {
		// Cut at a rune boundary: a multibyte sentence must not end in a broken
		// rune.
		cut := 300
		for cut > 0 && !utf8.RuneStart(detail[cut]) {
			cut--
		}
		detail = detail[:cut]
	}
	_, err = tx.AppendEvent(Event{Kind: "credential_alert", AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"kind": kind, "detail": detail})})
	return err
}

// credentialAlertWindow is how long an agent's login_revoked alert stays quiet: the same window an identical alert from the credential
// pieces stays quiet at the server's sink.
const credentialAlertWindow = time.Hour
