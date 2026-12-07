package syncretention

import (
	"context"
	"testing"
)

// The pause of the existing pattern: an active maintenance window touches
// nothing.
func TestMaintenanceSuppressesTheNotificationPass(t *testing.T) {
	sweeper, err := NewNotificationSweeper(unusedStore{t}, func(context.Context) bool { return true },
		NotificationConfig{RetentionDays: 90}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(context.Background())
	if err != nil || !stats.Suppressed {
		t.Fatalf("stats=%+v err=%v, want a suppressed pass", stats, err)
	}
	if outcome, err := sweeper.Pass(context.Background()); err != nil || outcome != "maintenance" {
		t.Fatalf("Pass = %q, %v; want maintenance", outcome, err)
	}
}

func TestNewNotificationSweeperRefusesABadConfig(t *testing.T) {
	gate := func(context.Context) bool { return false }
	if _, err := NewNotificationSweeper(unusedStore{t}, gate, NotificationConfig{RetentionDays: -1}, nil); err == nil {
		t.Error("a negative window was accepted")
	}
	if _, err := NewNotificationSweeper(unusedStore{t}, nil, NotificationConfig{}, nil); err == nil {
		t.Error("a sweeper without a maintenance gate was built")
	}
	if _, err := NewNotificationSweeper(nil, gate, NotificationConfig{}, nil); err == nil {
		t.Error("a sweeper without a store was built")
	}
	sweeper, err := NewNotificationSweeper(unusedStore{t}, gate, NotificationConfig{}, nil)
	if err != nil || sweeper.Interval() != DefaultInterval {
		t.Fatalf("defaults: %v, %v", sweeper, err)
	}
}
