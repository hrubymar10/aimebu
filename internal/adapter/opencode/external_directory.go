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
	mainRoots := projectMainRoots(spec, docker)
	samePath := func(a, b string) bool {
		left, right := filepath.Clean(a), filepath.Clean(b)
		if left == right {
			return true
		}
		leftResolved, leftErr := filepath.EvalSymlinks(left)
		rightResolved, rightErr := filepath.EvalSymlinks(right)
		switch {
		case leftErr == nil && rightErr == nil:
			return filepath.Clean(leftResolved) == filepath.Clean(rightResolved)
		case leftErr == nil:
			return filepath.Clean(leftResolved) == right
		case rightErr == nil:
			return left == filepath.Clean(rightResolved)
		default:
			return false
		}
	}
	isMainCheckout := func(root string) bool {
		if spec.AgentIsLead {
			return false
		}
		for _, main := range mainRoots {
			if samePath(root, main) {
				return true
			}
		}
		return false
	}
	add := func(root string) {
		if root == "" {
			return
		}
		root = filepath.Clean(root)
		if !filepath.IsAbs(root) {
			return
		}
		if isMainCheckout(root) {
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
		// The visible path names the same host checkout; a non-lead never opens the project's main checkout even when its
		// checkout is that folder, so skip both spellings together.
		if spec.AgentIsLead || spec.MainCheckoutPath == "" || !samePath(spec.CheckoutPath, spec.MainCheckoutPath) {
			add(spec.VisibleCheckoutPath)
		}
	} else {
		addHost(spec.CheckoutPath)
	}
	// Every room worktree the agent belongs to on its machine is readable and writable for the turn, along with the current
	// checkout. The server rebuilds this list on every delivery; OpenCode has no warm process, so each turn writes a fresh
	// inline config and the rule map never goes stale.
	for _, root := range spec.JoinedRoomWorktrees {
		addHost(root)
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

// projectMainRoots lists the host and (container-visible) spellings of the project's main checkout that a non-lead must never be
// allowed: the configured path, its symlink-resolved spelling when it exists, and each docker translation through the launcher's
// path map. Empty when the server sent none (an older server), which keeps the older behavior.
func projectMainRoots(spec adapter.TurnSpec, docker bool) []string {
	if spec.MainCheckoutPath == "" {
		return nil
	}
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
	spellings := []string{spec.MainCheckoutPath}
	if resolved, err := filepath.EvalSymlinks(spec.MainCheckoutPath); err == nil && filepath.Clean(resolved) != filepath.Clean(spec.MainCheckoutPath) {
		spellings = append(spellings, filepath.Clean(resolved))
	}
	for _, spelling := range spellings {
		add(spelling)
		if docker {
			if visible, ok := visibleRoot(spec.LauncherPathMaps, spelling); ok {
				add(visible)
			}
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
