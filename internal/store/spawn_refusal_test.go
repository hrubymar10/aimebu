package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func TestAgentCardCarriesSpawnRefusal(t *testing.T) {
	t.Parallel()
	s, project, room, agent, _ := wakeFixture(t)
	ctx := context.Background()
	seedOwner(t, s, project.ID, "usr_spawn_refusal")
	appendFailure := func(reason string) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"generation": 0, "reason": reason})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.AppendEvent(Event{Kind: "agent_spawn_failed", ProjectID: project.ID, RoomID: room.ID, AgentID: agent.ID, PayloadJSON: string(payload)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		card, err := s.AgentCardByID(ctx, agent.ID)
		if err != nil || card.SpawnRefusal != want {
			t.Fatalf("AgentCardByID refusal=%q want %q err=%v", card.SpawnRefusal, want, err)
		}
		cards, err := s.AgentCardsForRoom(ctx, room.ID)
		if err != nil {
			t.Fatalf("AgentCardsForRoom err=%v", err)
		}
		found := false
		for _, c := range cards {
			if c.ID == agent.ID {
				found = true
				if c.SpawnRefusal != want {
					t.Fatalf("AgentCardsForRoom refusal=%q want %q", c.SpawnRefusal, want)
				}
			}
		}
		if !found {
			t.Fatalf("AgentCardsForRoom omitted the agent: %+v", cards)
		}
		states, err := s.AgentRoomStates(ctx, room.ID, "usr_spawn_refusal", time.Now(), time.Hour)
		if err != nil {
			t.Fatalf("AgentRoomStates err=%v", err)
		}
		found = false
		for _, st := range states.Agents {
			if st.Card.ID == agent.ID {
				found = true
				if st.Card.SpawnRefusal != want {
					t.Fatalf("AgentRoomStates refusal=%q want %q", st.Card.SpawnRefusal, want)
				}
			}
		}
		if !found {
			t.Fatalf("AgentRoomStates omitted the agent: %+v", states.Agents)
		}
		var txCard AgentCard
		if err := s.Tx(ctx, func(tx *Tx) error {
			var err error
			txCard, err = tx.agentCardByID(agent.ID)
			return err
		}); err != nil || txCard.SpawnRefusal != want {
			t.Fatalf("agentCardByID refusal=%q want %q err=%v", txCard.SpawnRefusal, want, err)
		}
	}
	appendFailure(protocol.SpawnRefusedWorktreeGone)
	check("worktree_gone")
	appendFailure("/Users/alice/private removed folder")
	check("spawn_refused")
	if card, err := s.AgentCardByID(ctx, agent.ID); err != nil || strings.Contains(card.SpawnRefusal, "/Users/") || strings.Contains(card.SpawnRefusal, "alice") {
		t.Fatalf("card echoed a path: %+v err=%v", card, err)
	}
	appendFailure(protocol.SpawnRefusedUnconfirmed)
	check("previous_process_unconfirmed")
}
