package adminmcp

import (
	"context"
	"testing"
	"time"
)

func TestTheSwitchIsReadOnceForAnonymousTraffic(t *testing.T) {
	now, reads, stored := time.Unix(0, 0), 0, false
	enabled := cachedSwitch(func(ctx context.Context) bool {
		if ctx.Err() != nil {
			t.Error("the read carries the cancellation of one caller")
		}
		reads++
		return stored
	}, func() time.Time { return now })
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 {
		if enabled(gone) {
			t.Fatal("on, want off")
		}
	}
	if reads != 1 {
		t.Fatalf("100 requests read the setting %d times, want once", reads)
	}
	stored = true
	now = now.Add(SwitchTTL)
	if !enabled(t.Context()) || reads != 2 {
		t.Fatalf("after the TTL: %d reads", reads)
	}
}
