package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// Message pages use the room/sequence index and never scan the full history.
func (s *Store) ListMessagesLatest(ctx context.Context, roomID string, limit int) ([]Message, error) {
	items, err := s.listMessages(ctx, `WHERE room_id=? ORDER BY seq DESC LIMIT ?`, roomID, limit)
	slices.Reverse(items)
	return items, err
}

func (s *Store) ListMessagesBefore(ctx context.Context, roomID string, before int64, limit int) ([]Message, error) {
	items, err := s.listMessages(ctx, `WHERE room_id=? AND seq<? ORDER BY seq DESC LIMIT ?`, roomID, before, limit)
	slices.Reverse(items)
	return items, err
}

func (s *Store) ListMessagesAfterLimit(ctx context.Context, roomID string, after int64, limit int) ([]Message, error) {
	return s.listMessages(ctx, `WHERE room_id=? AND seq>? ORDER BY seq LIMIT ?`, roomID, after, limit)
}

func (s *Store) ListThreadRepliesAfter(ctx context.Context, roomID, rootID string, after int64, limit int) ([]Message, error) {
	return s.listMessages(ctx, `WHERE room_id=? AND thread_root=? AND seq>? ORDER BY seq LIMIT ?`, roomID, rootID, after, limit)
}

func (s *Store) ListThreadRepliesLatest(ctx context.Context, roomID, rootID string, limit int) ([]Message, error) {
	items, err := s.listMessages(ctx, `WHERE room_id=? AND thread_root=? ORDER BY seq DESC LIMIT ?`, roomID, rootID, limit)
	slices.Reverse(items)
	return items, err
}

func (s *Store) ListThreadRepliesBefore(ctx context.Context, roomID, rootID string, before int64, limit int) ([]Message, error) {
	items, err := s.listMessages(ctx, `WHERE room_id=? AND thread_root=? AND seq<? ORDER BY seq DESC LIMIT ?`, roomID, rootID, before, limit)
	slices.Reverse(items)
	return items, err
}

func (s *Store) ListThreadRepliesAround(ctx context.Context, roomID, rootID string, seq int64, limit int) ([]Message, error) {
	older, err := s.listMessages(ctx, `WHERE room_id=? AND thread_root=? AND seq<=? ORDER BY seq DESC LIMIT ?`, roomID, rootID, seq, (limit+1)/2)
	if err != nil {
		return nil, err
	}
	if len(older) == 0 || older[0].Seq != seq {
		return nil, sql.ErrNoRows
	}
	newer, err := s.ListThreadRepliesAfter(ctx, roomID, rootID, seq, limit-len(older))
	if err != nil {
		return nil, err
	}
	if len(older)+len(newer) < limit && len(older) == (limit+1)/2 {
		older, err = s.listMessages(ctx, `WHERE room_id=? AND thread_root=? AND seq<=? ORDER BY seq DESC LIMIT ?`, roomID, rootID, seq, limit-len(newer))
		if err != nil {
			return nil, err
		}
	}
	slices.Reverse(older)
	return append(older, newer...), nil
}

func (s *Store) MessageSeqInRoom(ctx context.Context, roomID, messageID string) (int64, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, err
	}
	var seq int64
	err := s.readDB.QueryRowContext(ctx, `SELECT seq FROM message WHERE room_id=? AND id=?`, roomID, messageID).Scan(&seq)
	return seq, err
}

func (s *Store) ListMessagesAround(ctx context.Context, roomID string, seq int64, limit int) ([]Message, error) {
	older, err := s.listMessages(ctx, `WHERE room_id=? AND seq<=? ORDER BY seq DESC LIMIT ?`, roomID, seq, (limit+1)/2)
	if err != nil {
		return nil, err
	}
	if len(older) == 0 || older[0].Seq != seq {
		return nil, sql.ErrNoRows
	}
	newer, err := s.ListMessagesAfterLimit(ctx, roomID, seq, limit-len(older))
	if err != nil {
		return nil, err
	}
	if len(older)+len(newer) < limit && len(older) == (limit+1)/2 {
		older, err = s.listMessages(ctx, `WHERE room_id=? AND seq<=? ORDER BY seq DESC LIMIT ?`, roomID, seq, limit-len(newer))
		if err != nil {
			return nil, err
		}
	}
	slices.Reverse(older)
	return append(older, newer...), nil
}

