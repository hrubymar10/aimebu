package adapter

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/secretpattern"
)

// CommandEnvNamesGo are the Go toolchain variable names the native command environment carried before they moved into the per-project
// "Environment passed to commands" setting: migration 179 seeds every existing project's setting with them, so no project's jobs lose them,
// while a new project starts with an empty list and names only what its owner chooses.
var CommandEnvNamesGo = []string{"GOPATH", "GOCACHE", "GOMODCACHE", "GOFLAGS", "GOTOOLCHAIN", "GOPROXY", "GOPRIVATE", "GONOSUMDB", "GONOPROXY"}

// CommandEnvNamesText joins a name list the way the setting stores it and the project-settings route takes it.
func CommandEnvNamesText(names []string) string {
	return strings.Join(names, ",")
}

const (
	// commandEnvNameMax bounds one name, commandEnvNamesMax the count of names and commandEnvNamesBytesMax the whole setting's text: a
	// project list is a handful of toolchain and build settings, not a second environment.
	commandEnvNameMax       = 128
	commandEnvNamesMax      = 64
	commandEnvNamesBytesMax = 8 << 10
)

// commandEnvNameRe is the shape of an environment variable name: letters, digits and underscores, not starting with a digit. Anything else
// (a name with a shell metacharacter, a `=` or a leading dash) can neither name a variable nor be matched in os.Environ safely.
var commandEnvNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CommandEnvNameError says why a project's "Environment passed to commands" text was refused: the setting's route and store setter turn it
// into a 400 that names the problem.
type CommandEnvNameError struct {
	Name    string
	Message string
}

func (e *CommandEnvNameError) Error() string { return e.Message }

// ParseCommandEnvNames validates and splits the text of the project setting "Environment passed to commands": a comma-separated list of
// variable names (trimmed; empty entries are allowed between commas), each a plain identifier, no duplicates, at most 64 names of at most
// 128 characters, the whole text at most 8 KiB. A name that says it holds a secret (secretpattern.SecretName, the same rule the
// supervisor's AIMEBU_COMMAND_ENV_PASS applies) is refused: the owner's provider keys and credentials stay out of the agents' jobs.
func ParseCommandEnvNames(text string) ([]string, error) {
	if len(text) > commandEnvNamesBytesMax {
		return nil, &CommandEnvNameError{Message: fmt.Sprintf("the list is at most %d KiB", commandEnvNamesBytesMax>>10)}
	}
	var names []string
	seen := map[string]bool{}
	for _, raw := range strings.Split(text, ",") {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if len(name) > commandEnvNameMax {
			return nil, &CommandEnvNameError{Name: name[:32] + "…", Message: fmt.Sprintf("%q is longer than %d characters", name[:32]+"…", commandEnvNameMax)}
		}
		if !commandEnvNameRe.MatchString(name) {
			return nil, &CommandEnvNameError{Name: name, Message: fmt.Sprintf("%q is not a variable name (letters, digits and underscores, not starting with a digit)", name)}
		}
		if secretpattern.SecretName(name) {
			return nil, &CommandEnvNameError{Name: name, Message: fmt.Sprintf("%s: its name says it holds a secret (%s), so it is never passed to commands", name, strings.Join(secretpattern.SecretNamePatterns(), ", "))}
		}
		if seen[name] {
			return nil, &CommandEnvNameError{Name: name, Message: fmt.Sprintf("%q is listed twice", name)}
		}
		seen[name] = true
		names = append(names, name)
		if len(names) > commandEnvNamesMax {
			return nil, &CommandEnvNameError{Message: fmt.Sprintf("the list holds at most %d names", commandEnvNamesMax)}
		}
	}
	return names, nil
}
