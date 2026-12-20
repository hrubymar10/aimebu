package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/goccy/go-json"
)

// Reorientation is a fresh, bounded snapshot for a harness that just compacted
// its native session. The returned room IDs are recorded as turn reads before
// the hook receives any room content.
func (s *Store) Reorientation(ctx context.Context, agentID string) (string, []string, error) {
	var block string
	var rooms []string
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		block, rooms, err = tx.reorientation(agentID)
		return err
	})
	return block, rooms, err
}

func (tx *Tx) reorientation(agentID string) (string, []string, error) {
	ctx := tx.ctx
	var slug, role, projectID string
	var lead bool
	if err := tx.tx.QueryRowContext(ctx, `SELECT a.slug,r.role_key,a.project_id,r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, agentID).Scan(&slug, &role, &projectID, &lead); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Re-orientation after context compaction. You are %s (%s), role %s. Verify current state before acting.\n", slug, agentID, role)
	b.WriteString("Rooms you may address (use these exact IDs):\n")
	rooms, err := tx.tx.QueryContext(ctx, `SELECT r.id,r.title,r.kind FROM room r JOIN room_member rm ON rm.room_id=r.id AND rm.member_kind='agent' AND rm.member_id=? AND rm.left_at IS NULL WHERE r.lifecycle='open' ORDER BY r.created_at,r.id LIMIT 50`, agentID)
	if err != nil {
		return "", nil, err
	}
	for rooms.Next() {
		var id, title, kind string
		if err = rooms.Scan(&id, &title, &kind); err != nil {
			break
		}
		fmt.Fprintf(&b, "- %s: %s (%s)\n", id, excerptRunes(title, 70), kind)
	}
	if err == nil {
		err = rooms.Err()
	}
	rooms.Close()
	if err != nil {
		return "", nil, err
	}
	b.WriteString("If a room is omitted, use list_rooms before addressing it.\n")
	if lead {
		doc, err := tx.handbookForDelivery(projectID)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "Handbook Current state:\n%s\nOpen backlog:\n%s\n", excerptRunes(doc.Sections["current_state"], 1600), excerptRunes(doc.Sections["open_backlog"], 1600))
	}
	// Only rooms this agent currently belongs to are quoted in the hook.
	historyRooms, err := tx.tx.QueryContext(ctx, `SELECT r.id,r.title FROM room r JOIN room_member rm ON rm.room_id=r.id AND rm.member_kind='agent' AND rm.member_id=? AND rm.left_at IS NULL WHERE r.project_id=? AND r.lifecycle='open' AND (r.kind='home' OR `+routingRoomKeySQL("r.team_flow_room_key")+`) ORDER BY CASE r.kind WHEN 'home' THEN 0 ELSE 1 END,r.id LIMIT 50`, agentID, projectID)
	if err != nil {
		return "", nil, err
	}
	var readRooms []string
	var history strings.Builder
	for historyRooms.Next() {
		var id, title string
		if err = historyRooms.Scan(&id, &title); err != nil {
			break
		}
		readRooms = append(readRooms, id)
		fmt.Fprintf(&history, "Recent messages in %s (%s), newest first:\n", excerptRunes(title, 80), id)
		messages, queryErr := tx.tx.QueryContext(ctx, `SELECT m.no,m.author_kind,m.author_id,m.body FROM message m WHERE m.room_id=? ORDER BY m.seq DESC LIMIT 10`, id)
		if queryErr != nil {
			err = queryErr
			break
		}
		for messages.Next() {
			var no int64
			var kind, author, body string
			if err = messages.Scan(&no, &kind, &author, &body); err != nil {
				break
			}
			fmt.Fprintf(&history, "- #%d %s %s: %s\n", no, kind, author, excerptRunes(strings.Join(strings.Fields(body), " "), 130))
		}
		if err == nil {
			err = messages.Err()
		}
		messages.Close()
		if err != nil {
			break
		}
	}
	if err == nil {
		err = historyRooms.Err()
	}
	historyRooms.Close()
	if err != nil {
		return "", nil, err
	}
	b.WriteString("Open run_command jobs:\n")
	jobs, err := tx.tx.QueryContext(ctx, `SELECT id,room_id,state,label FROM command_job WHERE agent_id=? AND state IN ('queued','running') ORDER BY created_at DESC LIMIT 10`, agentID)
	if err != nil {
		return "", nil, err
	}
	for jobs.Next() {
		var id, room, state, label string
		if err = jobs.Scan(&id, &room, &state, &label); err != nil {
			break
		}
		readRooms = append(readRooms, room)
		fmt.Fprintf(&b, "- %s in %s: %s %s\n", id, room, state, excerptRunes(label, 100))
	}
	if err == nil {
		err = jobs.Err()
	}
	jobs.Close()
	if err != nil {
		return "", nil, err
	}
	b.WriteString("Unanswered asks to people:\n")
	asks, err := tx.tx.QueryContext(ctx, `SELECT COALESCE(m.no,0),i.room_id,COALESCE(m.body,''),COALESCE(i.options_json,''),i.created_at FROM inbox_item i LEFT JOIN message m ON m.id=i.message_id WHERE i.requester_kind='agent' AND i.requester_id=? AND i.kind IN ('question','approval') AND i.state='open' ORDER BY i.created_at DESC LIMIT 10`, agentID)
	if err != nil {
		return "", nil, err
	}
	for asks.Next() {
		var no int64
		var room, body, options, created string
		if err = asks.Scan(&no, &room, &body, &options, &created); err != nil {
			break
		}
		readRooms = append(readRooms, room)
		var question struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(options), &question) == nil && question.Text != "" {
			body = question.Text
		}
		fmt.Fprintf(&b, "- #%d in %s, open %s: %s\n", no, room, openAge(created), excerptRunes(strings.Join(strings.Fields(body), " "), 120))
	}
	if err == nil {
		err = asks.Err()
	}
	asks.Close()
	if err != nil {
		return "", nil, err
	}
	const reminder = "Retain every ID verbatim. Check your pending sends and owed replies against these rooms before sending.\n"
	b.WriteString(excerptRunes(history.String(), max(0, 9500-b.Len()-len(reminder))))
	b.WriteString(reminder)
	return b.String(), slices.Compact(slices.Sorted(slices.Values(readRooms))), nil
}

// openAge says how long an open item has been waiting, for the ask lines and
// the turn-context list: minutes under an hour, hours under a day, else days.
func openAge(created string) string {
	start, err := time.Parse(timestampLayout, created)
	if err != nil {
		return "?"
	}
	d := time.Now().UTC().Sub(start)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// openAskItems lists the agent's open questions and approvals — explicit asks
// and attention cards alike — for the turn context. Each carries the card
// message's number (what withdraw_ask takes), the room, the kind, the age and
// a short excerpt; at most ten, newest first.
func (tx *Tx) openAskItems(agentID string) ([]map[string]any, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT COALESCE(m.no,0),i.room_id,i.kind,COALESCE(m.ask_json,''),COALESCE(m.body,''),COALESCE(i.options_json,''),i.created_at
		FROM inbox_item i LEFT JOIN message m ON m.id=i.message_id
		WHERE i.requester_kind='agent' AND i.requester_id=? AND i.kind IN ('question','approval') AND i.state='open'
		ORDER BY i.created_at DESC LIMIT 10`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []map[string]any
	for rows.Next() {
		var no int64
		var room, kind, askJSON, body, options, created string
		if err := rows.Scan(&no, &room, &kind, &askJSON, &body, &options, &created); err != nil {
			return nil, err
		}
		var question struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(options), &question) == nil && question.Text != "" {
			body = question.Text
		}
		shape := "explicit ask"
		if askJSON == "" {
			shape = "attention card"
			if kind == "approval" {
				shape = "approval card"
			}
		}
		items = append(items, map[string]any{"no": no, "room": room, "kind": shape, "age": openAge(created),
			"text": excerptRunes(strings.Join(strings.Fields(body), " "), 120)})
	}
	return items, rows.Err()
}
