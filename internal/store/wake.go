package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

var mentionPattern = regexp.MustCompile(`(?i)@([a-z][a-z0-9_-]*(?:@[a-z0-9_.-]+)?)`)

type roomRecipient struct {
	id, slug, kind, role string
	lead, revoked        bool
	// project is the agent's own project (an ID and a name). In a chat between agents the room has no project, so a
	// project-qualified mention is read against this.
	projectID, projectName string
	// desired is the agent's control state: the stop guarantee reads it at note creation (an unaddressed
	// note is not created for a stopped agent, and no note is created in a closing or closed room).
	desired string
	// createdAt orders agents that share a name: the display of the later duplicate is `name-2`, and `@name-2`
	// resolves to it (see the `-N` branch of resolveMentions).
	createdAt string
	// auto marks a lead that is in the room only because leads are put into every project room: it is addressable, and woken when addressed,
	// but an unaddressed human message does not wake it.
	auto bool
	// implicit marks a project human who can read the room without a
	// room_member row. They are addressable by login, but group tags
	// (@channel, @humans, ...) keep meaning the room's explicit members.
	implicit bool
}

func (tx *Tx) roomRecipients(roomID string) ([]roomRecipient, error) {
	return roomRecipientsFrom(tx.tx.QueryContext, tx.ctx, roomID)
}

