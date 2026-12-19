package store

import "fmt"

// memoryChangeNotice records the agent's change in the room of its calling
// turn. It shares the memory write transaction so a refused write has no notice.
func (tx *Tx) memoryChangeNotice(roomID string, item KnowledgeRecord, action string) error {
	scope := map[string]string{
		"project": "project memory", "task": "task note", "user_profile": "profile of a person", "agent_shared_notes": "shared note",
	}[item.Scope]
	if scope == "" {
		return ErrInvalidScope
	}
	verb := map[string]string{"created": "added", "updated": "updated", "deleted": "removed"}[action]
	body := fmt.Sprintf("@%s %s %s: [record](aimebu:memory:%s:%s:%s:%d)", item.AuthorID, verb, scope, item.Scope, item.ScopeID, item.ID, item.Rev)
	if item.Scope == "task" && item.ScopeID != roomID {
		body += " in #" + item.ScopeID
	}
	if (item.Scope == "user_profile" || item.Scope == "agent_shared_notes") && item.PendingAction != "" {
		var inboxID string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM inbox_item WHERE requester_kind='system' AND requester_id=? AND state='open' ORDER BY created_at DESC LIMIT 1`, noteApprovalPrefix+item.ID).Scan(&inboxID)
		if err != nil {
			return err
		}
		body += "; awaiting approval: [Inbox item](aimebu:inbox:" + inboxID + ")"
	} else {
		body += "; no approval needed"
	}
	_, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}})
	return err
}
