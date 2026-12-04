package auth

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A dead invite token is refused before the password is hashed: hashing at the saved policy costs hundreds of
// milliseconds, and every caller naming a dead token would collect that work.
func TestRedeemChecksTheTokenBeforeItHashes(t *testing.T) {
	db := openTestStore(t, filepath.Join(t.TempDir(), "auth.sqlite"))
	service := NewService(db)
	service.Policy = PasswordPolicy{Iterations: 1000, SaltBytes: 16}
	if _, _, _, created, err := service.Bootstrap(context.Background(), "owner", testPassword, "host"); err != nil || !created {
		t.Fatalf("bootstrap: created=%v error=%v", created, err)
	}
	// A policy whose hash takes seconds, so the test tells hashing from not hashing by time alone.
	service.Policy = PasswordPolicy{Iterations: 10_000_000, SaltBytes: 16}
	dead := "aui_" + strings.Repeat("x", 40)
	start := time.Now()
	_, _, _, err := service.RedeemUserInvite(context.Background(), dead, "someone", "a secure password", "", "127.0.0.1")
	elapsed := time.Since(start)
	if !errors.Is(err, store.ErrInviteInvalid) {
		t.Fatalf("dead token: %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("a dead token cost %v of hashing before its refusal", elapsed)
	}
}

// A live invite still redeems after the read-only check: the check's refusal path must not spend or weaken a usable one.
func TestRedeemAfterTheReadonlyCheckStillRedeems(t *testing.T) {
	service, _, _ := testService(t)
	project, err := service.Store.CreateProject(context.Background(), store.Project{Name: "invitees", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := service.Store.UserByLogin(context.Background(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Store.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?, 'owner')`, project.ID, owner.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, token, err := service.CreateUserInvite(context.Background(), owner.ID, "join", project.ID, "viewer", "")
	if err != nil {
		t.Fatal(err)
	}
	invite, id, login, err := service.RedeemUserInvite(context.Background(), token, "newjoiner", testPassword, "", "127.0.0.1")
	if err != nil {
		t.Fatalf("redeem after the check: %v", err)
	}
	if invite.Kind != "join" || login != "newjoiner" || id == "" {
		t.Fatalf("redeem result: %+v %q %q", invite, login, id)
	}
}
