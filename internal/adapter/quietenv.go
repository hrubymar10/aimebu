package adapter

import "github.com/hrubymar10/aimebu/v2/internal/appconfig"

// QuietEnv adds the supervisor's current test-lock schedule to a newly
// launched process. The supervisor resolves the schedule with the one
// resolver (internal/appconfig): its own environment wins, then the config
// file. A Docker launcher receives the values and forwards their names into
// the container with its existing forwarding list.
func QuietEnv(env []string, docker bool) []string {
	var names []string
	for _, name := range []string{"AIMEBU_TEST_LOCK_QUIET", "AIMEBU_TEST_LOCK_QUIET_TZ"} {
		if value, ok := appconfig.LookupSet(name); ok {
			env = append(env, name+"="+value)
			names = append(names, name)
		}
	}
	if docker {
		env = AppendForwardEnv(env, names...)
	}
	return env
}
