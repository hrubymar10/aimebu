package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	matchClause, matchArgs, mention, err := archiveMatchPattern(ctx, s.db, projectID, query)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.room_id,m.body,m.created_at,r.title
		FROM message m JOIN room r ON r.id=m.room_id
		WHERE r.project_id=? AND r.lifecycle='closed'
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
		// The LIKE clauses only prefilter; a mention query keeps a row only
		// when a live prose mention in the body names what the query expanded
		// to. Without this, @wren also matches @wrenothy, an email localpart
		// and a name inside inline code. The limit applies before this check,
		// so a page of prefilter false positives can crowd a true match out;
		// the prefilter is narrow and the limit is generous.
		if mention.active() && !mention.hit(body) {
			continue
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
		out[i].Snippet = snippetAroundMention(messages[i].Body, query, mention)
	}
	return out, nil
}

// archiveMentionQuery is what one query's mention tokens expanded to: the
// tokens themselves (a stored body may spell one literally) and the member IDs
// the tokens resolve to (a stored body carries the ID form). Both are
// lower-cased, the way mention spans are read.
type archiveMentionQuery struct {
	tokens map[string]bool
	ids    map[string]bool
}

func (m archiveMentionQuery) active() bool { return len(m.tokens) > 0 || len(m.ids) > 0 }

// hit says whether one candidate body keeps its place in the results: a live
// prose mention span in it names a token or an ID the query expanded to. An @
// glued to a preceding word character (an email address, user@host) is part of
// that word, not a mention, the same guard proseMentions applies.
func (m archiveMentionQuery) hit(body string) bool {
	for _, span := range proseMentionSpans(body) {
		if !mentionStartsToken(body, span.Start) {
			continue
		}
		if m.tokens[span.Token] || m.ids[span.Token] {
			return true
		}
	}
	return false
}

// archiveNameLookup is one entry of the slug lookup: a name and, when the
// query asked for an ordinal form, the position it names (0 for the name
// itself).
type archiveNameLookup struct {
	name    string
	ordinal int
}

// lookupNames reads the distinct names one slug lookup covers.
func lookupNames(names []archiveNameLookup) []string {
	out := make([]string, 0, len(names))
	for _, item := range names {
		out = append(out, item.name)
	}
	return out
}

