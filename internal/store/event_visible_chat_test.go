package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// roomEventKinds lists, from the code itself, every event kind that is appended with a room id: the Event composite literals of the store and of the
// server (which appends through the same type) that name both a Kind given as a string literal and a RoomID. A new kind appended with a room id is
// found here without anybody editing a list, so the test below covers it the day it is written. Kinds a caller computes at run time cannot be read
// from the source; the ones the event visibility clause names itself are added by the test.
func roomEventKinds(t *testing.T) []string {
	t.Helper()
	kinds := map[string]bool{}
	for _, dir := range []string{".", "../server"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				name := ""
				switch typ := lit.Type.(type) {
				case *ast.Ident:
					name = typ.Name
				case *ast.SelectorExpr:
					name = typ.Sel.Name
				}
				if name != "Event" {
					return true
				}
				kind, hasRoom := "", false
				for _, element := range lit.Elts {
					pair, ok := element.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, _ := pair.Key.(*ast.Ident)
					if key == nil {
						continue
					}
					switch key.Name {
					case "Kind":
						if value, ok := pair.Value.(*ast.BasicLit); ok && value.Kind == token.STRING {
							kind, _ = strconv.Unquote(value.Value)
						}
					case "RoomID":
						hasRoom = true
					}
				}
				if kind != "" && hasRoom {
					kinds[kind] = true
				}
				return true
			})
		}
	}
	out := make([]string, 0, len(kinds))
	for kind := range kinds {
		out = append(out, kind)
	}
	sort.Strings(out)
	return out
}

func TestRoomEventKindsAreReadFromTheCode(t *testing.T) {
	t.Parallel()
	kinds := roomEventKinds(t)
	have := map[string]bool{}
	for _, kind := range kinds {
		have[kind] = true
	}
	for _, kind := range []string{"room_closed", "room_reopened", "inbox_item_resolved", "message_not_woken"} {
		if !have[kind] {
			t.Fatalf("the scan lost %q: %v", kind, kinds)
		}
	}
	if len(kinds) < 20 {
		t.Fatalf("only %d room event kinds found: %v", len(kinds), kinds)
	}
}

// eventVisible's placeholders are exactly the user-ID arguments eventVisibleArgs supplies, so a clause added there cannot be passed too few ids.
func TestEventVisibleTakesTheArgumentsItIsGiven(t *testing.T) {
	t.Parallel()
	if got := strings.Count(eventVisible, "?"); got != eventVisibleUsers {
		t.Fatalf("eventVisible has %d placeholders, eventVisibleUsers is %d", got, eventVisibleUsers)
	}
	if got := len(eventVisibleArgs("u")); got != eventVisibleUsers {
		t.Fatalf("eventVisibleArgs gives %d", got)
	}
}
