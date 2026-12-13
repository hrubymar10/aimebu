package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestExplicitCompactResumesPrintSessionAndWaitsForBoundary(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	spec := transcriptSpec(t, true)
	writeTranscript(t, config, spec.CheckoutPath)
	root := t.TempDir()
	command, argsPath := filepath.Join(root, "stub"), filepath.Join(root, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argsPath + "'\nprintf '%s\\n' '{\"type\":\"system\",\"subtype\":\"compact_boundary\",\"compact_metadata\":{\"pre_tokens\":1200,\"post_tokens\":150}}' '{\"type\":\"result\",\"is_error\":false,\"result\":\"\"}'\n"
	if err := testenv.WriteExecutable(command, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: command, AllowNative: true}
	got, err := a.Compact(context.Background(), spec)
	if err != nil || got.PreTokens != 1200 || got.PostTokens != 150 {
		t.Fatalf("compaction=%+v err=%v", got, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--resume\n" + transcriptID, "-p\n/compact", "--output-format\nstream-json", "--verbose"} {
		if !strings.Contains(string(args), want) {
			t.Fatalf("missing %q in %q", want, args)
		}
	}
	if strings.Contains(string(args), "--json-schema") || strings.Contains(string(args), "aak_secret") {
		t.Fatalf("compaction arguments contain turn schema or key: %q", args)
	}
}

func TestExplicitCompactRejectsQuietResultWithoutBoundary(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	spec := transcriptSpec(t, true)
	writeTranscript(t, config, spec.CheckoutPath)
	command := filepath.Join(t.TempDir(), "stub")
	script := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"result\",\"is_error\":false,\"result\":\"\"}'\n"
	if err := testenv.WriteExecutable(command, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := (&Adapter{Command: command, AllowNative: true}).Compact(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "not confirmed") || got.PreTokens != 0 || got.PostTokens != 0 {
		t.Fatalf("unconfirmed compaction=%+v err=%v", got, err)
	}
}