// archiveMatchPattern builds the LIKE prefilter that matches the query in a
// stored body: the query itself, plus, for every `@name` in it, the stored ID
// form of each agent of the project with that name and of each member of the
// project with that login (person mentions are stored as `@usr_<id>` the same
// way agent mentions are stored as `@agt_<id>`). Removed agents keep their
// name in the lookup: an archive keeps history about them, and their stored
// mentions should stay findable. It also returns what the tokens expanded to,
// the check the prefiltered rows are judged by.
func archiveMatchPattern(ctx context.Context, q rowQuerier, projectID, query string) (string, []any, archiveMentionQuery, error) {
	mention := archiveMentionQuery{tokens: map[string]bool{}, ids: map[string]bool{}}
	clauses := []string{`m.body LIKE ? ESCAPE '\'`}
	args := []any{likePattern(query)}
	var projectName string
	if err := q.QueryRowContext(ctx, `SELECT lower(name) FROM project WHERE id=?`, projectID).Scan(&projectName); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, mention, err
	}
	// names carries one lookup entry per distinct name: the name itself and,
	// for an ordinal token, the base name with its position. An exact-slug
	// token resolves only through itself, so it takes a separate list.
	var names []archiveNameLookup
	var ordinalNames []archiveNameLookup
	seen := map[string]bool{}
	addToken := func(token string) {
		mention.tokens[token] = true
	}
	addName := func(name string, ordinal int) {
		key := name + fmt.Sprintf("#%d", ordinal)
		if seen[key] {
			return
		}
		seen[key] = true
		if ordinal >= 2 {
			// An ordinal token resolves only through the ordinal query: the
			// base name never enters the slug lookup, so no other holder of
			// the base name matches an ordinal token.
			ordinalNames = append(ordinalNames, archiveNameLookup{name: name, ordinal: ordinal})
			return
		}
		names = append(names, archiveNameLookup{name: name, ordinal: ordinal})
	}
	for _, m := range mentionPattern.FindAllStringSubmatch(query, -1) {
		token := strings.TrimRight(strings.ToLower(m[1]), "-_")
		addToken(token)
		name, project := token, ""
		if at := strings.Index(token, "@"); at >= 0 {
			name, project = token[:at], token[at+1:]
			// A qualified token names a project; only one of this project
			// resolves through the slug lookup, the way the write path reads
			// it. Another project's token stays a literal match.
			if project != projectName && project != strings.ToLower(projectID) {
				continue
			}
			name = token[:at]
		}
		// An exact slug or login always wins over the ordinal reading (an
		// agent really called name-2 is not shadowed by it), the way the
		// write path reads the token. Only when nothing answers to the full
		// token does name-2 read as the n-th agent of name.
		if exact, err := archiveExactNameExists(ctx, q, projectID, name); err != nil {
			return "", nil, mention, err
		} else if exact {
			addName(name, 0)
			continue
		}
		if base, n, ok := splitDuplicateSuffix(name); ok {
			addName(base, n)
			continue
		}
		addName(name, 0)
	}
	if len(names) > 0 {
		lookupArgs := append([]any{projectID}, namesToArgs(lookupNames(names))...)
		lookupArgs = append(lookupArgs, projectID)
		lookupArgs = append(lookupArgs, namesToArgs(lookupNames(names))...)
		rows, err := q.QueryContext(ctx, `SELECT a.id FROM agent a
			WHERE a.project_id=? AND lower(a.slug) IN (`+strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")+`)
			UNION
			SELECT u.id FROM user u JOIN membership mb ON mb.project_id=? AND mb.user_id=u.id
			WHERE lower(u.login) IN (`+strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")+`)`,
			lookupArgs...)
		if err != nil {
			return "", nil, mention, err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return "", nil, mention, err
			}
			clauses = append(clauses, `m.body LIKE ? ESCAPE '\'`)
			args = append(args, likePattern("@"+id))
			mention.ids[strings.ToLower(id)] = true
		}
		if err := rows.Err(); err != nil {
			return "", nil, mention, err
		}
	}
	// An ordinal token names the n-th agent of that name in creation
	// order, the way the display shows duplicates. The order is read over
	// the whole project, not over the room a stored mention was written
	// in: an approximation of the room-time count, good enough for a
	// search. Removed agents participate like the slug lookup above.
	for _, item := range ordinalNames {
		if item.ordinal < 2 {
			continue
		}
		var id string
		err := q.QueryRowContext(ctx, `SELECT a.id FROM agent a
			WHERE a.project_id=? AND lower(a.slug)=? ORDER BY a.created_at,a.id LIMIT 1 OFFSET ?`,
			projectID, item.name, item.ordinal-1).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", nil, mention, err
		}
		clauses = append(clauses, `m.body LIKE ? ESCAPE '\'`)
		args = append(args, likePattern("@"+id))
		mention.ids[strings.ToLower(id)] = true
	}
	return strings.Join(clauses, " OR "), args, mention, nil
}

func namesToArgs(names []string) []any {
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = name
	}
	return args
}

// archiveExactNameExists says whether an agent slug or a project member's
// login answers to the exact full token, the lookup the ordinal reading of a
// name-N token defers to. An error propagates; false without one means no
// exact holder.
func archiveExactNameExists(ctx context.Context, q rowQuerier, projectID, name string) (bool, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT a.id FROM agent a
		WHERE a.project_id=? AND lower(a.slug)=?
		UNION ALL
		SELECT u.id FROM user u JOIN membership mb ON mb.project_id=? AND mb.user_id=u.id
		WHERE lower(u.login)=? LIMIT 1`, projectID, name, projectID, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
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
	at := runeIndex(strings.ToLower(strings.TrimSpace(body)), strings.ToLower(query))
	return snippetWindow(body, at, utf8.RuneCountInString(query))
}

// snippetAroundMention centers the snippet the way snippetAround does, and,
// when the raw query text is absent (the body matched through a stored member
// ID the display may spell differently), on the first live mention span whose
// token the query expanded to.
func snippetAroundMention(body, query string, mention archiveMentionQuery) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}
	if at := runeIndex(strings.ToLower(trimmed), strings.ToLower(query)); at >= 0 || !mention.active() {
		return snippetAround(body, query)
	}
	for _, span := range proseMentionSpans(trimmed) {
		if !mentionStartsToken(trimmed, span.Start) {
			continue
		}
		if mention.tokens[span.Token] || mention.ids[span.Token] {
			return snippetWindow(trimmed, utf8.RuneCountInString(trimmed[:span.Start]), span.End-span.Start)
		}
	}
	return snippetAround(body, query)
}

// snippetWindow keeps a rune-safe window of length runes around the rune
// offset at, ellipsised at the edges it cuts into.
func snippetWindow(body string, at, length int) string {
	const window = 60
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if at < 0 {
		at = 0
	}
	start := at - window
	if start < 0 {
		start = 0
	}
	end := at + length + window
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
