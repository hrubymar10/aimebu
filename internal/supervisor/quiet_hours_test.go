package supervisor

import (
	"os"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
)

func TestQuietHoursUpdatesAndExplicitEnvironment(t *testing.T) {
	t.Setenv("AIMEBU_TEST_LOCK_QUIET", "21:00-07:00")
	t.Setenv("AIMEBU_TEST_LOCK_QUIET_TZ", "UTC")
	client := NewClient("machine", "key", "http://localhost", nil, adapter.NewFake())
	setting := protocol.QuietHoursSettings{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: "22:00-09:00", Cores: 2}}, TimeZone: "Europe/Prague"}
	client.applyQuietHours(setting)
	if os.Getenv("AIMEBU_TEST_LOCK_QUIET") != "21:00-07:00" || os.Getenv("AIMEBU_TEST_LOCK_QUIET_TZ") != "UTC" {
		t.Fatal("explicit environment lost")
	}
	client.quietWindowExplicit = false
	client.quietZoneExplicit = false
	client.applyQuietHours(setting)
	if os.Getenv("AIMEBU_TEST_LOCK_QUIET") != "22:00-09:00" || os.Getenv("AIMEBU_TEST_LOCK_QUIET_TZ") != "Europe/Prague" {
		t.Fatal("settings did not update the launch environment")
	}
	client.applyQuietHours(protocol.QuietHoursSettings{})
	if _, ok := os.LookupEnv("AIMEBU_TEST_LOCK_QUIET"); ok {
		t.Fatal("off did not clear the launch environment")
	}
}

func TestQuietHoursSerializationKeepsLegacyFormWhenEquivalent(t *testing.T) {
	legacy := quiet.Settings{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: "22:00-09:00", Cores: 2}}}
	if got := quiet.Serialize(legacy); got != "22:00-09:00" {
		t.Fatalf("legacy form: %q", got)
	}
	legacy.Schedules = append(legacy.Schedules, quiet.Schedule{Days: nil, Window: "00:00-00:00", Cores: 2})
	if got := quiet.Serialize(legacy); got != "22:00-09:00" {
		t.Fatalf("inactive row changed legacy form: %q", got)
	}
	legacy.Schedules[0].Days = []string{"Mon", "Tue"}
	if got := quiet.Serialize(legacy); got != "Mon,Tue 22:00-09:00" {
		t.Fatalf("extended form: %q", got)
	}
	legacy.Schedules[0].Days = quiet.Weekdays
	legacy.Schedules[0].Cores = 4
	if got := quiet.Serialize(legacy); got != "22:00-09:00/4" {
		t.Fatalf("core cap form: %q", got)
	}
}