// Reactions for a page are read in one query, including sparse thread pages.
func (s *Store) ReactionsForMessages(ctx context.Context, messages []Message) (map[string][]map[string]string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	out := make(map[string][]map[string]string)
	if len(messages) == 0 {
		return out, nil
	}
	args := make([]any, len(messages))
	for i, message := range messages {
		args[i] = message.ID
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(messages)), ",")
	rows, err := s.readDB.QueryContext(ctx, `SELECT r.message_id,r.member_kind,r.member_id,r.emoji,
		COALESCE(u.login,NULLIF(a.removed_slug,''),a.slug,r.member_id) FROM reaction r
		LEFT JOIN user u ON r.member_kind='user' AND u.id=r.member_id
		LEFT JOIN agent a ON r.member_kind='agent' AND a.id=r.member_id
		WHERE r.message_id IN (`+marks+`) ORDER BY r.message_id,r.emoji,r.member_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, kind, member, emoji, name string
		if err := rows.Scan(&id, &kind, &member, &emoji, &name); err != nil {
			return nil, err
		}
		out[id] = append(out[id], map[string]string{"member_kind": kind, "member_id": member, "member_name": name, "emoji": emoji})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return out, nil
}

// Count every reply to each root on a page, even when replies are outside it.
func (s *Store) ThreadCountsForMessages(ctx context.Context, roomID string, messages []Message) (map[string]int, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	out := make(map[string]int)
	args := []any{roomID}
	seen := make(map[string]bool)
	for _, message := range messages {
		rootID := message.ThreadRoot
		if rootID == "" {
			rootID = message.ID
		}
		if !seen[rootID] {
			seen[rootID] = true
			args = append(args, rootID)
		}
	}
	if len(args) == 1 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(args)-1), ",")
	rows, err := s.readDB.QueryContext(ctx, `SELECT thread_root,COUNT(*) FROM message
		WHERE room_id=? AND thread_root IN (`+marks+`) GROUP BY thread_root`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		out[id] = count
	}
	return out, rows.Err()
}

// ReplyPreview is what a client needs to quote the message a reply answers when that message is not in the page it has loaded: its number,
// who wrote it (as the message carries it, so the client names the author the way it names any author) and one line of its text.
type ReplyPreview struct {
	No         int64  `json:"no"`
	AuthorKind string `json:"author_kind"`
	AuthorID   string `json:"author_id"`
	AuthorName string `json:"author_name,omitempty"`
	// AuthorProjectID is the project of an agent author that was removed, which names it (slug@project).
	AuthorProjectID string `json:"author_project_id,omitempty"`
	Snippet         string `json:"snippet"`
	raw             string // the unrendered parent text, read for the display pass and never sent
}

// MessageSnippet is one line of a message: whitespace collapsed and cut to 96 characters, "[attachment]" for a message that is only files.
func MessageSnippet(body string, attachments int) string {
	text := strings.Join(strings.Fields(body), " ")
	if text == "" && attachments > 0 {
		return "[attachment]"
	}
	if runes := []rune(text); len(runes) > 96 {
		return strings.TrimRight(string(runes[:95]), " ") + "…"
	}
	return text
}

// ReplyPreviewsForMessages reads, in one query for the page, the message each reply on it answers, keyed by that message's ID. Only a
// message of the same room is ever returned, so a reply link that points elsewhere (an import can leave one) previews nothing. Only the
// start of each body is read (after leading whitespace), which is all a one-line snippet needs.
func (s *Store) ReplyPreviewsForMessages(ctx context.Context, roomID string, messages []Message) (map[string]ReplyPreview, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	out := make(map[string]ReplyPreview)
	seen := map[string]bool{}
	args := []any{roomID}
	for _, message := range messages {
		if message.ReplyTo != "" && !seen[message.ReplyTo] {
			seen[message.ReplyTo] = true
			args = append(args, message.ReplyTo)
		}
	}
	if len(args) == 1 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(args)-1), ",")
	// The query reads a bounded prefix of the parent body, 64 characters past
	// the 600 the snippet can use. The margin covers the longest token the
	// mention grammar matches ("@" plus a 4-character prefix plus a 26-character
	// id, or "@slug@project" with a 21-character slug and a 27-character project
	// id: at most 50), so a mention that starts inside the 600 is whole here;
	// one that crosses the read end is trimmed back before rendering, below, so
	// the display pass never sees a partial stored id. SQLite measures every
	// count in characters here (length and substr), and the truncation flag is
	// computed by the same engine on the same text, so the trim decision never
	// compares a Go byte length with a SQL character count. The mention spans
	// the trim and the snippet cut work with are byte spans throughout; see
	// the trim below.
	rows, err := s.readDB.QueryContext(ctx, `SELECT m.id,m.no,m.author_kind,m.author_id,COALESCE(u.login,NULLIF(g.removed_slug,''),g.slug,''),COALESCE(g.project_id,''),substr(ltrim(m.body, ' '||char(9)||char(10)||char(13)),1,664),length(ltrim(m.body, ' '||char(9)||char(10)||char(13))) > 664
		FROM message m LEFT JOIN user u ON m.author_kind='user' AND u.id=m.author_id
		LEFT JOIN agent g ON m.author_kind='agent' AND g.id=m.author_id AND g.revoked_at IS NOT NULL
		WHERE m.room_id=? AND m.id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var textless []any // parents with no text of their own: the attachments are looked at only for these
	for rows.Next() {
		var id, body string
		var truncated bool
		var preview ReplyPreview
		if err := rows.Scan(&id, &preview.No, &preview.AuthorKind, &preview.AuthorID, &preview.AuthorName, &preview.AuthorProjectID, &body, &truncated); err != nil {
			return nil, err
		}
		// A truncated read must not end inside a stored mention: cut the read
		// back to just before a token the mention grammar matches that runs to
		// the read end (the same spans the display pass renders by, so the
		// grammar lives in one place). What remains holds only whole mentions.
		// proseMentionSpans measures its spans in bytes of the body it was
		// given, so the comparison is byte against byte, one unit; the
		// truncation itself is decided by the SQL flag above, in characters,
		// and no Go-side length takes part in that decision.
		if truncated {
			if spans := proseMentionSpans(body); len(spans) > 0 && spans[len(spans)-1].End == len(body) {
				body = strings.TrimRight(body[:spans[len(spans)-1].Start], " \t\r\n")
			}
		}
		preview.raw = body
		// Only the emptiness test, not the cut: the mention renders before the
		// snippet is cut, so a cut cannot split one.
		if MessageSnippet(body, 0) == "" {
			textless = append(textless, id)
		}
		out[id] = preview
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(textless) != 0 {
		files, err := s.db.QueryContext(ctx, `SELECT DISTINCT message_id FROM attachment WHERE message_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(textless)), ",")+`)`, textless...)
		if err != nil {
			return nil, err
		}
		defer files.Close()
		for files.Next() {
			var id string
			if err := files.Scan(&id); err != nil {
				return nil, err
			}
			preview := out[id]
			preview.Snippet = MessageSnippet("", 1)
			out[id] = preview
		}
		if err := files.Err(); err != nil {
			return nil, err
		}
	}
	// A person's snippet is read, so the same display pass the message bodies
	// get names its mentions for the room (the stored bodies keep their ids):
	// the server hands back one copy of the display rule. The mention renders
	// on the uncut text and the cut follows it, so a cut never splits a name.
	previews := make([]Message, 0, len(out))
	at := make([]string, 0, len(out))
	for id, preview := range out {
		previews = append(previews, Message{ID: id, RoomID: roomID, Body: preview.raw})
		at = append(at, id)
	}
	if err := displayMentions(ctx, s.readDB, previews); err != nil {
		return nil, err
	}
	for i, preview := range previews {
		entry := out[at[i]]
		if strings.TrimSpace(entry.raw) != "" {
			entry.Snippet = displaySnippet(preview.Body)
		}
		out[at[i]] = entry
	}
	return out, nil
}

// displaySnippet cuts one rendered line of a body for a quote row: whitespace
// collapsed and cut to 96 characters, with the cut moved ahead of any mention
// it would split, so a quote never shows half a name. Call it only on a body
// the display pass has already rendered; the stored-ID form must never be cut
// into a fragment a later pass cannot resolve.
func displaySnippet(body string) string {
	text := strings.Join(strings.Fields(body), " ")
	runes := []rune(text)
	if len(runes) <= 96 {
		return text
	}
	cut := len(string(runes[:95]))
	for _, span := range proseMentionSpans(text) {
		if span.Start < cut && cut < span.End {
			cut = span.Start
			break // spans do not overlap; the earliest crossing one decides
		}
	}
	return strings.TrimRight(text[:cut], " ") + "…"
}
