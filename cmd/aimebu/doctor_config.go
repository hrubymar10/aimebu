package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

// ps prints a start time (lstart) in the local zone; supervisor_tree.go's
// startLayout parses the same string.
const doctorStartLayout = "Mon Jan _2 15:04:05 2006"

// checkConfigFile reports the state of <config root>/config.toml: absent is
// fine (the environment and the defaults apply), present must parse, and the
// summary says how many settings each source decides. The per-setting detail
// lives in `aimebu help env` and the Settings page; the doctor keeps to one
// line per finding.
func checkConfigFile() doctorCheck {
	const name = "config file"
	path, err := appconfig.Path()
	if err != nil {
		return doctorCheck{name, statusFail, err.Error(), "", ""}
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return doctorCheck{name, statusOK, "no config file; the environment and the defaults apply (aimebu config init writes one)", "", ""}
	}
	if err != nil {
		return doctorCheck{name, statusFail, fmt.Sprintf("%s: %v", path, err), "", ""}
	}
	if err := appconfig.Load(); err != nil {
		return doctorCheck{name, statusFail, err.Error(), "Fix the file, or move it away and run `aimebu config init` for a clean start.", ""}
	}
	file, env := 0, 0
	var fileKeys []string
	for _, s := range appconfig.Registry() {
		switch appconfig.SourceOf(s.Env) {
		case appconfig.SourceFile:
			file++
			fileKeys = append(fileKeys, "["+s.Table+"] "+s.Key)
		case appconfig.SourceEnv:
			env++
		}
	}
	sort.Strings(fileKeys)
	summary := fmt.Sprintf("%s (mode %o): %d setting(s) from the file, %d from the environment, the rest at their defaults",
		path, info.Mode().Perm(), file, env)
	if len(fileKeys) > 0 {
		summary += ": " + strings.Join(fileKeys, ", ")
	}
	return doctorCheck{name, statusOK, summary, "", ""}
}

// checkSupervisorConfigCurrency warns when a running supervisor started
// before the config file was last written: a detached supervisor reads the
// file once at its start, so one that predates the latest save (or the
// file's very creation, on a supervisor old enough to predate the feature)
// keeps the previous values until it is restarted.
func checkSupervisorConfigCurrency(config serverConfig) (doctorCheck, bool) {
	const name = "supervisor config currency"
	path := filepath.Join(config.root, "config.toml")
	info, err := os.Stat(path)
	if err != nil {
		return doctorCheck{}, false
	}
	held, err := heldSupervisors(config.root)
	if err != nil || len(held) == 0 {
		return doctorCheck{}, false
	}
	var stale []string
	for _, v := range held {
		startText := supervisor.ProcessStart(v.pid)
		if startText == "" {
			continue
		}
		start, err := time.Parse(doctorStartLayout, startText)
		if err != nil {
			continue
		}
		if start.Before(info.ModTime()) {
			stale = append(stale, fmt.Sprintf("pid %d (started %s)", v.pid, start.Format("2006-01-02 15:04")))
		}
	}
	if len(stale) == 0 {
		return doctorCheck{name, statusOK, "every running supervisor started after config.toml was last written", "", ""}, true
	}
	return doctorCheck{name, statusWarn,
		fmt.Sprintf("config.toml was written after %s started; the file's values apply only after a supervisor restart (aimebu supervisor restart)",
			strings.Join(stale, ", ")), "", ""}, true
}
