package server

import (
	"net/http"
	"unicode"
	"unicode/utf8"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// emojiPerMessage bounds how many emoji one message adds to the tally, so a wall of them is not a way to push the rest out.
const emojiPerMessage = 20

// emojiIn returns the emoji of a message body, in order, each as validReactionEmoji accepts it (a plain digit or # is not one without its keycap).
func emojiIn(body string) []string {
	var out []string
	runes := []rune(body)
	for at := 0; at < len(runes) && len(out) < emojiPerMessage; {
		if !unicode.Is(reactionEmojiProperty, runes[at]) {
			at++
			continue
		}
		end := at + 1
		for end < len(runes) && emojiContinues(runes[end]) {
			end++
		}
		// Take the longest run from here that is one emoji; a leftover rune starts the next try.
		for ; end > at; end-- {
			if validReactionEmoji(string(runes[at:end])) {
				out = append(out, string(runes[at:end]))
				break
			}
		}
		if end == at {
			end = at + 1
		}
		at = end
	}
	return out
}

func emojiContinues(r rune) bool {
	return r == 0x200d || r == 0xfe0f || r == 0x20e3 || skinToneModifier(r) || r >= 0xe0020 && r <= 0xe007f || unicode.Is(reactionEmojiProperty, r) && r > 0xff
}

func (s *Server) quickReactionsView(w http.ResponseWriter, r *http.Request) {
	emoji, err := s.Store.QuickReactions(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"emoji": emoji, "defaults": store.DefaultQuickReactions})
}

// GET /api/me/quick-reactions: the signed-in user's three quick reactions and the defaults.
func (s *Server) quickReactionsGet(w http.ResponseWriter, r *http.Request) {
	s.quickReactionsView(w, r)
}

// PUT /api/me/quick-reactions {"emoji": [three emoji]}: stores them; each must be one valid reaction emoji.
func (s *Server) quickReactionsPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Emoji []string `json:"emoji"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.Emoji) != 3 {
		apiError(w, 400, "invalid_quick_reactions", "send exactly three emoji")
		return
	}
	var emoji [3]string
	for slot, value := range req.Emoji {
		if !utf8.ValidString(value) || !validReactionEmoji(value) {
			apiError(w, 400, "invalid_quick_reactions", "not an emoji: slot "+string(rune('1'+slot)))
			return
		}
		for _, earlier := range emoji[:slot] {
			if earlier == value {
				apiError(w, 400, "invalid_quick_reactions", "the same emoji is in two slots")
				return
			}
		}
		emoji[slot] = value
	}
	if err := s.Store.SetQuickReactions(r.Context(), userID(r), emoji); err != nil {
		fail(w, err)
		return
	}
	s.quickReactionsView(w, r)
}

// GET /api/me/emoji-usage: the signed-in user's most used emoji, most used first, at most 36; empty until they use one.
func (s *Server) emojiUsageGet(w http.ResponseWriter, r *http.Request) {
	emoji, err := s.Store.FrequentEmoji(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"emoji": emoji})
}
