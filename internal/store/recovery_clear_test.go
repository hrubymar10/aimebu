package store

import (
	"context"
	"errors"
	"testing"
)

func TestClearOrphanedRecoveryBlockRefusesActiveHolds(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{
		"open-recovery", "open-delivery-failed",
		"pending-diagnostic", "running-diagnostic", "pending-continuation", "running-continuation",
		"pending-root-normal", "running-root-normal",
		"unresolved-lost", "provider-limit",
	} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			f := newRecoveryCardFixture(t)
			ctx := context.Background()
			if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=1 WHERE id=?`, f.worker); err != nil {
				t.Fatal(err)
			}
			switch hold {
			case "open-recovery":
				f.item(t, "inb_clear_recovery", "recovery", "2026-01-01T00:00:00.000000000Z", "", true)
			case "open-delivery-failed":
				f.item(t, "inb_clear_delivery", "delivery_failed", "2026-01-01T00:00:00.000000000Z", "", true)
			case "pending-diagnostic":
				f.activeTurn(t, "trn_clear_hold", "diagnostic", "pending")
			case "running-diagnostic":
				f.activeTurn(t, "trn_clear_hold", "diagnostic", "running")
			case "pending-continuation":
				f.activeTurn(t, "trn_clear_hold", "normal", "pending")
			case "running-continuation":
				f.activeTurn(t, "trn_clear_hold", "normal", "running")
			case "pending-root-normal":
				f.rootTurn(t, "trn_clear_hold", "normal", "pending")
			case "running-root-normal":
				f.rootTurn(t, "trn_clear_hold", "normal", "running")
			case "unresolved-lost":
				if _, err := f.s.db.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle)
					VALUES ('trn_clear_hold',?,'ses_test',0,?,2,'normal','lost','unknown','pending')`, f.worker, f.room); err != nil {
					t.Fatal(err)
				}
			case "provider-limit":
				insertProviderLimitHold(t, f.s, f.exec.turn.ID, f.worker)
			}
			if err := f.s.ClearOrphanedRecoveryBlock(ctx, f.worker, f.owner); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("clear with hold %s = %v, want ErrInvalidTransition", hold, err)
			}
			var block int
			var desired, observed string
			if err := f.s.db.QueryRow(`SELECT recovery_block,desired,observed FROM agent WHERE id=?`, f.worker).Scan(&block, &desired, &observed); err != nil {
				t.Fatal(err)
			}
			if block != 1 || desired != "active" || observed != "idle" {
				t.Fatalf("after refused clear with hold %s: block=%d desired=%q observed=%q, want 1/active/idle", hold, block, desired, observed)
			}
		})
	}
}

