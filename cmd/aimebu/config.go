package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
)

// configCommand implements `aimebu config init`: it writes a commented
// config.toml with the current effective values and their documentation, and
// refuses to overwrite an existing file without --force.
func configCommand(args []string, stdout, stderr io.Writer) int {
	force := false
	for _, arg := range args {
		switch arg {
		case "init":
		case "--force":
			force = true
		default:
			fmt.Fprintln(stderr, "usage: aimebu config init [--force]")
			return 2
		}
	}
	if len(args) == 0 || args[0] != "init" {
		fmt.Fprintln(stderr, "usage: aimebu config init [--force]")
		return 2
	}
	path, err := appconfig.Path()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	// A malformed file is exactly what this command repairs: report the parse
	// error with its line, then refuse without --force, since overwriting
	// would silently drop whatever the person wrote. With --force the file is
	// regenerated from the environment and the defaults.
	if err := appconfig.Load(); err != nil {
		fmt.Fprintln(stderr, err)
		if !force {
			fmt.Fprintln(stderr, "pass --force to overwrite the file with the effective values")
			return 1
		}
		fmt.Fprintln(stderr, "overwriting it with the effective values")
	}
	if _, err := os.Stat(path); err == nil && !force {
		fmt.Fprintf(stderr, "%s exists; pass --force to overwrite it\n", path)
		return 1
	}
	values, overrides := appconfig.InitValues()
	body := appconfig.RenderFile(values)
	var extra strings.Builder
	for _, s := range appconfig.Registry() {
		if !overrides[s.Env] {
			continue
		}
		value := appconfig.Lookup(s.Env)
		if s.Secret {
			value = appconfig.MaskValue(value)
		}
		fmt.Fprintf(&extra, "# %s is overridden by the environment %s=%s\n", s.Table+"."+s.Key, s.Env, value)
	}
	if extra.Len() > 0 {
		body += "\n# Overridden by the environment right now; the file's value applies once the variable is gone:\n" + strings.TrimRight(extra.String(), "\n") + "\n"
	}
	if err := appconfig.WriteFile(body); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "Wrote %s; restart the server (and its supervisor) to pick the file up.\n", path)
	return 0
}

// printEnvironmentSources is `aimebu help env`: the environment table with
// each setting's current effective value and its source (env, file or
// default). Secrets are masked. It runs after appconfig.Load, so the file's
// values are in.
func printEnvironmentSources(w io.Writer) {
	printEnvironment(w)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Current values (env > file > default; secrets are masked):")
	path, err := appconfig.Path()
	if err == nil {
		fmt.Fprintf(w, "  Config file: %s\n", path)
	}
	for _, s := range appconfig.Registry() {
		source := appconfig.SourceOf(s.Env)
		value := appconfig.Lookup(s.Env)
		if s.Kind == appconfig.KindBool {
			// The table shows the effective boolean, not the raw spelling
			// the environment or the file happens to hold.
			value = appconfig.CanonicalBool(s.Env, value)
		}
		if s.Secret {
			value = appconfig.MaskValue(value)
		}
		if value == "" {
			if s.Default != "" {
				value = s.Default + " (default)"
			} else {
				value = "(unset; decided downstream)"
			}
		}
		fmt.Fprintf(w, "  %-34s %-8s %s\n", s.Env, source, value)
	}
}
