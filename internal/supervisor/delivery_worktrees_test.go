package supervisor

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func setDeliveryRoomWorktrees(delivery *protocol.Delivery, joined []string, mainCheckout string) {
	value := reflect.ValueOf(delivery).Elem()
	if field := value.FieldByName("JoinedRoomWorktrees"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(joined))
	}
	if field := value.FieldByName("MainCheckoutPath"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(mainCheckout))
	}
}

func specStringSliceField(spec adapter.TurnSpec, name string) []string {
	field := reflect.ValueOf(spec).FieldByName(name)
	if !field.IsValid() || field.Type() != reflect.TypeOf([]string(nil)) || field.IsNil() {
		return nil
	}
	return field.Interface().([]string)
}

func specStringField(spec adapter.TurnSpec, name string) string {
	field := reflect.ValueOf(spec).FieldByName(name)
	if !field.IsValid() || field.Kind() != reflect.String {
		return ""
	}
	return field.String()
}

// A delivery's joined-room worktree list and main checkout path reach the turn spec the adapter starts from.
func TestDeliveryCarriesJoinedRoomWorktreesToTheSpec(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	f := newSymlinkFixture(t)
	peer := newMachinePeer(t, activeAck("agt_wt"))
	j, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	rec := newSpecRecordingFake()
	rec.ScriptDefault(adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 0}})
	c := NewClient("machine", "key", peer.server.URL, j, rec)
	c.OnError = func(error) {}
	if err := c.setAgentKey("agt_wt", "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	delivery := testDelivery("agt_wt", "turn_wt", "fake", "test", f.realCheckout).Delivery()
	joined := []string{"/worktrees/room_one", "/worktrees/room_two"}
	setDeliveryRoomWorktrees(&delivery, joined, f.real)
	process := runOneDelivery(t, c, peer, delivery, "turn_wt")
	if process.TurnID != "turn_wt" || process.Exit == nil || process.Exit.ExitCode != 0 {
		t.Fatalf("the delivery did not run cleanly: %+v", process)
	}
	rec.mu.Lock()
	spec, ok := rec.specs["turn_wt"]
	rec.mu.Unlock()
	if !ok {
		t.Fatal("the turn's spec was not recorded")
	}
	if got := specStringSliceField(spec, "JoinedRoomWorktrees"); !reflect.DeepEqual(got, joined) {
		t.Fatalf("TurnSpec.JoinedRoomWorktrees = %q, want %q", got, joined)
	}
	if got := specStringField(spec, "MainCheckoutPath"); got != f.real {
		t.Fatalf("TurnSpec.MainCheckoutPath = %q, want %q", got, f.real)
	}
}
