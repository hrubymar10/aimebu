package adapter

import (
	"log"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/secretpattern"
)

// CommandEnvPassVar names the supervisor's own variable that lists more names (comma separated) a native command may inherit.
const CommandEnvPassVar = "AIMEBU_COMMAND_ENV_PASS"

// commandEnvNames are the variables of this process's environment a native command (run_command) is given: what a shell needs (search path,
// home, locale, terminal, temp folder, proxies, certificate locations, the XDG settings, the SSH agent socket and the Docker client's own
// settings), and nothing else. The Go toolchain names live in the project's "Environment passed to commands" setting (the frame's
// command_env_names, migration 179 seeded them into every project that predates it); provider keys, the owner's bootstrap variables and any
// other secret in the supervisor's environment stay out of a command the agent writes.
var commandEnvNames = map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "LANG": true, "TERM": true,
	"COLORTERM": true, "TMPDIR": true, "TZ": true,
	"HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true, "https_proxy": true, "http_proxy": true, "no_proxy": true, "all_proxy": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "DOCKER_HOST": true, "DOCKER_CONTEXT": true, "DOCKER_TLS_VERIFY": true, "DOCKER_CERT_PATH": true,
	"SSH_AUTH_SOCK":          true,
	"AIMEBU_TEST_LOCK_QUIET": true, "AIMEBU_TEST_LOCK_QUIET_TZ": true,
	"XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "XDG_DATA_HOME": true, "XDG_RUNTIME_DIR": true}

// NativeCommandEnv picks the variables of environ (os.Environ's form) a native command may see: the list above, every LC_* name, the names
// projectNames (the agent's project's "Environment passed to commands" setting, carried by the command frame) adds, and the names the
// supervisor's AIMEBU_COMMAND_ENV_PASS lists. A name that says it holds a secret (secretpattern.SecretName) is refused with a warning in
// either list.
func NativeCommandEnv(environ []string, projectNames []string) []string {
	pass := map[string]bool{}
	add := func(source, extra string) {
		extra = strings.TrimSpace(extra)
		switch {
		case extra == "":
		case secretpattern.SecretName(extra):
			log.Printf("%s: %q is not passed to commands: its name says it holds a secret", source, extra)
		default:
			pass[extra] = true
		}
	}
	for _, item := range environ {
		name, value, ok := strings.Cut(item, "=")
		if !ok || name != CommandEnvPassVar {
			continue
		}
		for _, extra := range strings.Split(value, ",") {
			add(CommandEnvPassVar, extra)
		}
	}
	for _, extra := range projectNames {
		add("command_env_names", extra)
	}
	var out []string
	for _, item := range environ {
		name, _, ok := strings.Cut(item, "=")
		if ok && (commandEnvNames[name] || strings.HasPrefix(name, "LC_") || pass[name]) {
			out = append(out, item)
		}
	}
	return out
}
