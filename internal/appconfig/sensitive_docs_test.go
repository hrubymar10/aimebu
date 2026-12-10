package appconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// docsSensitiveKeyList reads the security-sensitive key list the
// /api/settings/config row of docs/api.md names. The row says which keys need
// the owner's password on a save; the registry's Sensitive flag is what makes
// the server ask for it, so the two must say the same thing. TestRegistryMatchesDocsSensitiveKeys
// keeps them in step.
func docsSensitiveKeyList(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "api.md"))
	if err != nil {
		t.Fatalf("read docs/api.md: %v", err)
	}
	text := string(data)
	line := ""
	for _, candidate := range strings.Split(text, "\n") {
		if strings.Contains(candidate, "A security-sensitive key (") {
			line = candidate
			break
		}
	}
	if line == "" {
		t.Fatal("docs/api.md has no row naming the security-sensitive keys")
	}
	start := strings.Index(line, "security-sensitive key (")
	if start < 0 {
		t.Fatal("no list found")
	}
	rest := line[start+len("security-sensitive key ("):]
	end := strings.Index(rest, ")")
	if end < 0 {
		t.Fatal("the list is not closed")
	}
	list := map[string]bool{}
	tlsNamed := false
	for _, part := range strings.Split(rest[:end], ",") {
		part = strings.TrimSpace(part)
		part = strings.TrimPrefix(part, "and ")
		part = strings.ReplaceAll(part, "`", "")
		part = strings.TrimSpace(part)
		if part == "the [tls] keys" || part == "the [tls] key" || part == "the tls keys" {
			tlsNamed = true
			continue
		}
		if part == "" {
			continue
		}
		list[part] = true
	}
	if tlsNamed {
		for _, s := range registry {
			if s.Table == "tls" {
				list[s.Table+"."+s.Key] = true
			}
		}
	}
	if len(list) == 0 {
		t.Fatal("the list parsed to nothing")
	}
	return list
}

// TestRegistryMatchesDocsSensitiveKeys keeps the registry's Sensitive flags
// and the docs/api.md list of security-sensitive keys in step: a key whose
// save needs the owner's password must be Sensitive in the registry and named
// in the docs, and a key named there must be Sensitive. The TLS keys drifted
// once (the certificate and port needed no password while the docs said they
// did), so the two cannot drift again.
func TestRegistryMatchesDocsSensitiveKeys(t *testing.T) {
	documented := docsSensitiveKeyList(t)
	sensitive := map[string]bool{}
	for _, s := range registry {
		if s.Sensitive {
			key := s.Table + "." + s.Key
			sensitive[key] = true
			if !documented[key] {
				t.Errorf("%s is Sensitive in the registry but the docs/api.md security-sensitive list does not name it", key)
			}
		}
	}
	for key := range documented {
		if !sensitive[key] {
			t.Errorf("docs/api.md names %s as security-sensitive, but the registry does not mark it Sensitive: a save would not ask for the password the docs promise", key)
		}
	}
}
