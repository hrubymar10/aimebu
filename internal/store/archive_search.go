package store

import (
	"context"
	"strings"
	"unicode/utf8"
)

// ArchiveHit is one text match inside a closed room of the caller's project.
type ArchiveHit struct {
	RoomID    string `json:"room_id"`
	RoomName  string `json:"room_name"`
	MessageID string `json:"message_id"`
	Snippet   string `json:"snippet"`
	CreatedAt string `json:"created_at"`
}

// archiveHitLimit caps how many matches one archive search may return.
const archiveHitLimit = 50

// ArchiveSearch finds message bodies in this project's closed rooms for one
// member, keeping other members' private chats out like the room lists do.
// A stored body keeps its mentions as agent IDs, so an `@name` in the query
// also matches the stored IDs of the project's agents of that name, and the
// snippets come back as display text.
func (s *Store) ArchiveSearch(ctx context.Context, projectID, userID, query string, limit int) ([]ArchiveHit, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > archiveHitLimit {
		limit = archiveHitLimit
	}
	matchClause, matchArgs, err := archiveMatchPattern(ctx, s.db, projectID, query)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.room_id,m.body,m.created_at,r.title
		FROM message m JOIN room r ON r.id=m.room_id
		WHERE r.project_id=? AND r.lifecycle='closed' AND COALESCE(r.dm_key,'') NOT LIKE '`+bugChatKeyPrefix+`%'
		  AND (r.kind!='dm' OR EXISTS (
			SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user'
			AND own.member_id=? AND own.left_at IS NULL))
		  AND (r.restricted=0 OR EXISTS (
			SELECT 1 FROM membership oversight WHERE oversight.project_id=r.project_id
			AND oversight.user_id=? AND oversight.role IN ('owner','operator')) OR EXISTS (
			SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user'
			AND own.member_id=? AND own.left_at IS NULL))
		  AND (`+matchClause+`)
		ORDER BY m.created_at DESC,m.seq DESC LIMIT ?`,
		append([]any{projectID, userID, userID, userID}, append(matchArgs, any(limit))...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArchiveHit{}
	var messages []Message
	for rows.Next() {
		var hit ArchiveHit
		var body string
		if err := rows.Scan(&hit.MessageID, &hit.RoomID, &body, &hit.CreatedAt, &hit.RoomName); err != nil {
			return nil, err
		}
		messages = append(messages, Message{RoomID: hit.RoomID, Body: body})
		out = append(out, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // before the entity rewrite: it queries this database too
	if err := displayMentions(ctx, s.db, messages); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Snippet = snippetAround(messages[i].Body, query)
	}
	return out, nil
}

// ArchiveSearchBugChats finds message bodies in closed bug-report chats for one person, the archive-search counterpart of the
// agent-chat list: the person's footing decides (agentChatPeopleSQL, chatRead), which for a bug chat is the instance owner alone. The hits keep
// the ArchiveHit shape so the server route can serve both searches with one response body; the snippets come back as display text.
func (s *Store) ArchiveSearchBugChats(ctx context.Context, userID, query string, limit int) ([]ArchiveHit, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > archiveHitLimit {
		limit = archiveHitLimit
	}
	matchClause, matchArgs, err := archiveMatchPattern(ctx, s.db, "", query)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.room_id,m.body,m.created_at,r.title
		FROM message m JOIN room r ON r.id=m.room_id
		WHERE r.project_id=`+agentDMProjectSQL+` AND r.lifecycle='closed' AND COALESCE(r.dm_key,'') LIKE '`+bugChatKeyPrefix+`%'
		  AND `+agentChatPeopleSQL("?", chatRead)+`
		  AND (`+matchClause+`)
		ORDER BY m.created_at DESC,m.seq DESC LIMIT ?`,
		append([]any{userID}, append(matchArgs, any(limit))...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArchiveHit{}
	var messages []Message
	for rows.Next() {
		var hit ArchiveHit
		var body string
		if err := rows.Scan(&hit.MessageID, &hit.RoomID, &body, &hit.CreatedAt, &hit.RoomName); err != nil {
			return nil, err
		}
		messages = append(messages, Message{RoomID: hit.RoomID, Body: body})
		out = append(out, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // before the entity rewrite: it queries this database too
	if err := displayMentions(ctx, s.db, messages); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Snippet = snippetAround(messages[i].Body, query)
	}
	return out, nil
}

// archiveMatchPattern builds the LIKE clause that matches the query in a
// stored body: the query itself, plus, for every `@name` in it, the stored ID
// form of each not-removed agent of the project with that name and of each
// member of the project with that login (person mentions are stored as
// `@usr_<id>` the same way agent mentions are stored as `@agt_<id>`). An empty
// projectID resolves a name across every project: the bug-chat search uses it,
// because the agents of a bug chat belong to their own projects, not to the
// agent-chat project the chat is filed under.
func archiveMatchPattern(ctx context.Context, q rowQuerier, projectID, query string) (string, []any, error) {
	clauses := []string{`m.body LIKE ? ESCAPE '\'`}
	args := []any{likePattern(query)}
	var names []string
	seen := map[string]bool{}
	for _, m := range mentionPattern.FindAllStringSubmatch(query, -1) {
		token := strings.TrimRight(strings.ToLower(m[1]), "-_")
		if strings.HasPrefix(token, "agt_") || seen[token] {
			continue
		}
		seen[token] = true
		names = append(names, token)
	}
	if len(names) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")
		var lookupArgs []any
		agentScope, userScope := "", ""
		if projectID != "" {
			agentScope, userScope = ` AND a.project_id=?`, ` AND mb.project_id=?`
			lookupArgs = append(lookupArgs, projectID)
		}
		lookupArgs = append(lookupArgs, namesToArgs(names)...)
		if projectID != "" {
			lookupArgs = append(lookupArgs, projectID)
		}
		lookupArgs = append(lookupArgs, namesToArgs(names)...)
		rows, err := q.QueryContext(ctx, `SELECT a.id,a.slug FROM agent a
			WHERE a.revoked_at IS NULL`+agentScope+` AND lower(a.slug) IN (`+marks+`)
			UNION
			SELECT u.id,u.login FROM user u JOIN membership mb ON mb.user_id=u.id`+userScope+`
			WHERE lower(u.login) IN (`+marks+`)`,
			lookupArgs...)
		if err != nil {
			return "", nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, slug string
			if err := rows.Scan(&id, &slug); err != nil {
				return "", nil, err
			}
			clauses = append(clauses, `m.body LIKE ? ESCAPE '\'`)
			args = append(args, likePattern("@"+id))
		}
		if err := rows.Err(); err != nil {
			return "", nil, err
		}
	}
	return strings.Join(clauses, " OR "), args, nil
}

func namesToArgs(names []string) []any {
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = name
	}
	return args
}

// likePattern escapes LIKE wildcards so a query cannot widen its own match.
func likePattern(query string) string {
	var out strings.Builder
	out.Grow(len(query) + 2)
	out.WriteByte('%')
	for _, r := range query {
		if r == '\\' || r == '%' || r == '_' {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	out.WriteByte('%')
	return out.String()
}

// snippetAround keeps a rune-safe window around the first case-insensitive hit.
func snippetAround(body, query string) string {
	const window = 60
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	at := runeIndex(strings.ToLower(trimmed), strings.ToLower(query))
	if at < 0 {
		at = 0
	}
	start := at - window
	if start < 0 {
		start = 0
	}
	end := at + utf8.RuneCountInString(query) + window
	if end > len(runes) {
		end = len(runes)
	}
	snippet := string(runes[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(runes) {
		snippet += "…"
	}
	return snippet
}

// runeIndex maps a byte offset into a rune offset so windows stay UTF-8 safe.
func runeIndex(hay, needle string) int {
	at := strings.Index(hay, needle)
	if at < 0 {
		return -1
	}
	return utf8.RuneCountInString(hay[:at])
}
