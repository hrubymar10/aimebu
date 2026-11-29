package store

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/quiet"
)

func TestMachineQuietHoursValidationStorageAndReplay(t *testing.T) {
	for _, window := range []string{"0:00-23:59", "22:00-09:00", "09:00-09:00"} {
		if err := ValidateMachineQuietHours(MachineQuietHours{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: window, Cores: 2}}, TimeZone: "Europe/Prague"}); err != nil {
			t.Errorf("%q: %v", window, err)
		}
	}
	for _, row := range []quiet.Schedule{
		{Days: []string{"Mon"}, Window: "24:00-09:00", Cores: 2},
		{Days: []string{"Mon"}, Window: "09:00-12:00", Cores: -1},
		{Days: []string{"Moo"}, Window: "09:00-12:00", Cores: 2},
		{Days: []string{"Mon", "Mon"}, Window: "09:00-12:00", Cores: 2},
	} {
		err := ValidateMachineQuietHours(MachineQuietHours{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: "09:00-17:00", Cores: 2}, row}})
		if err == nil || !strings.Contains(err.Error(), "row 2") {
			t.Errorf("accepted %+v: %v", row, err)
		}
	}
	if err := ValidateMachineQuietHours(MachineQuietHours{TimeZone: "No/Such_Zone"}); err == nil {
		t.Fatal("unknown zone accepted")
	}
	s, _ := testStore(t, Options{})
	var machine Machine
	if err := s.Tx(context.Background(), func(tx *Tx) (err error) {
		machine, err = tx.CreateMachine(Machine{Name: "host", KeyHash: "key", IsHost: true, Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	q, err := s.MachineQuietHours(context.Background(), machine.ID)
	if err != nil || len(q.Schedules) != 0 {
		t.Fatalf("default: %+v %v", q, err)
	}
	want := MachineQuietHours{Schedules: []quiet.Schedule{
		{Days: []string{"Mon", "Tue", "Wed", "Thu", "Fri"}, Window: "22:00-09:00", Cores: 4},
		{Days: []string{"Fri", "Sat"}, Window: "02:00-03:00", Cores: 2},
	}, TimeZone: "Europe/Prague"}
	if err := s.SetMachineQuietHours(context.Background(), machine.ID, want); err != nil {
		t.Fatal(err)
	}
	q, err = s.MachineQuietHours(context.Background(), machine.ID)
	if err != nil || len(q.Schedules) != 2 || q.Schedules[0].Cores != 4 || q.TimeZone != want.TimeZone {
		t.Fatalf("stored: %+v %v", q, err)
	}
	if got := quiet.Serialize(q); got != "Mon,Tue,Wed,Thu,Fri 22:00-09:00/4;Fri,Sat 02:00-03:00" {
		t.Fatalf("serialization: %s", got)
	}
	root := t.TempDir()
	cmd := exec.Command("sh", "../../scripts/test-lock.sh", "sh", "-c", "printf '%s %s' \"$GOMAXPROCS\" \"$GOFLAGS\"")
	cmd.Env = append(os.Environ(), "AIMEBU_TEST_LOCK_QUIET="+quiet.Serialize(q), "AIMEBU_TEST_LOCK_NOW=Fri 02:30",
		"AIMEBU_TEST_LOCK="+filepath.Join(root, "lock"), "AIMEBU_TEST_QUEUE="+filepath.Join(root, "queue"))
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "2 -p=2") {
		t.Fatalf("serialized schedule rejected by script: %v %s", err, output)
	}
	if err := s.SetMachineQuietHours(context.Background(), machine.ID, MachineQuietHours{Schedules: []quiet.Schedule{{Days: []string{"Mon"}, Window: "bad", Cores: 2}}}); err == nil {
		t.Fatal("bad edit accepted")
	}
	if err := s.SetMachineQuietHours(context.Background(), machine.ID, MachineQuietHours{TimeZone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	q, err = s.MachineQuietHours(context.Background(), machine.ID)
	if err != nil || q.Schedules == nil || len(q.Schedules) != 0 {
		t.Fatalf("empty schedules: %+v %v", q, err)
	}
	// The quiet-hours migration (157) is what this test replays; whatever later
	// migrations exist, it must stay applied and replayable.
	var quietSQL string
	for _, m := range migrations {
		if m.version == 157 {
			quietSQL = m.sql
		}
	}
	if quietSQL == "" {
		t.Fatal("the quiet-hours migration (157) is missing")
	}
	if _, err := s.db.Exec(quietSQL); err != nil {
		t.Fatalf("migration replay: %v", err)
	}
}
