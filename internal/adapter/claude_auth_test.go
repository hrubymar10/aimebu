package adapter

import "testing"

func TestClaudeAuthRejectedMatchesBothRevokeTexts(t *testing.T) {
	t.Parallel()
	revoked := "Failed to authenticate: OAuth token revoked. Log in again."
	expired := "Failed to authenticate: OAuth access token has expired. Please log in again."
	for _, text := range []string{revoked, expired} {
		if !ClaudeAuthRejected(text) {
			t.Fatalf("%q must classify", text)
		}
		if !ClaudeAuthRejected("some prefix " + text + " some suffix") {
			t.Fatalf("the sentence inside other evidence must classify: %q", text)
		}
	}
	for _, text := range []string{
		"",
		"Overloaded: try again later",
		"Failed to run the tool: permission denied",
		"the OAuth flow needs a browser",
		"token revoked for the MCP server only",
	} {
		if ClaudeAuthRejected(text) {
			t.Fatalf("%q must not classify", text)
		}
	}
}
