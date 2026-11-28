package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteMachineKeyPrivateAndNotReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine.key")
	first := hostMachineCredential{MachineID: "mch_first", Key: "amk_first", ServerURL: "https://example.test"}
	if err := writeRemoteMachineKey(path, first); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("machine key mode = %o", info.Mode().Perm())
	}
	if err := writeRemoteMachineKey(path, hostMachineCredential{MachineID: "mch_second", Key: "amk_second"}); err == nil {
		t.Fatal("existing machine key replaced")
	}
	got, err := readHostMachineKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != first {
		t.Fatalf("machine key changed: %+v", got)
	}
}

// A successful redeem prints the key's fingerprint: whoever redeemed a leaked token first sits pending under the expected name, so the
// fingerprint the redeemer can quote is what lets the owner tell the real pairing from the hijacker before approving.
func TestPairSupervisorPrintsKeyFingerprint(t *testing.T) {
	key := "amk_fingerprint_test_key"
	digest := sha256.Sum256([]byte(key))
	want := hex.EncodeToString(digest[:])[:16]
	var errOut strings.Builder
	printPairingFingerprint(&errOut, key)
	if !strings.Contains(errOut.String(), "Key fingerprint: "+want) || !strings.Contains(errOut.String(), "approval dialog") {
		t.Fatalf("fingerprint hint missing: %q", errOut.String())
	}
	var empty strings.Builder
	printPairingFingerprint(&empty, "")
	if empty.String() != "" {
		t.Fatalf("an empty key printed %q", empty.String())
	}
}
