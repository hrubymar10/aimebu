package adapter

import (
	"strings"
	"testing"
)

func TestParseCommandEnvNamesAcceptsAPlainList(t *testing.T) {
	got, err := ParseCommandEnvNames(" GOPATH , GOCACHE,,\nGOTOOLCHAIN ")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "GOPATH,GOCACHE,GOTOOLCHAIN" {
		t.Fatalf("got %v", got)
	}
	if _, err := ParseCommandEnvNames(""); err != nil || len(got) != 3 {
		t.Fatalf("empty text: %v %v", got, err)
	}
	if names, err := ParseCommandEnvNames("   "); err != nil || names != nil {
		t.Fatalf("blank text: %v %v", names, err)
	}
}

func TestParseCommandEnvNamesRefusesTheBadShapes(t *testing.T) {
	tooMany := make([]string, 65)
	for i := range tooMany {
		tooMany[i] = "NAME_" + string(rune('A'+i%26)) + string(rune('a'+i/26))
	}
	for _, text := range []string{
		"GOPATH,GOPATH",            // duplicate
		"1ST_NAME",                 // starts with a digit
		"HAS-DASH",                 // not an identifier
		"WITH SPACE",               // not an identifier
		"A=B",                      // a name with a value in it
		"GITHUB_TOKEN",             // says it holds a secret
		"DATABASE_URL_SECRET",      // says it holds a secret
		"MY_PASSWORD",              // says it holds a secret
		"KEY",                      // is the secret rule on its own
		strings.Repeat("A", 129),   // longer than a name may be
		strings.Join(tooMany, ","), // more names than a list may hold
	} {
		if _, err := ParseCommandEnvNames(text); err == nil {
			t.Errorf("ParseCommandEnvNames(%q) was accepted", text)
		}
	}
}

func TestParseCommandEnvNamesNamesTheSecretRuleInTheError(t *testing.T) {
	_, err := ParseCommandEnvNames("GOPATH,STRIPE_KEY")
	if err == nil {
		t.Fatal("a secret-looking name was accepted")
	}
	if !strings.Contains(err.Error(), "STRIPE_KEY") || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("the error does not name the name and the rule: %v", err)
	}
}
