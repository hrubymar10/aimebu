package adapter

import "strings"

// claudeAuthRejectedTexts are the stable words of the error result Claude Code
// ends a turn with when the login it runs under is no longer accepted: the
// access token was revoked at a rotation (the server's own token refresh makes
// the provider revoke the old one), or it expired and no newer one reached the
// credentials file the process reads. The observed revoked sentence is
// "Failed to authenticate: OAuth token revoked. Log in again."; the expired
// wording names the expired access token. They are matched as substrings, the
// way ContextOverflow matches its harness sentences, so a paraphrase in a
// result that means something else does not classify.
var claudeAuthRejectedTexts = []string{
	"Failed to authenticate",
	"OAuth token revoked",
	"OAuth access token has expired",
}

// ClaudeAuthRejected says whether a turn's error evidence (its error result,
// its error summary or its stderr) reports that Claude rejected the login the
// turn ran under. Such a turn is not a defect of the work: the supervisor
// re-delivers it once when a newer login reached the credentials file, and the
// server raises a credential_alert when none did within the wait.
func ClaudeAuthRejected(texts ...string) bool {
	for _, text := range texts {
		for _, want := range claudeAuthRejectedTexts {
			if strings.Contains(text, want) {
				return true
			}
		}
	}
	return false
}
