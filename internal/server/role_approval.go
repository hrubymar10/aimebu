package server

import (
	"context"
	"fmt"
	"strings"
)

// The role-approval gate: a role that is disabled for the project (today the reviewer roles, with reviewer agents off) may still be spawned
// by an agent that carries approved_by, the message of a person in the same project with a line of its own, `approve-role role=<role_key>`
// (leading @mentions on the line are ignored, as for approve-model). The marker names the role it opens, and the message's own scope
// decides how long: 24 hours, or until revoked for a standing approval. A person's own spawn is never gated by it; a person turns the setting on.

// roleApprovalRuleText gives the caller the line to quote to the person.
func roleApprovalRuleText(roleKey, standing string) string {
	words := []string{"approve-role", "role=" + markerValue(roleKey)}
	if standing != "" {
		words = append(words, "standing="+standing)
	}
	return "ask a person to put this approval marker on its own line, with no prose, quote, backtick or list bullet before it (a fenced code block is fine; the role key is compared case-insensitively), then cite their message (its number #N or id) as approved_by: '" + strings.Join(words, " ") + "'"
}

// roleApprovalDisabledText is the 409 reviewer_agents_disabled text an agent's spawn gets for a disabled role.
func roleApprovalDisabledText(roleKey string) string {
	return "Reviewer agents are disabled for this project; a person can turn them on in the project settings, or approve this one spawn: " + roleApprovalRuleText(roleKey, "")
}

// validatedRoleApproval returns the approving message's id when approved_by names a message a person wrote in a room of this project that the
// agent may read, still in its window, with a marker line that approves exactly this role.
func (s *Server) validatedRoleApproval(ctx context.Context, projectID, agentID, ref, roleKey string) (string, error) {
	id, message, readable, err := s.approvedPersonMessage(ctx, projectID, agentID, ref)
	if err != nil {
		return "", err
	}
	if err := approvalWindowProblem(message, readable); err != nil {
		return "", err
	}
	if mismatch := roleApprovalMarkerMismatch(message.Body, roleKey, message.ApprovalScope == "standing"); mismatch != "" {
		return "", &approvalRefusal{text: "approved_by " + mismatch, standing: roleMarkerStanding(message.Body, roleKey)}
	}
	return id, nil
}

// roleMarkerStanding is the standing value of the first marker line for this role that has one, so the suggested marker keeps it.
func roleMarkerStanding(body, roleKey string) string {
	for _, line := range strings.Split(body, "\n") {
		if fields, marker, problem := parseApprovalLine(stripLeadingMentions(line), "approve-role", "role", "standing"); marker && problem == "" &&
			strings.EqualFold(fields["role"], roleKey) && fields["standing"] != "" {
			return strings.ToLower(fields["standing"])
		}
	}
	return ""
}

// roleApprovalMarkerMismatch evaluates whole lines: one line must match in full, and free text never approves a role.
func roleApprovalMarkerMismatch(body, roleKey string, standing bool) string {
	first := "has no approve-role marker line"
	for _, line := range strings.Split(body, "\n") {
		fields, marker, problem := parseApprovalLine(stripLeadingMentions(line), "approve-role", "role", "standing")
		if !marker {
			continue
		}
		if problem == "" {
			problem = compareRoleApprovalFields(fields, roleKey, standing)
		}
		if problem == "" {
			return ""
		}
		first = "marker " + problem
	}
	return first
}

func compareRoleApprovalFields(fields map[string]string, roleKey string, standing bool) string {
	got := fields["role"]
	if got == "" {
		return "is missing role"
	}
	if !strings.EqualFold(got, roleKey) {
		return fmt.Sprintf("approves role %s, not %s", got, roleKey)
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
