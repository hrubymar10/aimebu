package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The model-approval gate (A10-2): an agent-initiated spawn may not pick a
// harness or model outside the role's default pool unless the request carries
// approved_by, the message of a person in the same project that approved that
// exact choice. A person's own spawn is never gated.

// spawnChoiceInPool says whether the harness choice an agent's spawn request
// names is one of the role's default pool entries. Every field the request
// sets must match one pool entry; an empty field means the pool decides that
// part (the launcher's tool and variant, the model it lists). A launcher_id
// the request names must be the pool entry's launcher. A role
// with no configured default has no pool to be outside of: nothing is
// pre-approved, and the existing rule for that case (an unavailable default
// needs a reason and says so in the room notice) stands. A pool entry's model
// is never empty (ValidateSpawnDefaults), so a request that names a model
// matches only an entry configured with that model.
func (s *Server) spawnChoiceInPool(ctx context.Context, projectID, roleKey string, req agentSpawnRequest) (bool, error) {
	defaults, err := s.Store.RoleSpawnDefaults(ctx, projectID, roleKey)
	if err != nil {
		return false, err
	}
	if len(defaults.DefaultAgents) == 0 {
		return true, nil
	}
	for _, choice := range defaults.DefaultAgents {
		launcher, err := s.Store.SpawnDefaultLauncher(ctx, choice.LauncherID)
		if errors.Is(err, sql.ErrNoRows) {
			continue // a launcher that no longer exists approves nothing
		}
		if err != nil {
			return false, err
		}
		if req.LauncherID != "" && req.LauncherID != choice.LauncherID {
			continue
		}
		if req.Tool != "" && req.Tool != launcher.Tool {
			continue
		}
		if req.Variant != "" && req.Variant != launcherAlias(launcher.Name) && req.Variant != launcher.Name {
			continue
		}
		if req.Model != "" && req.Model != choice.Model {
			continue
		}
		return true, nil
	}
	return false, nil
}

// approvedPersonMessage resolves an approved_by reference and returns the message when a person wrote it in a room of this project;
// readable says whether the requesting agent may read its room. Anything else is refused with the reason named.
func (s *Server) approvedPersonMessage(ctx context.Context, projectID, agentID, ref string) (string, store.Message, bool, error) {
	id, err := s.Store.ResolveMessageRef(ctx, ref)
	if err != nil {
		return "", store.Message{}, false, err
	}
	message, messageProject, readable, err := s.Store.SpawnApprovalMessage(ctx, id, agentID, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.Message{}, false, fmt.Errorf("approved_by names no message in this project")
	}
	if err != nil {
		return "", store.Message{}, false, err
	}
	if message.AuthorKind != "user" {
		return "", store.Message{}, false, fmt.Errorf("approved_by is not a message written by a person")
	}
	if messageProject != projectID {
		return "", store.Message{}, false, fmt.Errorf("approved_by is a message of another project")
	}
	return id, message, readable, nil
}

// approvalWindowProblem is the refusal for an approval message that is unreadable to the agent, revoked, dated oddly or past its 24 hours
// (a standing approval has no window); empty when the message may approve.
func approvalWindowProblem(message store.Message, readable bool) error {
	if !readable {
		return fmt.Errorf("approved_by is in a room the requesting agent cannot read")
	}
	if message.ApprovalRevokedAt != "" {
		return fmt.Errorf("approved_by standing approval was revoked; ask a person for a new approval message")
	}
	created, err := time.Parse(time.RFC3339Nano, message.CreatedAt)
	now := time.Now().UTC()
	if err != nil || created.After(now) {
		return fmt.Errorf("approved_by has an invalid or future date; ask a person for a new approval message")
	}
	if message.ApprovalScope != "standing" && created.Before(now.Add(-24*time.Hour)) {
		return fmt.Errorf("approved_by expired after 24 hours; ask a person for a new approval message and use its number as approved_by; the message's author can also use “Make standing approval” on it so it does not expire")
	}
	return nil
}

// validatedApprovalMessage resolves an approved_by reference and returns the
// message id when it names a message a person wrote in a room of this
// project. Anything else is refused with the reason named.
func (s *Server) validatedApprovalMessage(ctx context.Context, projectID, agentID, ref string, req agentSpawnRequest, outOfPool bool) (string, error) {
	id, message, readable, err := s.approvedPersonMessage(ctx, projectID, agentID, ref)
	if err != nil {
		return "", err
	}
	if !outOfPool {
		return id, nil
	}
	if err := approvalWindowProblem(message, readable); err != nil {
		return "", err
	}
	if req.Model == "" {
		return "", fmt.Errorf("approved_by requires an explicit requested model")
	}
	labels, err := s.Store.SpawnModelLabels(ctx, req.Tool, req.Variant, req.Model)
	if err != nil {
		return "", err
	}
	if mismatch := modelApprovalMarkerMismatch(message.Body, req, labels, message.ApprovalScope == "standing"); mismatch != "" {
		refusal := &approvalRefusal{text: "approved_by " + mismatch}
		if strings.HasSuffix(mismatch, standingScopeMismatch) {
			// The suggested marker keeps the standing value the message used.
			refusal.standing = approvalMarkerStanding(message.Body)
			if message.ApprovalScope != "standing" {
				refusal.text += "; the message is not a standing approval, its author can use “Make standing approval” on it, or drop standing=true"
			}
		}
		return "", refusal
	}
	return id, nil
}

// standingScopeMismatch ends the refusal for a marker whose standing value
// differs from the message's scope.
const standingScopeMismatch = "standing value differs from the message scope"