func TestClearOrphanedRecoveryBlockIsIdempotentAndLeavesDesiredAndObserved(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=1 WHERE id=?`, f.worker); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := f.s.ClearOrphanedRecoveryBlock(ctx, f.worker, f.owner); err != nil {
			t.Fatalf("clear #%d: %v", i+1, err)
		}
		var block int
		var desired, observed string
		if err := f.s.db.QueryRow(`SELECT recovery_block,desired,observed FROM agent WHERE id=?`, f.worker).Scan(&block, &desired, &observed); err != nil {
			t.Fatal(err)
		}
		if block != 0 || desired != "active" || observed != "idle" {
			t.Fatalf("after clear #%d: block=%d desired=%q observed=%q, want 0/active/idle", i+1, block, desired, observed)
		}
	}
	f.checkNoHealthFlag(t, ctx, "recovery_orphaned")
}

func TestClearOrphanedRecoveryBlockAllowsInstanceOwnerAndRefusesOthers(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	ctx := context.Background()
	if _, err := f.s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_inst','inst','hash','{}','2000-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_viewer','viewer','hash','{}','2001-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'viewer')`, f.exec.project.ID, "usr_viewer"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_other','other','hash','{}','2002-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	other, err := f.s.CreateProject(ctx, Project{Name: "other", Folder: "/tmp/other-clear"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, other.ID, "usr_other"); err != nil {
		t.Fatal(err)
	}
	// A hold is present so an unauthorized caller cannot be answered by the state check first.
	f.item(t, "inb_clear_authz", "recovery", "2026-01-01T00:00:00.000000000Z", "", true)
	for _, actor := range []string{"usr_viewer", "usr_other", "usr_nobody"} {
		if err := f.s.ClearOrphanedRecoveryBlock(ctx, f.worker, actor); !errors.Is(err, ErrForbidden) {
			t.Fatalf("clear by %s = %v, want ErrForbidden", actor, err)
		}
	}
	if err := f.s.ClearOrphanedRecoveryBlock(ctx, "agt_unknown", f.owner); !errors.Is(err, ErrForbidden) {
		t.Fatalf("clear unknown agent = %v, want ErrForbidden", err)
	}
	if _, err := f.s.db.Exec(`DELETE FROM inbox_item WHERE id='inb_clear_authz'`); err != nil {
		t.Fatal(err)
	}
	if err := f.s.ClearOrphanedRecoveryBlock(ctx, f.worker, "usr_inst"); err != nil {
		t.Fatalf("clear by instance owner: %v", err)
	}
	var block int
	if err := f.s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.worker).Scan(&block); err != nil || block != 0 {
		t.Fatalf("recovery_block=%d err=%v, want 0", block, err)
	}
}

func TestStopAgentClearsOrphanedRecoveryBlockOnlyWithoutHold(t *testing.T) {
	t.Parallel()
	t.Run("orphan", func(t *testing.T) {
		t.Parallel()
		f := newRecoveryCardFixture(t)
		ctx := context.Background()
		if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=1 WHERE id=?`, f.worker); err != nil {
			t.Fatal(err)
		}
		card := f.card(t, ctx)
		if err := f.s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.SetAgentDesired(f.worker, f.owner, "stopped", card.DesiredRev)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var block int
		var desired, observed string
		if err := f.s.db.QueryRow(`SELECT recovery_block,desired,observed FROM agent WHERE id=?`, f.worker).Scan(&block, &desired, &observed); err != nil {
			t.Fatal(err)
		}
		if block != 0 || desired != "stopped" || observed != "stopped" {
			t.Fatalf("stopped orphan: block=%d desired=%q observed=%q, want 0/stopped/stopped", block, desired, observed)
		}
		f.checkNoHealthFlag(t, ctx, "recovery_orphaned")
	})
	t.Run("provider-limit-hold", func(t *testing.T) {
		t.Parallel()
		f := newRecoveryCardFixture(t)
		ctx := context.Background()
		if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=1 WHERE id=?`, f.worker); err != nil {
			t.Fatal(err)
		}
		insertProviderLimitHold(t, f.s, f.exec.turn.ID, f.worker)
		card := f.card(t, ctx)
		if err := f.s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.SetAgentDesired(f.worker, f.owner, "stopped", card.DesiredRev)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var block int
		if err := f.s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.worker).Scan(&block); err != nil || block != 1 {
			t.Fatalf("stopped with provider limit: block=%d err=%v, want 1", block, err)
		}
	})
}

func TestStartupRepairClearsOrphanedRecoveryBlockWithoutPriorResolutionEvent(t *testing.T) {
	t.Parallel()
	f := newRecoveryCardFixture(t)
	opened := reopenStore(t, f.s)
	var block int
	var desired, observed string
	if err := opened.db.QueryRow(`SELECT recovery_block,desired,observed FROM agent WHERE id=?`, f.worker).Scan(&block, &desired, &observed); err != nil {
		t.Fatal(err)
	}
	if block != 0 || desired != "active" || observed != "idle" {
		t.Fatalf("after startup repair: block=%d desired=%q observed=%q, want 0/active/idle", block, desired, observed)
	}
}
