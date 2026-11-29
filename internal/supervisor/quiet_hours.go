package supervisor

import (
	"os"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
)

// The supervisor is one process per machine. Its explicit launch environment
// wins; otherwise each server update changes the environment inherited by new
// turns and commands. Existing processes keep their launch-time environment.
func (c *Client) applyQuietHours(q protocol.QuietHoursSettings) {
	if !c.quietWindowExplicit {
		window := quiet.Serialize(q)
		if window == "" {
			_ = os.Unsetenv("AIMEBU_TEST_LOCK_QUIET")
		} else {
			_ = os.Setenv("AIMEBU_TEST_LOCK_QUIET", window)
		}
	}
	if !c.quietZoneExplicit {
		if q.TimeZone == "" {
			_ = os.Unsetenv("AIMEBU_TEST_LOCK_QUIET_TZ")
		} else {
			_ = os.Setenv("AIMEBU_TEST_LOCK_QUIET_TZ", q.TimeZone)
		}
	}
}
