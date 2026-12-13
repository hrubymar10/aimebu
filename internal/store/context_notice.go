package store

// postAgentContextNotice writes one routine system notice to every open room
// the agent currently belongs to. Call it in the event's transaction so a
// failure cannot leave only some rooms informed.
func (tx *Tx) postAgentContextNotice(agentID, body string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT r.id FROM room r
		JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
		WHERE r.lifecycle='open' ORDER BY r.id`, agentID)
	if err != nil {
		return err
	}
	var roomIDs []string
	for rows.Next() {
		var roomID string
		if err := rows.Scan(&roomID); err != nil {
			rows.Close()
			return err
		}
		roomIDs = append(roomIDs, roomID)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, roomID := range roomIDs {
		if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}, Routine: true}); err != nil {
			return err
		}
	}
	return nil
}