// approvalRefusal is a marker refusal that also tells the caller which
// standing value the suggested marker keeps.
type approvalRefusal struct{ text, standing string }

func (e *approvalRefusal) Error() string { return e.text }

// approvalMarkerStanding is the standing value of the first marker line that has one.
func approvalMarkerStanding(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if fields, marker, problem := parseModelApprovalLine(stripLeadingMentions(line)); marker && problem == "" && fields["standing"] != "" {
			return strings.ToLower(fields["standing"])
		}
	}
	return ""
}

// hasModelApprovalMarker says whether any line of the body is a well-formed
// approve-model marker line, by the same parser the spawn gate reads. The
// message view exposes it as a boolean, so the web shows the standing button
// without re-parsing the body.
func hasModelApprovalMarker(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if _, marker, problem := parseModelApprovalLine(stripLeadingMentions(line)); marker && problem == "" {
			return true
		}
	}
	return false
}

// approvalRuleText gives the caller a line to quote to the person; standing
// adds that value to the marker when it is not empty.
func approvalRuleText(req agentSpawnRequest, standing string) string {
	words := []string{"approve-model"}
	if req.Tool != "" {
		words = append(words, "tool="+markerValue(req.Tool))
	}
	if req.Variant != "" {
		words = append(words, "variant="+markerValue(req.Variant))
	}
	if req.Model != "" {
		words = append(words, "model="+markerValue(req.Model))
	}
	if standing != "" {
		words = append(words, "standing="+standing)
	}
	return "ask a person to put this approval marker on its own line, with no prose, quote, backtick or list bullet before it (a fenced code block is fine; exact values, case-insensitive; model id or label; docker aliases harness-docker): '" + strings.Join(words, " ") + "'"
}

func markerValue(value string) string {
	if strings.ContainsAny(value, " \t\"") {
		return strconv.Quote(value)
	}
	return value
}

// modelApprovalMarkerMismatch evaluates whole lines; fields from separate
// markers never combine to form an approval.
func modelApprovalMarkerMismatch(body string, req agentSpawnRequest, labels []string, standing bool) string {
	first := "has no approve-model marker line"
	for _, line := range strings.Split(body, "\n") {
		fields, marker, problem := parseModelApprovalLine(stripLeadingMentions(line))
		if !marker {
			continue
		}
		if problem == "" {
			problem = compareModelApprovalFields(fields, req, labels, standing)
		}
		if problem == "" {
			return ""
		}
		first = "marker " + problem
	}
	return first
}

// stripLeadingMentions drops the whitespace and the @mention tokens a reply
// puts before its text, so a marker answering someone still has its own line.
// Any other word before the marker stays and keeps the line from matching.
func stripLeadingMentions(line string) string {
	line = strings.TrimSpace(line)
	for strings.HasPrefix(line, "@") {
		end := strings.IndexAny(line, " \t")
		if end < 0 {
			return ""
		}
		line = strings.TrimSpace(line[end:])
	}
	return line
}

func parseModelApprovalLine(line string) (map[string]string, bool, string) {
	return parseApprovalLine(line, "approve-model", "tool", "variant", "model", "standing")
}

// parseApprovalLine reads one marker line: the prefix word, then key=value fields (values may be quoted), the keys limited to those given.
func parseApprovalLine(line, prefix string, keys ...string) (map[string]string, bool, string) {
	if len(line) < len(prefix) || !strings.EqualFold(line[:len(prefix)], prefix) {
		return nil, false, ""
	}
	rest := line[len(prefix):]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return nil, false, ""
	}
	fields := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; rest = strings.TrimSpace(rest) {
		eq := strings.IndexByte(rest, '=')
		if eq < 1 || strings.ContainsAny(rest[:eq], " \t") {
			return nil, true, "must use key=value fields"
		}
		key := strings.ToLower(rest[:eq])
		if !slices.Contains(keys, key) {
			return nil, true, "has an unknown key " + key
		}
		if _, exists := fields[key]; exists {
			return nil, true, "repeats key " + key
		}
		rest = rest[eq+1:]
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, true, "has an invalid quoted " + key
			}
			value, err = strconv.Unquote(quoted)
			if err != nil {
				return nil, true, "has an invalid quoted " + key
			}
			rest = rest[len(quoted):]
		} else {
			end := strings.IndexAny(rest, " \t")
			if end < 0 {
				end = len(rest)
			}
			value, rest = rest[:end], rest[end:]
		}
		if value == "" {
			return nil, true, "has an empty " + key
		}
		fields[key] = value
	}
	return fields, true, ""
}

func compareModelApprovalFields(fields map[string]string, req agentSpawnRequest, labels []string, standing bool) string {
	for _, item := range [][2]string{{"tool", req.Tool}, {"variant", req.Variant}, {"model", req.Model}} {
		key, want := item[0], item[1]
		if want == "" {
			continue
		}
		got := fields[key]
		if got == "" {
			return "is missing " + key
		}
		match := strings.EqualFold(got, want)
		if key == "variant" {
			match = strings.EqualFold(launcherAlias(strings.ToLower(got)), launcherAlias(strings.ToLower(want)))
		}
		if key == "model" {
			for _, label := range labels {
				match = match || strings.EqualFold(got, label)
			}
		}
		if !match {
			return "has a different " + key
		}
	}
	if value := fields["standing"]; value != "" {
		if !strings.EqualFold(value, "true") && !strings.EqualFold(value, "false") {
			return "has invalid standing value"
		}
		if strings.EqualFold(value, "true") != standing {
			return standingScopeMismatch
		}
	}
	return ""
}
