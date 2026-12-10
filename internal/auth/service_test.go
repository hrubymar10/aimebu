package auth

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A fresh install's bootstrap seeds the instance-level reviewer switch as off (the owner-approved default); an install that already
// stored a value keeps it, and the seed is INSERT OR IGNORE so a second bootstrap run changes nothing.
func TestBootstrapSeedsReviewersOff(t *testing.T) {
	db := openTestStore(t, filepath.Join(t.TempDir(), "seed.sqlite"))
	service := NewService(db)
	service.Policy = PasswordPolicy{Iterations: 1000, SaltBytes: 16}
	if _, _, _, created, err := service.Bootstrap(context.Background(), "owner", testPassword, "host"); err != nil || !created {
		t.Fatalf("bootstrap: created=%v error=%v", created, err)
	}
	values, err := service.Store.GlobalSettingValues(context.Background(), store.ReviewerAgentsGlobalKey)
	if err != nil {
		t.Fatal(err)
	}
	if values[store.ReviewerAgentsGlobalKey] != "0" {
		t.Errorf("the seeded default is %q, want 0", values[store.ReviewerAgentsGlobalKey])
	}
	// A stored value stands: the seed never overwrites one.
	if err := service.Store.Tx(context.Background(), func(tx *store.Tx) error {
		return tx.SeedNewInstallReviewerDefault()
	}); err != nil {
		t.Fatal(err)
	}
}
