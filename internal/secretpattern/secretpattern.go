// Package secretpattern is the one list of the token shapes aimebu redacts from text it stores or sends: aimebu's own credentials and those
// of the providers and hosts an agent's output may quote. internal/adapter (RedactSecrets) and internal/telemetry (Scrubber.Text) both build
// their patterns from it, so a prefix added here is covered in both. It imports nothing of aimebu, so either can depend on it.
package secretpattern

import (
	"regexp"
	"strconv"
	"strings"
)

// family is one token shape: a literal or bracketed prefix, the characters that follow it, and how many of them make it a token (fewer is an
// identifier that merely starts alike, such as setup_done).
type family struct {
	prefix, chars string
	min           int
	// exact says the run is exactly min long (an AWS access key id), not min or more.
	exact bool
}

const wordish = `A-Za-z0-9_-`

var families = []family{
	{`aak_`, wordish, 8, false},              // agent key
	{`amk_`, wordish, 8, false},              // machine key
	{`as_`, wordish, 16, false},              // session token
	{`amp_`, wordish, 16, false},             // machine pairing token
	{`aui_`, wordish, 16, false},             // invitation token
	{`setup_`, wordish, 16, false},           // first-run setup token
	{`csrf_`, wordish, 16, false},            // CSRF token
	{`sk-`, wordish, 16, false},              // provider API keys (sk-ant-..., sk-proj-...)
	{`gh[pousr]_`, `A-Za-z0-9`, 20, false},   // GitHub tokens
	{`github_pat_`, `A-Za-z0-9_`, 20, false}, // GitHub fine-grained tokens
	{`xox[abprs]-`, `A-Za-z0-9-`, 10, false}, // Slack tokens
	{`AKIA`, `0-9A-Z`, 16, true},             // AWS access key ids
}

// Alternation is a regular expression (no capture group) that matches any of the families. minOverride, when it is above zero, replaces
// every family's minimum run that is longer than it: a caller that wants the shortest runs caught (an error text sent to a service) passes
// a small one, the default (0) keeps each family's own.
func Alternation(minOverride int) string {
	parts := make([]string, 0, len(families))
	for _, f := range families {
		min := f.min
		if !f.exact && minOverride > 0 && minOverride < min {
			min = minOverride
		}
		quantifier := "{" + strconv.Itoa(min) + ",}"
		if f.exact {
			quantifier = "{" + strconv.Itoa(min) + "}"
		}
		parts = append(parts, f.prefix+"["+f.chars+"]"+quantifier)
	}
	return strings.Join(parts, "|")
}

// Prefixes lists, in lower case, every literal prefix the families match (gh[pousr]_ becomes ghp_, gho_, ...), so a caller can skip the
// regular expression for text that holds none of them. It is built from the families, so a prefix added there is listed here.
func Prefixes() []string {
	var out []string
	for _, f := range families {
		out = append(out, expandPrefix(strings.ToLower(f.prefix))...)
	}
	return out
}

// expandPrefix turns one bracketed class in a prefix into one literal prefix per member.
func expandPrefix(prefix string) []string {
	open := strings.IndexByte(prefix, '[')
	if open < 0 {
		return []string{prefix}
	}
	close := strings.IndexByte(prefix[open:], ']') + open
	var out []string
	for _, c := range prefix[open+1 : close] {
		out = append(out, expandPrefix(prefix[:open]+string(c)+prefix[close+1:])...)
	}
	return out
}

// nameRule is one way a variable's name says it holds a secret: the regular expression and how it reads in help text.
type nameRule struct{ re, label string }

var nameRules = []nameRule{
	{`_key`, "*_KEY*"},
	{`key_`, "*KEY_*"},
	{`^key$`, "KEY"},
	{`secret`, "*SECRET*"},
	{`token`, "*TOKEN*"},
	{`passw(?:or)?d`, "*PASSWORD*, *PASSWD*"},
	{`credential`, "*CREDENTIAL*"},
}

var secretName = func() *regexp.Regexp {
	parts := make([]string, len(nameRules))
	for i, r := range nameRules {
		parts[i] = r.re
	}
	return regexp.MustCompile(`(?i)(?:` + strings.Join(parts, "|") + `)`)
}()

// SecretNamePatterns reads the rules SecretName applies as help text (*_KEY*, *SECRET*, ...), built from the same list, so the help cannot
// drift from what is refused.
func SecretNamePatterns() []string {
	out := make([]string, len(nameRules))
	for i, r := range nameRules {
		out[i] = r.label
	}
	return out
}

// SecretName says whether an environment variable's name says it holds a secret (contains _KEY or KEY_, is KEY, or contains SECRET, TOKEN,
// PASSWORD, PASSWD or CREDENTIAL). A caller that lets an operator name variables to pass on refuses such a name.
func SecretName(name string) bool { return secretName.MatchString(name) }
