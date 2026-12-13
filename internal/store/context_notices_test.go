package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/goccy/go-json"
)

type contextNoticeRooms struct {
	live   []string
	closed string
	left   string
}

func addContextNoticeRooms(t *testing.T, s *Store, f executionFixture) contextNoticeRooms {
	t.Helper()
	ctx := context.Background()
	rooms := contextNoticeRooms{live: []string{f.room.ID}}
	for _, spec := range []struct{ title, kind string }{
		{"another task", "task"}, {"private chat", "dm"}, {"archived", "task"}, {"departed", "task"},
	} {
		room, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: spec.kind, DMKey: "context-notice-" + spec.title, Title: spec.title, CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", f.agent.ID); err != nil {
			t.Fatal(err)
		}
		switch spec.title {
		case "archived":
			rooms.closed = room.ID
			if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed',closed_at=? WHERE id=?`, timestamp(), room.ID); err != nil {
				t.Fatal(err)
			}
		case "departed":
			rooms.left = room.ID
			if _, err := s.db.Exec(`UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='agent' AND member_id=?`, timestamp(), room.ID, f.agent.ID); err != nil {
				t.Fatal(err)
			}
		default:
			rooms.live = append(rooms.live, room.ID)
		}
	}
	return rooms
}

func checkContextNoticeRooms(t *testing.T, s *Store, rooms contextNoticeRooms, body string) {
	t.Helper()
	for _, roomID := range rooms.live {
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body=? AND author_kind='system' AND targets_json='[]' AND counts_unread=0`, roomID, body).Scan(&count); err != nil || count != 1 {
			t.Fatalf("room %s routine notice count=%d, err=%v", roomID, count, err)
		}
	}
	for _, roomID := range []string{rooms.closed, rooms.left} {
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body=?`, roomID, body).Scan(&count); err != nil || count != 0 {
			t.Fatalf("inactive room %s notice count=%d, err=%v", roomID, count, err)
		}
	}
}

func TestContextCompactionNoticeReachesEveryCurrentRoomWithoutAttention(t *testing.T) {
	s, f, _ := recoveryFixture(t, false)
	rooms := addContextNoticeRooms(t, s, f)
	ctx := context.Background()
	var notesBefore, inboxBefore int
	for _, query := range []struct {
		sql  string
		into *int
	}{
		{`SELECT COUNT(*) FROM note`, &notesBefore},
		{`SELECT COUNT(*) FROM inbox_item`, &inboxBefore},
	} {
		if err := s.db.QueryRow(query.sql).Scan(query.into); err != nil {
			t.Fatal(err)
		}
	}
	frame, err := json.Marshal(map[string]any{"type": "compaction", "compaction": map[string]any{"pre_tokens": 669800, "post_tokens": 29500}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "many-rooms", "compaction", "", frame); err != nil {
		t.Fatal(err)
	}
	checkContextNoticeRooms(t, s, rooms, fmt.Sprintf("@%s's context was compacted (669.8k → 29.5k tokens)", f.agent.ID))
	var events, notesAfter, inboxAfter int
	for _, query := range []struct {
		sql  string
		into *int
	}{
		{`SELECT COUNT(*) FROM event WHERE kind='agent_context_compacted'`, &events},
		{`SELECT COUNT(*) FROM note`, &notesAfter},
		{`SELECT COUNT(*) FROM inbox_item`, &inboxAfter},
	} {
		if err := s.db.QueryRow(query.sql).Scan(query.into); err != nil {
			t.Fatal(err)
		}
	}
	if events != 1 || notesAfter != notesBefore || inboxAfter != inboxBefore {
		t.Fatalf("events=%d notes=%d→%d inbox=%d→%d", events, notesBefore, notesAfter, inboxBefore, inboxAfter)
	}
}

func TestContextClearNoticeReachesEveryCurrentRoom(t *testing.T) {
	s, f, owner := recoveryFixture(t, false)
	rooms := addContextNoticeRooms(t, s, f)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestAgentContextClear(f.agent.ID, owner, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	changed, err := s.AdvanceAgentContextClears(ctx)
	if err != nil || len(changed) != 1 {
		t.Fatalf("advance=%+v err=%v", changed, err)
	}
	checkContextNoticeRooms(t, s, rooms, "@"+f.agent.ID+"'s context was cleared")
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='agent_context_cleared' AND agent_id=?`, f.agent.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("clear events=%d err=%v", events, err)
	}
}

func TestFailedManualCompactNoticeReachesEveryCurrentRoom(t *testing.T) {
	for _, requesterKind := range []string{"agent", "user"} {
		t.Run(requesterKind, func(t *testing.T) {
			s, f, owner := recoveryFixture(t, false)
			rooms := addContextNoticeRooms(t, s, f)
			requesterID := f.agent.ID
			if requesterKind == "user" {
				requesterID = owner
			}
			requestID := "cmp_notice_" + requesterKind
			if _, err := s.db.Exec(`INSERT INTO agent_context_compact(id,agent_id,generation,requested_by_kind,requested_by_id,requested_at) VALUES (?,?,0,?,?,?)`, requestID, f.agent.ID, requesterKind, requesterID, timestamp()); err != nil {
				t.Fatal(err)
			}
			if err := s.SettleAgentCompact(context.Background(), requestID, f.agent.ID, "failed", "no result"); err != nil {
				t.Fatal(err)
			}
			checkContextNoticeRooms(t, s, rooms, fmt.Sprintf("Compaction of @%s failed: no result", f.agent.ID))
			kind := "agent_context_compact_result"
			if requesterKind == "user" {
				kind = "agent_compact_failed"
			}
			var events int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND agent_id=?`, kind, f.agent.ID).Scan(&events); err != nil || events != 1 {
				t.Fatalf("manual events=%d err=%v", events, err)
			}
		})
	}
}

func TestManualCompactSuccessPostsOneNoticePerCurrentRoom(t *testing.T) {
	for _, requesterKind := range []string{"agent", "user"} {
		t.Run(requesterKind, func(t *testing.T) {
			s, f, owner := recoveryFixture(t, false)
			rooms := addContextNoticeRooms(t, s, f)
			requesterID := f.agent.ID
			if requesterKind == "user" {
				requesterID = owner
			}
			requestID := "cmp_one_notice_" + requesterKind
			if _, err := s.db.Exec(`INSERT INTO agent_context_compact(id,agent_id,generation,requested_by_kind,requested_by_id,requested_at) VALUES (?,?,0,?,?,?)`, requestID, f.agent.ID, requesterKind, requesterID, timestamp()); err != nil {
				t.Fatal(err)
			}
			frame := []byte(`{"type":"compaction","compaction":{"pre_tokens":1200,"post_tokens":150}}`)
			if err := s.RecordTurnEvent(context.Background(), f.turn.ID, f.agent.ID, "manual-"+requestID, "compaction", "", frame); err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf("@%s's context was compacted (1.2k → 150 tokens)", f.agent.ID)
			checkContextNoticeRooms(t, s, rooms, body)
			for _, roomID := range rooms.live {
				var count int
				if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE '%Compaction of @%'`, roomID).Scan(&count); err != nil || count != 0 {
					t.Fatalf("room %s duplicate completion notice=%d err=%v", roomID, count, err)
				}
			}
			kind := "agent_context_compact_result"
			if requesterKind == "user" {
				kind = "agent_compact_done"
			}
			var events int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=? AND json_extract(payload_json,'$.request_id')=?`, kind, requestID).Scan(&events); err != nil || events != 1 {
				t.Fatalf("result events=%d err=%v", events, err)
			}
		})
	}
}
