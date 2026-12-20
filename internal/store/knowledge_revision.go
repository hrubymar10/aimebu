package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// KnowledgeRevision is one immutable snapshot of a memory record at one
// revision. A deleted record keeps its earlier snapshots and gains a tombstone
// snapshot with an empty body and deleted set.
type KnowledgeRevision struct {
	Scope           string `json:"scope"`
	ScopeID         string `json:"scope_id"`
	ScopeLabel      string `json:"scope_label,omitempty"`
	ID              string `json:"id"`
	Rev             int64  `json:"rev"`
	Body            string `json:"body"`
	ApprovedBody    string `json:"approved_body,omitempty"`
	PendingAction   string `json:"pending_action,omitempty"`
	Active          bool   `json:"active"`
	Deleted         bool   `json:"deleted"`
	AuthorKind      string `json:"author_kind"`
	AuthorID        string `json:"author_id"`
	AuthorName      string `json:"author_name,omitempty"`
	CreatedAt       string `json:"created_at"`
	SourceMessageID string `json:"source_message_id,omitempty"`
}

// KnowledgeHistory lists a record's recorded snapshots newest first. Complete
// is false when revision 1 was never recorded (for example an imported record
// whose source revision was already greater than 1).
type KnowledgeHistory struct {
	ID        string              `json:"id"`
	Scope     string              `json:"scope"`
	ScopeID   string              `json:"scope_id"`
	Complete  bool                `json:"complete"`
	Revisions []KnowledgeRevision `json:"revisions"`
}

type execContextQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// recordKnowledgeRevision writes the snapshot of the record's current revision
// in the caller's transaction. It is called after every live write that raises
// rev; duplicate keys fail and roll the transaction back.
func recordKnowledgeRevision(ctx context.Context, q execContextQuerier, item KnowledgeRecord, deleted bool) error {
	if item.ID == "" || item.Rev < 1 {
		return fmt.Errorf("knowledge revision: record %q rev %d is invalid", item.ID, item.Rev)
	}
	body, approved, pending, active := item.Body, item.ApprovedBody, item.PendingAction, item.Active
	source := item.SourceMessageID
	if item.Scope == "project" || item.Scope == "task" {
		approved, pending = "", ""
		active = true
		if item.Scope == "task" {
			source = ""
		}
	}
	if deleted {
		body, approved, pending, active, source = "", "", "", false, ""
	}
	at := item.UpdatedAt
	if at == "" {
		at = timestamp()
	}
	if item.Scope != "project" && item.Scope != "task" && item.Scope != "user_profile" && item.Scope != "agent_shared_notes" {
		return fmt.Errorf("knowledge revision: unknown scope %q", item.Scope)
	}
	if item.AuthorKind != "user" && item.AuthorKind != "agent" {
		return fmt.Errorf("knowledge revision: unknown author kind %q", item.AuthorKind)
	}
	deletedInt := 0
	if deleted {
		deletedInt = 1
	}
	_, err := q.ExecContext(ctx, `INSERT INTO knowledge_revision(scope,scope_id,record_id,rev,body,approved_body,pending_action,active,deleted,author_kind,author_id,created_at,source_message_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`, item.Scope, item.ScopeID, item.ID, item.Rev, body, nullable(approved), pending, active, deletedInt, item.AuthorKind, item.AuthorID, at, nullable(source))
	return err
}

// recordKnowledgeRevision writes a snapshot inside a store transaction.
func (tx *Tx) recordKnowledgeRevision(item KnowledgeRecord, deleted bool) error {
	return recordKnowledgeRevision(tx.ctx, tx.tx, item, deleted)
}

type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

var knowledgeRevisionSelect = `SELECT kr.scope,kr.scope_id,kr.record_id,kr.rev,kr.body,kr.approved_body,kr.pending_action,kr.active,kr.deleted,kr.author_kind,kr.author_id,kr.created_at,kr.source_message_id,` +
	authorNameSQL("kr") + `,COALESCE((SELECT login FROM user WHERE user.id=kr.scope_id AND kr.scope='user_profile'),'')
	FROM knowledge_revision kr`

func scanKnowledgeRevisions(rows *sql.Rows) ([]KnowledgeRevision, error) {
	defer rows.Close()
	revisions := []KnowledgeRevision{}
	for rows.Next() {
		var item KnowledgeRevision
		var approved, source sql.NullString
		if err := rows.Scan(&item.Scope, &item.ScopeID, &item.ID, &item.Rev, &item.Body, &approved, &item.PendingAction, &item.Active, &item.Deleted, &item.AuthorKind, &item.AuthorID, &item.CreatedAt, &source, &item.AuthorName, &item.ScopeLabel); err != nil {
			return nil, err
		}
		item.ApprovedBody = approved.String
		item.SourceMessageID = source.String
		revisions = append(revisions, item)
	}
	return revisions, rows.Err()
}

// knowledgeRevisions lists one record's snapshots newest first for an actor
// allowed to read the scope. Authorization runs before any record lookup, so a
// missing record does not reveal itself to a caller outside the scope.
func knowledgeRevisions(ctx context.Context, q rowsQuerier, tx *Tx, scope, scopeID, id string) (KnowledgeHistory, error) {
	if id == "" {
		return KnowledgeHistory{}, ErrInvalidTransition
	}
	rows, err := q.QueryContext(ctx, knowledgeRevisionSelect+` WHERE kr.scope=? AND kr.scope_id=? AND kr.record_id=? ORDER BY kr.rev DESC`, scope, scopeID, id)
	if err != nil {
		return KnowledgeHistory{}, err
	}
	revisions, err := scanKnowledgeRevisions(rows)
	if err != nil {
		return KnowledgeHistory{}, err
	}
	if len(revisions) == 0 {
		return KnowledgeHistory{}, sql.ErrNoRows
	}
	return KnowledgeHistory{ID: id, Scope: scope, ScopeID: scopeID, Complete: revisions[len(revisions)-1].Rev == 1, Revisions: revisions}, nil
}

