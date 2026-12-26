package testenv

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoEncodingJSONImports is the source guard for the JSON dependency rule:
// non-test Go sources under cmd/ and internal/ import github.com/goccy/go-json
// (package json), never encoding/json. A new encoding/json import fails with
// the file path so it is swapped for goccy before merge.
func TestNoEncodingJSONImports(t *testing.T) {
	root := moduleRoot(t)
	for _, tree := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, tree), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imported := range file.Imports {
				importPath, err := strconv.Unquote(imported.Path.Value)
				if err != nil {
					return err
				}
				if importPath == "encoding/json" {
					rel, err := filepath.Rel(root, path)
					if err != nil {
						return err
					}
					t.Errorf("%s imports encoding/json: use github.com/goccy/go-json (package json) instead", filepath.ToSlash(rel))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
