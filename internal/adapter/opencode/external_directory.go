package opencode

import (
	"path/filepath"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// externalDirectoryPermission is the normal turn's external_directory rule map. OpenCode checks an external path outside the turn's working
// directory against a permission of "<directory>/*"; its glob * crosses path separators, so one rule per readable root covers the root's
// descendants at any depth. Every unlisted external path stays denied: a permission ask has no one to answer it in a turn.
//
// The encoder writes a Go map's keys sorted, "*" before every absolute path, and OpenCode takes the last matching rule, so the allow
// entries override the catch-all deny. OpenCode appends its own tool-output allow after the user's rules, which keeps tool output usable.
func externalDirectoryPermission(spec adapter.TurnSpec, docker bool, visibleRuntime string) map[string]string {
	rules := map[string]string{"*": "deny"}
	for _, root := range readableRoots(spec, docker, visibleRuntime) {
		rules[filepath.ToSlash(filepath.Join(root, "*"))] = "allow"
	}
	return rules
}

func readableRoots(spec adapter.TurnSpec, docker bool, visibleRuntime string) []string {
	var roots []string
	seen := map[string]struct{}{}
	add := func(root string) {
		if root == "" {
			return
		}
		root = filepath.Clean(root)
		if !filepath.IsAbs(root) {
			return
		}
		if _, ok := seen[root]; ok {
			return
		}
		seen[root] = struct{}{}
		roots = append(roots, root)
	}
	addHost := func(candidate string) {
		if candidate == "" {
			return
		}
		spellings := []string{candidate}
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil && filepath.Clean(resolved) != candidate {
			spellings = append(spellings, filepath.Clean(resolved))
		}
		if !docker {
			for _, root := range spellings {
				add(root)
			}
			return
		}
		translated := false
		for _, root := range spellings {
			if visible, ok := visibleRoot(spec.LauncherPathMaps, root); ok {
				add(visible)
				translated = true
			}
		}
		if !translated {
			// A container launcher mounts a root at the same path when no map moves it.
			add(candidate)
		}
	}
	if docker && spec.VisibleCheckoutPath != "" {
		add(spec.VisibleCheckoutPath)
	} else {
		addHost(spec.CheckoutPath)
	}
	if docker {
		for _, root := range spec.LauncherReadableRoots {
			addHost(root)
		}
	}
	if visibleRuntime != "" {
		if docker {
			add(visibleRuntime)
		} else {
			addHost(visibleRuntime)
		}
	}
	return roots
}

func visibleRoot(maps []adapter.LauncherPathMap, root string) (string, bool) {
	var best string
	var translated string
	for _, mapping := range maps {
		host := filepath.Clean(mapping.Host)
		if mapping.Host == "" || mapping.Visible == "" {
			continue
		}
		rel, err := filepath.Rel(host, root)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if len(host) > len(best) {
			best = host
			translated = filepath.Join(mapping.Visible, rel)
		}
	}
	if best == "" {
		return "", false
	}
	return filepath.Clean(translated), true
}
