package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailFileRefusesWhatIsNotAJobLogInTheCheckout(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "checkout")
	commands := filepath.Join(checkout, ".aimebu", "commands")
	if err := os.MkdirAll(commands, 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "outside-secret")
	if err := os.WriteFile(secret, []byte("TOPSECRET\n"), 0600); err != nil {
		t.Fatal(err)
	}
	genuine := filepath.Join(commands, "cmd_ok.log")
	if err := os.WriteFile(genuine, []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(commands, "cmd_link.log")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "cmd_x.log"), []byte("TOPSECRET\n"), 0600); err != nil {
		t.Fatal(err)
	}
	swapped := filepath.Join(root, "swapped")
	if err := os.MkdirAll(filepath.Join(swapped, ".aimebu"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(swapped, ".aimebu", "commands")); err != nil {
		t.Fatal(err)
	}
	fifoDir := filepath.Join(commands, "cmd_dir.log")
	if err := os.Mkdir(fifoDir, 0700); err != nil {
		t.Fatal(err)
	}

	if text, _, _, err := tailFile(genuine, 1024); err != nil || text != "hello" {
		t.Fatalf("a genuine job log reads: text %q err %v", text, err)
	}
	for name, path := range map[string]string{
		"symlink to a file outside":        link,
		"path outside .aimebu/commands":    secret,
		"commands directory is a symlink":  filepath.Join(swapped, ".aimebu", "commands", "cmd_x.log"),
		"directory, not a regular file":    fifoDir,
		"dot-dot back out of the commands": filepath.Join(commands, "..", "..", "..", "outside-secret"),
	} {
		text, _, _, err := tailFile(path, 1024)
		if err == nil || strings.Contains(text, "TOPSECRET") {
			t.Errorf("%s: read %q err %v, want a refusal", name, text, err)
		}
	}
}

// A directory swapped for a link after it is opened and before it is checked, to another directory inside the checkout that holds a log,
// must not be read through: the check and the open are one step.
func TestOpenJobLogRefusesADirectorySwappedForALinkWhileOpening(t *testing.T) {
	for _, swap := range []string{".aimebu", "commands"} {
		t.Run(swap, func(t *testing.T) {
			checkout := t.TempDir()
			commands := filepath.Join(checkout, ".aimebu", "commands")
			decoy := filepath.Join(checkout, "decoy", "commands")
			for _, dir := range []string{commands, decoy} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(commands, "cmd_a.log"), []byte("real\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(decoy, "cmd_a.log"), []byte("TOPSECRET\n"), 0600); err != nil {
				t.Fatal(err)
			}
			orig := afterJobLogDirOpened
			t.Cleanup(func() { afterJobLogDirOpened = orig })
			afterJobLogDirOpened = func(dir string) {
				if filepath.Base(dir) != swap {
					return
				}
				target := filepath.Join(checkout, "decoy")
				if swap == "commands" {
					target = decoy
				}
				if err := os.Rename(dir, dir+".moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, dir); err != nil {
					t.Fatal(err)
				}
			}
			text, _, _, err := tailFile(filepath.Join(commands, "cmd_a.log"), 1024)
			if err == nil || strings.Contains(text, "TOPSECRET") {
				t.Fatalf("read %q err %v through a swapped %s, want a refusal", text, err, swap)
			}
		})
	}
}

// A line whose only secret is a token of one of aimebu's own prefixes (amp_, aui_, setup_, csrf_) is redacted in the file and in the tail:
// the redaction scan must run for every prefix internal/secretpattern lists, not for a second copy of the list.
func TestCommandLogRedactsALineWhoseOnlySecretIsAnAimebuPrefix(t *testing.T) {
	for _, token := range []string{"amp_0123456789abcdefABCD", "aui_0123456789abcdefABCD", "setup_0123456789abcdefABCD", "csrf_0123456789abcdefABCD"} {
		file, err := os.Create(filepath.Join(t.TempDir(), "cmd_a.log"))
		if err != nil {
			t.Fatal(err)
		}
		log := &commandLog{file: file}
		if _, err := log.Write([]byte("value " + token + " end\n")); err != nil {
			t.Fatal(err)
		}
		tail, _, _ := log.CloseTail()
		onDisk, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(onDisk), token) || strings.Contains(tail, token) {
			t.Errorf("%s survived: file %q tail %q", token, onDisk, tail)
		}
	}
}

func TestCommandLogRedactsPrivateKeyAcrossLines(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "cmd_key.log"))
	if err != nil {
		t.Fatal(err)
	}
	log := &commandLog{file: file}
	input := "before\n-----BEGIN PRIVATE KEY-----\nU2VjcmV0S2V5Qm9keUxpbmU=\n-----END PRIVATE KEY-----\nafter\n"
	if _, err := log.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	tail, _, _ := log.CloseTail()
	onDisk, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{string(onDisk), tail} {
		if strings.Contains(text, "U2VjcmV0S2V5Qm9keUxpbmU=") || strings.Contains(text, "-----END PRIVATE KEY-----") || !strings.Contains(text, "before") || !strings.Contains(text, "after") {
			t.Errorf("private key survived or surrounding output was lost: %q", text)
		}
	}
}

func TestCommandLogRedactsTokenAcrossLongLineChunk(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "cmd_chunk.log"))
	if err != nil {
		t.Fatal(err)
	}
	log := &commandLog{file: file}
	first := strings.Repeat("x", 256<<10-3) + "aak_"
	if _, err := log.Write([]byte(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Write([]byte("0123456789abcdef\nvisible\n")); err != nil {
		t.Fatal(err)
	}
	_, _, _ = log.CloseTail()
	onDisk, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "aak_0123456789abcdef") || !strings.Contains(string(onDisk), "visible") {
		t.Errorf("split token survived or later output was lost: %q", onDisk[len(onDisk)-min(len(onDisk), 80):])
	}
}
