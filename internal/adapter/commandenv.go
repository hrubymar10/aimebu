package adapter

import "strings"

// commandEnvNames are the variables of this process's environment a native command (run_command) is given: what a harness turn gets of it
// that a shell needs (search path, home, locale, terminal, temp folder, proxies, certificate locations and the Docker client's own
// settings), and nothing else. Provider keys, the owner's bootstrap variables and any other secret in the supervisor's environment stay out
// of a command the agent writes.
var commandEnvNames = map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "LANG": true, "LC_ALL": true,
	"LC_CTYPE": true, "TERM": true, "TMPDIR": true, "TZ": true, "HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "DOCKER_HOST": true, "DOCKER_CONTEXT": true, "DOCKER_TLS_VERIFY": true, "DOCKER_CERT_PATH": true}

// NativeCommandEnv picks the variables of environ (os.Environ's form) a native command may see.
func NativeCommandEnv(environ []string) []string {
	var out []string
	for _, item := range environ {
		name, _, ok := strings.Cut(item, "=")
		if ok && commandEnvNames[name] {
			out = append(out, item)
		}
	}
	return out
}
