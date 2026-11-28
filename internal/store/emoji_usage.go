package store

import "context"

// DefaultQuickReactions are the three emoji a person has in their message toolbar until they choose their own.
var DefaultQuickReactions = [3]string{"👍", "🆗", "✅"}

// FrequentEmojiLimit is how many emoji the picker's "Frequently used" holds (four rows).
const FrequentEmojiLimit = 36

// QuickReactions returns the person's three quick reactions, in slot order; a slot they never chose holds its default.
func (s *Store) QuickReactions(ctx context.Context, userID string) ([3]string, error) {
	out := DefaultQuickReactions
	if err := s.checkTxReentry(ctx); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT slot,emoji FROM user_quick_reaction WHERE user_id=?`, userID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var slot int
		var emoji string
		if err := rows.Scan(&slot, &emoji); err != nil {
			return out, err
		}
		if slot >= 0 && slot < len(out) {
			out[slot] = emoji
		}
	}
	return out, rows.Err()
}

// SetQuickReactions stores the person's three quick reactions, replacing any earlier choice. The caller has validated the emoji.
func (s *Store) SetQuickReactions(ctx context.Context, userID string, emoji [3]string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		for slot, value := range emoji {
			if _, err := tx.Exec(`INSERT INTO user_quick_reaction(user_id,slot,emoji) VALUES (?,?,?)
				ON CONFLICT(user_id,slot) DO UPDATE SET emoji=excluded.emoji`, userID, slot, value); err != nil {
				return err
			}
		}
		return nil
	})
}

// CountEmojiUse adds one use of each given emoji (repeats count again) to the person's tally.
func (s *Store) CountEmojiUse(ctx context.Context, userID string, emoji []string) error {
	if len(emoji) == 0 {
		return nil
	}
	return s.Tx(ctx, func(tx *Tx) error {
		now := timestamp()
		for _, value := range emoji {
			if _, err := tx.Exec(`INSERT INTO user_emoji_usage(user_id,emoji,uses,last_used_at) VALUES (?,?,1,?)
				ON CONFLICT(user_id,emoji) DO UPDATE SET uses=uses+1, last_used_at=excluded.last_used_at`, userID, value, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// FrequentEmoji returns the person's most used emoji, the most used first (the latest use breaks a tie), at most FrequentEmojiLimit.
// It is empty for a person who has used none.
func (s *Store) FrequentEmoji(ctx context.Context, userID string) ([]string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT emoji FROM user_emoji_usage WHERE user_id=? ORDER BY uses DESC, last_used_at DESC, emoji LIMIT ?`, userID, FrequentEmojiLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}
