package store

import (
	"context"
	"reflect"
	"strconv"
	"testing"
)

func usageUsers(t *testing.T, s *Store) (string, string) {
	t.Helper()
	var ids [2]string
	for i, login := range []string{"alice", "bob"} {
		if err := s.Tx(context.Background(), func(tx *Tx) error {
			user, err := tx.CreateUser(User{Login: login, PWHash: "h", PWParams: "p"})
			ids[i] = user.ID
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return ids[0], ids[1]
}

func TestQuickReactionsDefaultSaveAndIsolation(t *testing.T) {
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	alice, bob := usageUsers(t, s)
	got, err := s.QuickReactions(ctx, alice)
	if err != nil || got != [3]string{"👍", "🆗", "✅"} {
		t.Fatalf("defaults: %v %v", got, err)
	}
	if err := s.SetQuickReactions(ctx, alice, [3]string{"🚀", "🎉", "🔥"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetQuickReactions(ctx, alice, [3]string{"🚀", "👀", "🔥"}); err != nil { // a second save replaces
		t.Fatal(err)
	}
	if got, _ = s.QuickReactions(ctx, alice); got != [3]string{"🚀", "👀", "🔥"} {
		t.Fatalf("saved: %v", got)
	}
	if got, _ = s.QuickReactions(ctx, bob); got != DefaultQuickReactions {
		t.Fatalf("bob sees alice's choice: %v", got)
	}
}

func TestEmojiUsageOrdersCapsAndIsolates(t *testing.T) {
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	alice, bob := usageUsers(t, s)
	if got, err := s.FrequentEmoji(ctx, alice); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("a new person has used none: %v %v", got, err)
	}
	for _, batch := range [][]string{{"🚀", "🔥"}, {"🔥"}, {"🔥", "✅"}, {"✅"}} {
		if err := s.CountEmojiUse(ctx, alice, batch); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CountEmojiUse(ctx, alice, nil); err != nil {
		t.Fatal(err)
	}
	// 🔥 x3, ✅ x2, 🚀 x1.
	if got, _ := s.FrequentEmoji(ctx, alice); !reflect.DeepEqual(got, []string{"🔥", "✅", "🚀"}) {
		t.Fatalf("order: %v", got)
	}
	if got, _ := s.FrequentEmoji(ctx, bob); len(got) != 0 {
		t.Fatalf("bob sees alice's usage: %v", got)
	}
	many := make([]string, 0, 40)
	for at := 0; at < 40; at++ {
		many = append(many, string(rune(0x1f600+at)))
	}
	if err := s.CountEmojiUse(ctx, bob, many); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.FrequentEmoji(ctx, bob); len(got) != FrequentEmojiLimit {
		t.Fatalf("cap: %s emoji, want %d", strconv.Itoa(len(got)), FrequentEmojiLimit)
	}
}

func TestAnAgentReactionIsNotCountedAndDeletingAUserRemovesTheirRows(t *testing.T) {
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	alice, _ := usageUsers(t, s)
	_, home, _ := fixture(t, s)
	message, err := s.InsertMessage(ctx, Message{RoomID: home.ID, AuthorKind: "user", AuthorID: alice, Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	// An agent has no user: its reaction adds no usage row (and cannot, the table references user).
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.SetReaction(message.ID, "agent", "agt_nobody", "👀", true) }); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM user_emoji_usage`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("an agent reaction counted: %d %v", rows, err)
	}
	// Deleting a user removes both tables' rows (a user who has authored nothing can be deleted).
	_, bob := usageUsers2(t, s)
	if err := s.SetQuickReactions(ctx, bob, [3]string{"🚀", "🎉", "🔥"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CountEmojiUse(ctx, bob, []string{"🚀"}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"user_emoji_usage", "user_quick_reaction"} {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE user_id=?`, bob).Scan(&rows); err != nil || rows == 0 {
			t.Fatalf("%s has no rows for the user: %d %v", table, rows, err)
		}
	}
	if _, err := s.db.Exec(`DELETE FROM user WHERE id=?`, bob); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"user_emoji_usage", "user_quick_reaction"} {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE user_id=?`, bob).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("%s kept rows of a deleted user: %d %v", table, rows, err)
		}
	}
}

func usageUsers2(t *testing.T, s *Store) (string, string) {
	t.Helper()
	var id string
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		user, err := tx.CreateUser(User{Login: "carol", PWHash: "h", PWParams: "p"})
		id = user.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return "", id
}
