package config_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/syncretention"
)

// NOTIFICATION_RETENTION_DAYS (issue 2712): 90 days when unset, unparsable
// or negative (a negative value must not switch the erasure jobs off), 0
// keeps seen notifications forever, any other value is taken.
func TestNotificationRetentionDaysDefaultsAndParses(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{{"", 90}, {"not-a-number", 90}, {"-1", 90}, {"0", 0}, {"30", 30}, {"365", 365}} {
		t.Setenv("NOTIFICATION_RETENTION_DAYS", tc.value)
		if got := config.FromEnv().NotificationRetentionDays; got != tc.want {
			t.Errorf("NOTIFICATION_RETENTION_DAYS=%q: %d, want %d", tc.value, got, tc.want)
		}
	}
	if syncretention.DefaultNotificationRetentionDays != 90 {
		t.Errorf("the config default and syncretention.DefaultNotificationRetentionDays disagree")
	}
}