func knowledgeRevisionAt(ctx context.Context, q rowsQuerier, scope, scopeID, id string, rev int64) (KnowledgeRevision, error) {
	rows, err := q.QueryContext(ctx, knowledgeRevisionSelect+` WHERE kr.scope=? AND kr.scope_id=? AND kr.record_id=? AND kr.rev=?`, scope, scopeID, id, rev)
	if err != nil {
		return KnowledgeRevision{}, err
	}
	revisions, err := scanKnowledgeRevisions(rows)
	if err != nil {
		return KnowledgeRevision{}, err
	}
	if len(revisions) == 0 {
		return KnowledgeRevision{}, sql.ErrNoRows
	}
	return revisions[0], nil
}

// KnowledgeRevisions lists a project or task record's snapshots. The actor is
// checked with the read form of knowledgeActorAllowed, so viewers may read
// history while a scope they do not belong to is refused before the lookup.
func (s *Store) KnowledgeRevisions(ctx context.Context, scope, scopeID, actorKind, actorID, id string) (KnowledgeHistory, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return KnowledgeHistory{}, err
	}
	if _, _, err := knowledgeTable(scope); err != nil {
		return KnowledgeHistory{}, err
	}
	var history KnowledgeHistory
	err := s.Tx(ctx, func(tx *Tx) error {
		if err := tx.knowledgeActorAllowed(scope, scopeID, actorKind, actorID, false, false); err != nil {
			return err
		}
		var err error
		history, err = knowledgeRevisions(tx.ctx, tx.tx, tx, scope, scopeID, id)
		return err
	})
	return history, err
}

// KnowledgeRevisionAt returns one exact revision of a project or task record.
func (s *Store) KnowledgeRevisionAt(ctx context.Context, scope, scopeID, actorKind, actorID, id string, rev int64) (KnowledgeRevision, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return KnowledgeRevision{}, err
	}
	if _, _, err := knowledgeTable(scope); err != nil {
		return KnowledgeRevision{}, err
	}
	if id == "" || rev < 1 {
		return KnowledgeRevision{}, ErrInvalidTransition
	}
	var revision KnowledgeRevision
	err := s.Tx(ctx, func(tx *Tx) error {
		if err := tx.knowledgeActorAllowed(scope, scopeID, actorKind, actorID, false, false); err != nil {
			return err
		}
		var err error
		revision, err = knowledgeRevisionAt(tx.ctx, tx.tx, scope, scopeID, id, rev)
		return err
	})
	return revision, err
}

// globalKnowledgeHistoryAllowed checks who may read global record history:
// a profile's history is for the profile's person or an admin, while shared
// note history follows GlobalKnowledgeAccess (any project member or admin).
func (tx *Tx) globalKnowledgeHistoryAllowed(scope, key, userID string) error {
	if _, err := globalKnowledgeCap(scope); err != nil {
		return err
	}
	if key == "" || scope == "agent_shared_notes" && key != "global" {
		return ErrInvalidScope
	}
	level, err := tx.privilege(userID)
	if err != nil {
		return err
	}
	if scope == "user_profile" {
		if level < privAdmin && key != userID {
			return ErrForbidden
		}
		return nil
	}
	if level >= privAdmin {
		return nil
	}
	var projectID string
	err = tx.tx.QueryRowContext(tx.ctx, "SELECT project_id FROM membership WHERE user_id=? ORDER BY CASE role WHEN 'owner' THEN 0 WHEN 'operator' THEN 1 ELSE 2 END,project_id LIMIT 1", userID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	return err
}

// GlobalKnowledgeRevisions lists a global record's snapshots after checking
// the caller's access to that scope.
func (s *Store) GlobalKnowledgeRevisions(ctx context.Context, scope, key, userID, id string) (KnowledgeHistory, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return KnowledgeHistory{}, err
	}
	if id == "" {
		return KnowledgeHistory{}, ErrInvalidTransition
	}
	var history KnowledgeHistory
	err := s.Tx(ctx, func(tx *Tx) error {
		if err := tx.globalKnowledgeHistoryAllowed(scope, key, userID); err != nil {
			return err
		}
		var err error
		history, err = knowledgeRevisions(tx.ctx, tx.tx, tx, scope, key, id)
		return err
	})
	return history, err
}

// GlobalKnowledgeRevisionAt returns one exact revision of a global record.
func (s *Store) GlobalKnowledgeRevisionAt(ctx context.Context, scope, key, userID, id string, rev int64) (KnowledgeRevision, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return KnowledgeRevision{}, err
	}
	if id == "" || rev < 1 {
		return KnowledgeRevision{}, ErrInvalidTransition
	}
	var revision KnowledgeRevision
	err := s.Tx(ctx, func(tx *Tx) error {
		if err := tx.globalKnowledgeHistoryAllowed(scope, key, userID); err != nil {
			return err
		}
		var err error
		revision, err = knowledgeRevisionAt(tx.ctx, tx.tx, scope, key, id, rev)
		return err
	})
	return revision, err
}