func roomRecipientsFrom(query func(context.Context, string, ...any) (*sql.Rows, error), ctx context.Context, roomID string) ([]roomRecipient, error) {
	rows, err := query(ctx, `SELECT a.id,a.slug,r.role_key,r.cap_is_lead,a.revoked_at IS NOT NULL,m.auto=1,a.project_id,p.name,a.created_at,a.desired
		FROM room_member m JOIN agent a ON a.id=m.member_id JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
		WHERE m.room_id=? AND m.member_kind='agent' AND m.left_at IS NULL
		ORDER BY a.id`, roomID)
	if err != nil {
		return nil, err
	}
	var members []roomRecipient
	for rows.Next() {
		var item roomRecipient
		item.kind = "agent"
		if err := rows.Scan(&item.id, &item.slug, &item.role, &item.lead, &item.revoked, &item.auto, &item.projectID, &item.projectName, &item.createdAt, &item.desired); err != nil {
			rows.Close()
			return nil, err
		}
		members = append(members, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	users, err := roomUserRows(query, ctx, roomID)
	if err != nil {
		return nil, err
	}
	for _, user := range users {
		members = append(members, roomRecipient{id: user.id, slug: user.login, kind: "user", implicit: user.implicit})
	}
	return members, nil
}

type roomUserRow struct {
	id, login string
	implicit  bool
}

// roomUserRows lists the humans addressable by `@login` in a room: its active
// room_member user rows that are not disabled, plus, outside private chats (kind dm), every other
// active (not disabled) member of the room's project. Project humans can read an ordinary room
// anyway; a DM stays limited to its two peers. Rows are ordered by user id
// (explicit and implicit members interleaved), the same for server addressing
// and for the client's mention-users list.
func roomUserRows(query func(context.Context, string, ...any) (*sql.Rows, error), ctx context.Context, roomID string) ([]roomUserRow, error) {
	rows, err := query(ctx, `SELECT u.id,u.login,0 FROM room_member m JOIN user u ON u.id=m.member_id
		WHERE m.room_id=? AND m.member_kind='user' AND m.left_at IS NULL AND u.disabled_at IS NULL
		UNION
		SELECT u.id,u.login,1 FROM room r JOIN membership pm ON pm.project_id=r.project_id JOIN user u ON u.id=pm.user_id
		WHERE r.id=? AND r.kind!='dm' AND u.disabled_at IS NULL AND NOT EXISTS (SELECT 1 FROM room_member m WHERE m.room_id=r.id
			AND m.member_kind='user' AND m.member_id=u.id AND m.left_at IS NULL)
		ORDER BY 1`, roomID, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []roomUserRow
	for rows.Next() {
		var row roomUserRow
		if err := rows.Scan(&row.id, &row.login, &row.implicit); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// resolveMessageTargets freezes addressing at insertion time. Targets are
// member IDs, so later role changes or room joins cannot rewrite a message.
func (tx *Tx) resolveMessageTargets(meta *answerMeta, message Message) ([]string, map[string]string, *LoopGuard, error) {
	room, err := meta.room(tx, message.RoomID)
	if err != nil {
		return nil, nil, nil, err
	}
	members, projectID, projectName := room.members, room.projectID, room.projectName
	byID := make(map[string]roomRecipient, len(members))
	for _, member := range members {
		byID[member.id] = member
	}
	// What one agent says in a chat between agents wakes only the other agent: mentions, group tags, replies and handoffs are not read, so
	// the answer to whoever started it goes back to them and nowhere else, and people watching the chat are not addressed.
	if projectID == AgentDMProjectID && message.AuthorKind == "agent" && message.OnlyTargets == nil {
		peers := map[string]string{}
		ids := []string{}
		for _, member := range members {
			if member.kind == "agent" && member.id != message.AuthorID {
				peers[member.id] = "agent_dm"
				ids = append(ids, member.id)
			}
		}
		sort.Strings(ids)
		return ids, peers, nil, nil
	}
	mctx, err := tx.mentionContextForRoom(message.RoomID, projectID)
	if err != nil {
		return nil, nil, nil, err
	}
	targets := resolveMentionsCtx(message.Body, message.AuthorID, members, projectID, projectName, mctx, nil)
	add := func(member roomRecipient, reason string) {
		if member.id == message.AuthorID {
			return
		}
		// A reply is the weakest reason: it never replaces the mention, role or group that already targets the member.
		if _, ok := targets[member.id]; ok && reason == "reply" {
			return
		}
		targets[member.id] = reason
	}
	// Replies, DMs, handoffs, and inbox targets extend or replace mentions.
	// The mention resolver is also used to rank a turn's bounded roster.
	// A reply to a person always targets them (room visibility). A reply from
	// one agent to another wakes the parent's author as well, behind a hop
	// guard: after ReplyWakeHops automatic replies in a row with no person's
	// message between them, the next reply still threads but wakes nobody.
	// A handoff wakes whoever assigned the handoff's current work when that is
	// known and fresh (the reply's author, else the one unambiguous author of
	// the assignment notes the turn consumed), else the room's durable owner
	// (assigner_agent_id; a NULL owner belongs to the project lead); a
	// dispatcher owner wakes only that dispatcher, never another dispatcher or
	// the flow at large. Resolved before the reply, so a handoff that also
	// replies to its target is woken as a handoff and never stopped by the
	// reply guard. An owner that is not a member of the room is not woken here;
	// InsertMessage routes the handoff notice to the lead's home room with a
	// link to the source room.
	handedOff := false
	if message.Handoff && (message.AuthorKind == "agent" || message.AuthorKind == "user") {
		owner, err := tx.handoffOwner(message.RoomID, message.AuthorID, message.ReplyTo, message.SourceOutID)
		if err != nil {
			return nil, nil, nil, err
		}
		targetID := owner
		if targetID != "" {
			ok, err := tx.healthyManager(targetID, true)
			if err != nil {
				return nil, nil, nil, err
			}
			if !ok {
				leadID, err := tx.healthyLeadForFailover(projectID, message.AuthorID)
				if err != nil {
					return nil, nil, nil, err
				}
				targetID = leadID
			}
		}
		if targetID != "" && targetID != message.AuthorID {
			for _, member := range members {
				if member.kind == "agent" && member.id == targetID {
					add(member, "handoff")
					handedOff = true
					break
				}
			}
		}
		if !handedOff && targetID != "" {
			// The owner cannot be woken in this room (it is not a member, or
			// it is not a healthy manager and the lead is not a member either):
			// InsertMessage routes the handoff notice to the lead's home room
			// with a link, so this is not an unaddressed broadcast.
			leadID, err := tx.healthyLeadForFailover(projectID, message.AuthorID)
			if err != nil {
				return nil, nil, nil, err
			}
			if leadID != "" {
				handedOff = true
			}
		}
		if !handedOff && targetID == "" {
			coordinators, err := tx.roomFlowCoordinators(message.RoomID)
			if err != nil {
				return nil, nil, nil, err
			}
			for _, member := range members {
				if coordinators[member.id] && member.id != message.AuthorID {
					add(member, "handoff")
					handedOff = true
					break
				}
			}
		}
	}
	var guard *LoopGuard
	if message.ReplyTo != "" {
		var author string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT author_id FROM message WHERE id=? AND room_id=?`, message.ReplyTo, message.RoomID).Scan(&author)
		if err != nil && err != sql.ErrNoRows {
			return nil, nil, nil, err
		}
		if member, ok := byID[author]; ok {
			switch {
			case message.AuthorKind != "agent" || member.kind == "user":
				add(member, "reply")
			case member.kind == "agent" && member.id != message.AuthorID:
				// A parent the message already targets some other way (a mention, a role, a group) is woken by that, and the
				// guard has nothing to block.
				if _, already := targets[member.id]; already {
					break
				}
				prior, err := tx.recentReplyWakes(message.RoomID, message.ID)
				if err != nil {
					return nil, nil, nil, err
				}
				if prior < ReplyWakeHops {
					add(member, "reply")
				} else if announced, err := tx.loopGuardAnnounced(message.RoomID); err != nil {
					return nil, nil, nil, err
				} else if !announced {
					guard = &LoopGuard{ReplyTo: message.ReplyTo, Hops: prior}
				}
			}
		}
	}
	// A person's reply anywhere in a conversation also reaches the agent that started it, when that is not the author replied to: steering
	// an agent's conversation through someone else's message still gets to that agent. Agents' replies never widen this way.
	if message.AuthorKind == "user" && message.ThreadRoot != "" && message.ThreadRoot != message.ReplyTo {
		var rootKind, rootAuthor string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT author_kind,author_id FROM message WHERE id=? AND room_id=?`, message.ThreadRoot, message.RoomID).Scan(&rootKind, &rootAuthor)
		if err != nil && err != sql.ErrNoRows {
			return nil, nil, nil, err
		}
		if member, ok := byID[rootAuthor]; ok && rootKind == "agent" && member.kind == "agent" {
			if _, already := targets[member.id]; !already {
				add(member, "conversation")
			}
		}
	}
	if message.AuthorKind == "agent" || message.AuthorKind == "user" {
		// The room's kind is part of the room metadata the answer commit already
		// loaded once for this room; only a caller without the cache (the
		// single-message dispatcher-stall path) reads the row again.
		kind := room.roomKind
		if meta == nil {
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind FROM room WHERE id=?`, message.RoomID).Scan(&kind); err != nil {
				return nil, nil, nil, err
			}
		}
		// A chat between agents addresses nobody by being private: people in it are reached by name, like in a room.
		if kind == "dm" && projectID != AgentDMProjectID {
			for _, member := range members {
				if member.kind == "user" {
					add(member, "dm")
				}
			}
		}
		// An agent's message that names nobody and answers nothing (no live @mention of any kind, no reply, no handoff that reached a lead or
		// coordinator, not a private chat with a
		// person) is a broadcast: it wakes every other agent in the room, as an FYI (the note says it was not addressed to them, and they answer only
		// if they have to act). Without it such a message wakes nobody, and a chain of agents that forgot a mention stops there without a word. A
		// mention that reaches nobody (an unknown name, a person) is still a mention: it addresses somebody, it is not a broadcast. Neither is what an
		// agent writes in a turn that was woken by a person in this room (a status, a result, several messages back to them): that is said to the
		// person, whether or not the reply link could be defaulted (it cannot with two notes or two messages), and waking the room for it would put
		// every agent through an FYI turn on the most common flow there is. Neither is a message that asks a person for something (an Inbox ask,
		// needs_attention, proposed answers, open questions): it is addressed to that person, who sees it in the Inbox, and the agents have nothing to add.
		if message.AuthorKind == "agent" && message.OnlyTargets == nil && message.ReplyTo == "" && !handedOff && kind != "dm" && len(proseMentions(message.Body)) == 0 && !asksAPerson(message) {
			answersPerson, err := tx.turnHasPersonNote(message.SourceOutID, message.RoomID)
			if err != nil {
				return nil, nil, nil, err
			}
			if !answersPerson {
				// A broadcast is an automatic wake like a reply to another agent, and counts with them against the same limit: agents that answer each
				// other's broadcasts with broadcasts would go on for ever, so after ReplyWakeHops such wakes in a row with no person's message between
				// them the next one is stored and shown and wakes nobody (said once, like a reply).
				prior, err := tx.recentReplyWakes(message.RoomID, message.ID)
				if err != nil {
					return nil, nil, nil, err
				}
				switch {
				case prior < ReplyWakeHops:
					for _, member := range members {
						if member.kind == "agent" {
							add(member, "broadcast")
						}
					}
				default:
					if announced, err := tx.loopGuardAnnounced(message.RoomID); err != nil {
						return nil, nil, nil, err
					} else if !announced {
						guard = &LoopGuard{Hops: prior, Broadcast: true}
					}
				}
			}
		}
	}
	if message.OnlyTargets != nil {
		reason := message.WakeReason
		if reason == "" {
			reason = "inbox_answer"
		}
		targets = map[string]string{}
		for _, id := range message.OnlyTargets {
			if member, ok := byID[id]; ok {
				add(member, reason)
			}
		}
	}
	ids := make([]string, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, targets, guard, nil
}

// roomFlowCoordinators is the set of the room's live agent members that the project's team flow lets manage agents: the lead, or in the
// leader-dispatcher flow the dispatcher too (see flowManages).
func (tx *Tx) roomFlowCoordinators(roomID string) (map[string]bool, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id,r.role_key,r.cap_is_lead,r.cap_can_spawn,p.team_flow_key
		FROM room_member m JOIN agent a ON a.id=m.member_id JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
		WHERE m.room_id=? AND m.member_kind='agent' AND m.left_at IS NULL AND a.revoked_at IS NULL`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id, role, flow string
		var lead, spawn bool
		if err := rows.Scan(&id, &role, &lead, &spawn, &flow); err != nil {
			return nil, err
		}
		if flowManages(flow, role, lead, spawn) {
			out[id] = true
		}
	}
	return out, rows.Err()
}

// turnHasPersonNote says the turn that wrote a message (named by the outbox row the message came from; none for a message not written by a turn) was
// woken by a note from a person written in the given room.
func (tx *Tx) turnHasPersonNote(outboxID, roomID string) (bool, error) {
	if outboxID == "" {
		return false, nil
	}
	var found int
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM outbox o JOIN turn_note tn ON tn.turn_id=o.turn_id JOIN note n ON n.id=tn.note_id
		JOIN message m ON m.id=n.message_id WHERE o.id=? AND m.author_kind='user' AND m.room_id=?)`, outboxID, roomID).Scan(&found)
	return found == 1, err
}

// resolveMentionTargets applies the same name, role, project, and group
// precedence for wake addressing and turn-roster ranking.
func resolveMentionTargets(body, authorID string, members []roomRecipient, projectID, projectName string) map[string]string {
	return resolveMentions(body, authorID, members, projectID, projectName, nil)
}

// resolveMentions is resolveMentionsCtx without room ownership context, kept
// for callers and tests that resolve a body against a member list only.
func resolveMentions(body, authorID string, members []roomRecipient, projectID, projectName string, trace *[]MentionTrace) map[string]string {
	return resolveMentionsCtx(body, authorID, members, projectID, projectName, mentionContext{}, trace)
}

// resolveMentionsCtx is the one resolver. When trace is non-nil it records, for
// each distinct live token, how the token was read and who it reached; the
// debug inspector uses that to explain an invisible miss. The trace is
// observation only: addressing is identical with or without it. With more
// than one active dispatcher, @dispatcher names the room owner in a task or
// routing room and is ambiguous elsewhere.
func resolveMentionsCtx(body, authorID string, members []roomRecipient, projectID, projectName string, mctx mentionContext, trace *[]MentionTrace) map[string]string {
	byLowerID := make(map[string]roomRecipient, len(members))
	bySlug := map[string][]roomRecipient{}
	// Revoked agents no longer hold their slug: they must not hide the live
	// holders of a same-named role. They stay addressable by slug only when
	// nothing live answers to the token, so the wake is still recorded as
	// skipped rather than silently dropped.
	revokedBySlug := map[string][]roomRecipient{}
	for _, member := range members {
		byLowerID[strings.ToLower(member.id)] = member
		if member.revoked {
			revokedBySlug[strings.ToLower(member.slug)] = append(revokedBySlug[strings.ToLower(member.slug)], member)
			continue
		}
		bySlug[strings.ToLower(member.slug)] = append(bySlug[strings.ToLower(member.slug)], member)
	}
	targets := map[string]string{}
	add := func(member roomRecipient, reason string) {
		if member.id != authorID {
			if mentionReasonStrength(reason) > mentionReasonStrength(targets[member.id]) {
				targets[member.id] = reason
			}
		}
	}
	// record notes one token's reading. Members are listed even when the
	// sender is among them; SelfExcluded says the sender was dropped.
	record := func(token, kind, outcome, reason string, reached []roomRecipient) {
		if trace == nil {
			return
		}
		entry := MentionTrace{Token: token, Kind: kind, Outcome: outcome, Reason: reason, Reached: []TracePerson{}}
		for _, member := range reached {
			if member.id == authorID {
				entry.SelfExcluded = true
				continue
			}
			entry.Reached = append(entry.Reached, TracePerson{ID: member.id, Name: member.slug, Kind: member.kind})
		}
		if outcome == "addressed" && len(entry.Reached) == 0 {
			if entry.SelfExcluded {
				entry.Outcome = "self"
				entry.Reason += "; it names only the sender, who is never addressed by their own message"
			} else {
				entry.Outcome = "empty"
				entry.Reason += "; nobody is in that group right now"
			}
		}
		*trace = append(*trace, entry)
	}
	tracing := trace != nil
	for _, token := range proseMentions(body) {
		switch groupTag(token) {
		case groupMembers:
			var reached []roomRecipient
			for _, member := range members {
				if !member.implicit {
					add(member, "group")
					if tracing {
						reached = append(reached, member)
					}
				}
			}
			record(token, "group", "addressed", "group tag: every explicit room member (agents and humans in the room), except project humans who are not members", reached)
		case groupAIs:
			var reached []roomRecipient
			for _, member := range members {
				if member.kind == "agent" {
					add(member, "group")
					if tracing {
						reached = append(reached, member)
					}
				}
			}
			record(token, "group", "addressed", "group tag: every AI agent in the room", reached)
		case groupHumans:
			var reached []roomRecipient
			for _, member := range members {
				if member.kind == "user" && !member.implicit {
					add(member, "group")
					if tracing {
						reached = append(reached, member)
					}
				}
			}
			record(token, "group", "addressed", "group tag: every human who is an explicit room member", reached)
		default:
			if member, ok := byLowerID[token]; ok {
				add(member, "mention")
				record(token, "full_id", "addressed", "exact full ID of a room member", []roomRecipient{member})
				continue
			}
			if strings.Contains(token, "@") {
				parts := strings.SplitN(token, "@", 2)
				// The project part names the room's project or, in a chat between agents (whose room has none), the agent's own.
				inProject := func(member roomRecipient) bool {
					return parts[1] == strings.ToLower(projectName) || parts[1] == strings.ToLower(projectID) ||
						projectID == AgentDMProjectID && (parts[1] == strings.ToLower(member.projectName) || parts[1] == strings.ToLower(member.projectID))
				}
				matchesProject := parts[1] == strings.ToLower(projectName) || parts[1] == strings.ToLower(projectID)
				for _, member := range members {
					matchesProject = matchesProject || member.kind == "agent" && strings.ToLower(member.slug) == parts[0] && inProject(member)
				}
				if matchesProject {
					var reached []roomRecipient
					for _, member := range append(append([]roomRecipient(nil), bySlug[parts[0]]...), revokedBySlug[parts[0]]...) {
						if member.kind == "agent" && inProject(member) {
							add(member, "mention")
							if tracing {
								reached = append(reached, member)
							}
						}
					}
					if len(reached) == 0 {
						reached = resolveDuplicateSuffix(parts[0], members, func(member roomRecipient) bool { return inProject(member) })
						if len(reached) > 0 {
							for _, member := range reached {
								add(member, "mention")
							}
							record(token, "duplicate_suffix", "addressed", "slug with an ordinal suffix plus project: the later agent of that name in this project", reached)
							continue
						}
						record(token, "project_qualified", "no_match", fmt.Sprintf("the project part matches, but no agent in this room has the slug %q", parts[0]), nil)
					} else {
						record(token, "project_qualified", "addressed", "slug plus project: the agent with that slug in this project", reached)
					}
				} else {
					record(token, "project_qualified", "no_match", fmt.Sprintf("the project part %q is neither this project's name nor its ID, so nothing matches", parts[1]), nil)
				}
				continue
			}
			matches := bySlug[token]
			agents := 0
			for _, member := range matches {
				if member.kind == "agent" {
					agents++
				}
			}
			if len(matches) == 1 {
				add(matches[0], "mention") // An exact slug wins over a role.
				record(token, "slug", "addressed", "exact slug of a room member (a slug wins over a role of the same name)", matches)
			} else if agents == 1 {
				// One agent and one or more people share the name (a person's login equal to the agent's slug). The token names
				// that agent as surely as it names them, and a mention of an agent must always wake it: reading the clash as
				// ambiguous addressed nobody, so the agent missed every bare @mention while replies and handoffs still reached it.
				// Everyone who holds the name is addressed; waking one more reader is cheaper than a silent miss.
				for _, member := range matches {
					add(member, "mention")
				}
				record(token, "slug", "addressed", fmt.Sprintf("the agent with the slug %q and the people with that login share the name, so all of them are addressed; write @%s@%s to address only the agent", token, token, projectName), matches)
			} else if len(matches) > 1 {
				record(token, "slug", "ambiguous", fmt.Sprintf("%d room members share the slug %q, so nobody is addressed; write the full form such as @%s@%s to address one", len(matches), token, token, projectName), matches)
			} else if strings.EqualFold(token, "dispatcher") && mctx.dispatcherCount > 1 {
				if target, ok, ambiguous := mctx.dispatcherRoleTarget(members); ok {
					add(target, "role")
					record(token, "role", "addressed", fmt.Sprintf("more than one dispatcher is active; in this %s room @dispatcher names the room owner @%s", mctx.roomKind, target.id), []roomRecipient{target})
				} else {
					record(token, "role", "ambiguous", fmt.Sprintf("more than one dispatcher is active and this room's @dispatcher does not name one; write the full ID of the dispatcher you mean: %s", dispatcherAmbiguityList(ambiguous)), ambiguous)
				}
			} else {
				roleHit := false
				var reached []roomRecipient
				for _, member := range members {
					if member.kind == "agent" && !member.revoked && strings.EqualFold(member.role, token) {
						add(member, "role")
						if tracing {
							reached = append(reached, member)
						}
						roleHit = true
					}
				}
				if roleHit {
					record(token, "role", "addressed", "assigned role key: the AI agents currently holding that role in this room", reached)
					continue
				}
				var revoked []roomRecipient
				for _, member := range members {
					if member.kind == "agent" && member.revoked && strings.EqualFold(member.role, token) {
						add(member, "role")
						if tracing {
							revoked = append(revoked, member)
						}
					}
				}
				for _, member := range revokedBySlug[token] {
					add(member, "mention")
					if tracing {
						revoked = append(revoked, member)
					}
				}
				if len(revoked) > 0 {
					record(token, "revoked", "addressed", "only revoked agents answer to this name; they are recorded as not woken", revoked)
					continue
				}
				// A `-2`, `-3`, ... suffix names a later duplicate of a name in this room (the display of the second agent called
				// `name` is `name-2`), so a person can address it. An exact slug always wins first, so a real agent called
				// `name-2` is never shadowed by the ordinal reading.
				if reached := resolveDuplicateSuffix(token, members, func(member roomRecipient) bool { return !member.revoked }); len(reached) > 0 {
					for _, member := range reached {
						add(member, "mention")
					}
					record(token, "duplicate_suffix", "addressed", "ordinal suffix: the later agent of that name in this room (shown as name-2, name-3, ...)", reached)
					continue
				}
				record(token, "none", "no_match", "no room member, role key, or group tag has this name", nil)
			}
		}
	}
	if trace != nil {
		for _, ignored := range ignoredMentions(body) {
			// Only a token that would have reached someone was a real miss;
			// Java annotations, user@host, and other code noise are left out.
			var probe []MentionTrace
			would := resolveMentions("@"+ignored.Token, authorID, members, projectID, projectName, &probe)
			reachable := len(would) > 0
			for _, entry := range probe {
				reachable = reachable || entry.Outcome == "ambiguous"
				if entry.Outcome == "addressed" || entry.Outcome == "ambiguous" {
					ignored.WouldReach = append(ignored.WouldReach, entry.Reached...)
				}
			}
			if reachable {
				*trace = append(*trace, ignored)
			}
		}
	}
	return targets
}

// ignoredMentions lists @tokens that appear in the raw body but never in live
// prose, which is the invisible miss: they sit in inline code, a fence, an
// indented block, or are escaped with a backslash, so they address nobody.
func ignoredMentions(body string) []MentionTrace {
	live := map[string]bool{}
	for _, token := range proseMentions(body) {
		live[token] = true
	}
	seen := map[string]bool{}
	out := []MentionTrace{}
	for _, match := range mentionPattern.FindAllStringSubmatchIndex(body, -1) {
		if !mentionStartsToken(body, match[0]) {
			continue
		}
		name := strings.TrimRight(strings.ToLower(body[match[2]:match[3]]), "-_")
		if live[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, MentionTrace{Token: name, Kind: "ignored", Outcome: "ignored", Reached: []TracePerson{}, WouldReach: []TracePerson{},
			Reason: "written inside backticks or a code block, or escaped with a backslash, so it is shown literally and addresses nobody"})
	}
	return out
}

// resolveDuplicateSuffix reads a `name-2` token as the n-th agent (1-based,
// n-1 >= 1) of that name among the room's live agents in creation order, and
// returns it when it exists. Agents sharing a name show as `name`, `name-2`,
// ... in creation order, so this is the token the display teaches.
func resolveDuplicateSuffix(token string, members []roomRecipient, keep func(roomRecipient) bool) []roomRecipient {
	base, n, ok := splitDuplicateSuffix(token)
	if !ok {
		return nil
	}
	var agents []roomRecipient
	for _, member := range members {
		if member.kind == "agent" && strings.ToLower(member.slug) == base && keep(member) {
			agents = append(agents, member)
		}
	}
	sort.Slice(agents, func(i, j int) bool { return agentOrder(agents[i], agents[j]) })
	if n > len(agents) {
		return nil
	}
	return []roomRecipient{agents[n-1]}
}

func mentionReasonStrength(reason string) int {
	switch reason {
	case "mention":
		return 3
	case "role":
		return 2
	case "group":
		return 1
	default:
		return 0
	}
}

// ReplyWakeHops is how many automatic agent-to-agent wakes (a reply to another agent's message, or a broadcast) a room allows in a row, with no
// person's message between them, inside ReplyWakeWindow.
const ReplyWakeHops = 4

// ReplyWakeWindow bounds the count to recent history, so an old exchange does not silence replies hours later.
const ReplyWakeWindow = 30 * time.Minute

// LoopGuard says an agent's reply was threaded but deliberately did not wake its parent's author (or an agent's broadcast woke nobody), because the
// room had already seen ReplyWakeHops such wakes. Hops is the number of wakes that were allowed.
type LoopGuard struct {
	ReplyTo   string
	Hops      int
	Broadcast bool // the blocked message was a broadcast, not a reply
}

// recentReplyWakes counts, in a room, the agent messages that woke another agent by reply or by broadcast since the last message from a person, within
// ReplyWakeWindow (one message counts once however many agents a broadcast woke). Counting per room rather than up one reply chain means a reply to an older message does not start the count again;
// a person's message does. Only wakes that happened count, so a reply that was blocked, or whose parent a mention woke anyway, adds nothing.
func (tx *Tx) recentReplyWakes(roomID, excludeID string) (int, error) {
	cutoff := time.Now().UTC().Add(-ReplyWakeWindow).Format(timestampLayout)
	var count int
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(DISTINCT m.id) FROM note n JOIN message m ON m.id=n.message_id
		WHERE m.room_id=? AND m.id<>? AND m.author_kind='agent' AND n.wake_reason IN ('reply','broadcast') AND m.created_at>=?
		AND m.seq>COALESCE((SELECT MAX(seq) FROM message WHERE room_id=? AND author_kind='user'),0)`,
		roomID, excludeID, cutoff, roomID).Scan(&count)
	return count, err
}

// loopGuardAnnounced says the room has already been told about a stopped exchange since the last message from a person, so the notice
// appears once per run of replies however many more are blocked.
func (tx *Tx) loopGuardAnnounced(roomID string) (bool, error) {
	cutoff := time.Now().UTC().Add(-ReplyWakeWindow).Format(timestampLayout)
	var found int
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE kind='loop_guard' AND room_id=? AND created_at>=?
		AND created_at>=COALESCE((SELECT MAX(created_at) FROM message WHERE room_id=? AND author_kind='user'),''))`, roomID, cutoff, roomID).Scan(&found)
	return found == 1, err
}

func (tx *Tx) queueMessageWakes(meta *answerMeta, message Message, targets map[string]string, projectID, roomKind, lifecycle string) error {
	room, err := meta.room(tx, message.RoomID)
	if err != nil {
		return err
	}
	members := room.members
	// An agent's message in a chat between agents wakes the other one only while the chat is under its hourly turn limit; a person's always does.
	agentChatFull, capped := false, false
	if projectID == AgentDMProjectID && message.AuthorKind == "agent" {
		turns, err := tx.agentChatTurns(message.RoomID)
		if err != nil {
			return err
		}
		agentChatFull = turns >= AgentDMTurnsPerHour
	}
	// A person's message in a chat between agents wakes only the agents whose project that person reaches (owner or operator there, or the
	// instance owner): being allowed to write because of one agent's project must not let them put the other project's agent to work.
	reaches := map[string]bool{}
	if projectID == AgentDMProjectID && message.AuthorKind == "user" {
		for _, member := range members {
			if member.kind != "agent" {
				continue
			}
			ok, err := userReaches(tx.ctx, tx.tx, message.AuthorID, member.projectID)
			if err != nil {
				return err
			}
			reaches[member.id] = ok
		}
	}
	for _, member := range members {
		if member.kind != "agent" {
			continue
		}
		reason := targets[member.id]
		if message.AuthorKind == "user" && len(targets) == 0 && message.OnlyTargets == nil {
			reason = "human_message"
		}
		if message.AuthorKind == "system" && message.OnlyTargets == nil {
			reason = ""
		}
		skip := ""
		switch {
		case member.id == message.AuthorID:
			skip = "self"
		case member.revoked:
			skip = "revoked"
		case projectID == AgentDMProjectID && message.AuthorKind == "user" && !reaches[member.id]:
			skip = "no_reach"
		case message.AuthorKind == "system" && message.OnlyTargets == nil:
			skip = "system_chatter"
		case reason == "":
			skip = "not_addressed"
		case member.role == "advisor" && roomKind != "dm" && (reason == "human_message" || reason == "broadcast"):
			skip = "not_addressed"
		case (reason == "human_message" || reason == "broadcast") && member.auto:
			skip = "auto_member" // the lead reads this room but was not put in it; an unaddressed message is the worker's
		}
		if skip == "" && lifecycle != "open" {
			// The stop guarantee reads the room's lifecycle at note creation: a closing or closed room starts no turn for
			// anybody, addressed or not (a re-opened room's history is read on the next turn instead).
			skip = "room_" + lifecycle
		}
		if skip == "" && member.desired == "stopped" && !(reason == "human_message" && roomKind == "dm" && projectID != AgentDMProjectID) && (reason == "human_message" || reason == "broadcast" || reason == "group") {
			// A stopped agent gets no turn from room chatter: an unaddressed note is not created for it. A note addressed
			// to it (a mention, a reply, a handoff, or a person's plain message in their DM with it) stays queued in an open room for when it is started again.
			skip = "agent_stopped"
		}
		if skip == "" && reason == "agent_dm" && agentChatFull {
			skip = "dm_turn_cap"
			capped = true
		}
		if skip != "" {
			if _, err := tx.AppendEvent(Event{Kind: "message_not_woken", ProjectID: projectID, RoomID: message.RoomID,
				AgentID: member.id, PayloadJSON: payloadJSON(map[string]string{"message_id": message.ID, "reason": skip})}); err != nil {
				return err
			}
			// A message with nothing in it for this agent counts as seen at once (its seen marker, see RoomReadReceipts); one that was
			// meant for it and did not get through (revoked, out of reach, a full agent chat) does not.
			if skip == "not_addressed" || skip == "system_chatter" || skip == "auto_member" {
				// Only for an agent that is running: a stopped one saw nothing after it stopped, so its marker stays where it stopped.
				if _, err := tx.Exec(`INSERT INTO agent_room_seen(room_id,agent_id,seq)
					SELECT ?,a.id,? FROM agent a WHERE a.id=? AND a.desired!='stopped' AND a.observed!='stopped'
					ON CONFLICT(room_id,agent_id) DO UPDATE SET seq=MAX(seq,excluded.seq)`, message.RoomID, message.Seq, member.id); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := tx.insertNote(meta, Note{AgentID: member.id, MessageID: message.ID, RoomID: message.RoomID, WakeReason: reason}, message.RoomID); err != nil {
			return err
		}
	}
	if capped {
		return tx.announceAgentChatCap(message.RoomID)
	}
	return nil
}

// proseMentions ignores fenced, inline and indented code, plus escaped @.
// liveProse returns body with code (fenced, indented, inline) and escaped
// \@ mentions blanked to spaces, so only live prose remains for addressing.
func liveProse(body string) string {
	live, _ := liveProseSpans(body)
	return live
}

// The live group tags, once: who a group-tagged message reaches is decided by groupTag.
const (
	groupMembers = "members" // @channel, @here, @everyone, @all: every explicit room member
	groupAIs     = "ais"     // @ais: every AI agent in the room
	groupHumans  = "humans"  // @humans: every explicit human member
)

// groupTag classifies a lower-cased @token: one of the group constants, or "" when it is a name (a slug, a role, a full ID).
func groupTag(token string) string {
	switch token {
	case "channel", "everyone", "all", "here":
		return groupMembers
	case "ais":
		return groupAIs
	case "humans":
		return groupHumans
	}
	return ""
}

func proseMentions(body string) []string {
	seen := map[string]bool{}
	var mentions []string
	for _, span := range proseMentionSpans(body) {
		if !mentionStartsToken(body, span.Start) {
			continue
		}
		name := span.Token
		if !seen[name] {
			seen[name] = true
			mentions = append(mentions, name)
		}
	}
	return mentions
}

func hasClosingBacktickRun(line string, from, length int) bool {
	for i := from; i < len(line); i++ {
		if line[i] != '`' {
			continue
		}
		end := i + 1
		for end < len(line) && line[end] == '`' {
			end++
		}
		if end-i == length {
			return true
		}
		i = end - 1
	}
	return false
}

// filledJSON is whether a raw JSON column carries something: not empty, null or an empty array or object.
func filledJSON(raw string) bool {
	switch strings.TrimSpace(raw) {
	case "", "null", "[]", "{}":
		return false
	}
	return true
}

// asksAPerson is whether a message carries a request to a person: an Inbox ask, needs_attention, proposed answers or open questions. A
// managed agent's card is its manager's to answer (see messageForPersonSQL), but it still selects somebody, so it keeps the room from
// reading the message as a broadcast that every agent has to answer.
func asksAPerson(message Message) bool {
	return message.NeedsAttention || filledJSON(message.AskJSON) || filledJSON(message.ProposedAnswersJSON) || filledJSON(message.OpenQuestionsJSON)
}
