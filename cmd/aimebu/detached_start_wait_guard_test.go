package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A test that starts a detached server through `server start` waits for it for as long as daemonStartLimit says. The production 30 s
// is what an unloaded machine needs many times over, but under the whole race suite a start has taken about 40 s and a loaded runner
// more (rc.8 CI), so every such test waits generously through waitGenerouslyForADetachedStart. One that keeps the production limit
// passes on a fast machine and fails a healthy server on a slow one, which is exactly how two tests came to flake in rc.8 CI; the
// guard keeps the next one from being written. A test that deliberately exercises the limit itself (or whose start is refused before a
// process is ever spawned, so nothing waits) is named in the allowlist with its reason.

// startWaitAllowlist names test functions that start a detached server without waiting generously, with the reason each is safe.
var startWaitAllowlist = map[string]string{
	"daemon_test.go:runServerStart":                                        "the wrapper around runServerAction(\"start\"); every caller of the wrapper is checked instead",
	"daemon_test.go:TestServerDaemonStartReportsAServerThatCannotStart":    "the child dies at once on a taken port, so start returns at its first exit check and never waits out the limit",
	"daemon_test.go:TestServerDaemonRefusesWhatForegroundShouldDo":         "every start it makes is refused before a process is ever spawned (a broken configuration, a running server), so nothing waits",
	"daemon_test.go:TestServerDaemonSeesAForegroundServerAndLeavesItAlone": "the start is refused (already running) before a process is ever spawned, so nothing waits",
	"daemon_test.go:TestServerStartIsNotFooledByAnotherServiceOnThePort":   "the child dies at once on a taken port, so start returns at its first exit check and never waits out the limit",
	"daemon_test.go:TestServerStartFailsWithoutProofThatTheServerIsUp":     "the test sets daemonStartLimit to one second itself: the ceiling it exercises is its subject",
}

// TestEveryDetachedServerStartWaitsGenerously parses the package's test files and fails when a test function starts a detached server
// (`runServerStart`, or `runServerAction("start")`) without calling waitGenerouslyForADetachedStart in the same function.
func TestEveryDetachedServerStartWaitsGenerously(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, "_test.go") {
			files = append(files, name)
		}
	}
	if len(files) == 0 {
		t.Fatal("no test files found next to the guard")
	}
	for _, file := range files {
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			starts := detachedStartCalls(function.Body)
			if len(starts) == 0 || callsWaitGenerously(function.Body) {
				continue
			}
			name := file + ":" + function.Name.Name
			_, allowed := startWaitAllowlist[name]
			if !allowed {
				t.Errorf("%s starts a detached server (%s) without waitGenerouslyForADetachedStart; add the wait, or an allowlist entry with the reason it waits for nothing",
					name, strings.Join(starts, ", "))
			}
		}
	}
}

// detachedStartCalls names the ways a function starts a detached server: a call of runServerStart, or of runServerAction with "start".
func detachedStartCalls(body *ast.BlockStmt) []string {
	var found []string
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch callee := call.Fun.(type) {
		case *ast.Ident:
			switch callee.Name {
			case "runServerStart":
				found = append(found, "runServerStart")
			case "runServerAction":
				if action, ok := startActionArg(call); ok {
					found = append(found, action)
				}
			}
		case *ast.SelectorExpr:
			if callee.Sel.Name != "runServerAction" {
				return true
			}
			if action, ok := startActionArg(call); ok {
				found = append(found, action)
			}
		}
		return true
	})
	return found
}

// startActionArg names the action of a runServerAction call when it is the literal "start".
func startActionArg(call *ast.CallExpr) (string, bool) {
	if len(call.Args) == 0 {
		return "", false
	}
	action, ok := call.Args[0].(*ast.BasicLit)
	if !ok || action.Kind != token.STRING || strings.Trim(action.Value, "`\"") != "start" {
		return "", false
	}
	return `runServerAction("start")`, true
}

// callsWaitGenerously says whether the body calls waitGenerouslyForADetachedStart (directly; a helper of the test is not looked through,
// so a test that factors its start out carries the wait in the helper, which the guard sees on its own).
func callsWaitGenerously(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if callee, ok := call.Fun.(*ast.Ident); ok && callee.Name == "waitGenerouslyForADetachedStart" {
				found = true
			}
		}
		return true
	})
	return found
}

// The allowlist names real functions that still start a detached server without the wait: a stale entry (a function that is gone, one
// that waits generously now, or one that never started a server) is dead weight that reads as permission, so it is refused too.
func TestStartWaitAllowlistNamesRealFunctions(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	unwaited := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			if starts := detachedStartCalls(function.Body); len(starts) > 0 && !callsWaitGenerously(function.Body) {
				unwaited[name+":"+function.Name.Name] = true
			}
		}
	}
	for name := range startWaitAllowlist {
		if !unwaited[name] {
			t.Errorf("startWaitAllowlist names %s, which is not a test function that starts a detached server without the wait", name)
		}
	}
}
