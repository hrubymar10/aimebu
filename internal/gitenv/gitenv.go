// Package gitenv names the two fixed lists of Git environment variables that are cleared before running git.
package gitenv

import "strings"

// LocalVars is the full fixed list `git rev-parse --local-env-vars` names (15 variables). Beyond the repository pointers, it includes
// GIT_CONFIG_COUNT and GIT_CONFIG_PARAMETERS, which carry caller git configuration such as the checkout and held-branch guard hooks or
// safe.directory. Use WithoutLocal only where the caller's git guard is deliberately dropped: testenv.Isolate/Check, which remove the guard
// environment itself, and internal/eval/task's seed cleanEnv.
var LocalVars = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_COUNT",
	"GIT_OBJECT_DIRECTORY",
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE",
	"GIT_INDEX_FILE",
	"GIT_NO_REPLACE_OBJECTS",
	"GIT_REPLACE_REF_BASE",
	"GIT_PREFIX",
	"GIT_SHALLOW_FILE",
	"GIT_COMMON_DIR",
}

// RepositoryVars is the 13 variables from LocalVars that can point git at another repository, working tree, index, object directory or config
// file. It leaves out GIT_CONFIG_COUNT and GIT_CONFIG_PARAMETERS: those carry caller git config, including the guard hook that protects held/*
// branches and the main checkout, and settings such as safe.directory, so test entry points and product code outside testenv must keep them.
var RepositoryVars = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_CONFIG",
	"GIT_OBJECT_DIRECTORY",
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE",
	"GIT_INDEX_FILE",
	"GIT_NO_REPLACE_OBJECTS",
	"GIT_REPLACE_REF_BASE",
	"GIT_PREFIX",
	"GIT_SHALLOW_FILE",
	"GIT_COMMON_DIR",
}

// WithoutLocal returns env without all LocalVars entries, in the same order as the rest.
func WithoutLocal(env []string) []string {
	return without(env, LocalVars)
}

// WithoutRepository returns env without RepositoryVars entries, keeping caller git configuration (GIT_CONFIG_COUNT, GIT_CONFIG_PARAMETERS and
// their KEY/VALUE entries), in the same order as the rest.
func WithoutRepository(env []string) []string {
	return without(env, RepositoryVars)
}

func without(env []string, list []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if localName(name, list) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func localName(name string, list []string) bool {
	for _, local := range list {
		if name == local {
			return true
		}
	}
	return false
}
