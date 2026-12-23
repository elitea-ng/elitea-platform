package adminmcp

import (
	"context"
	"sync"
	"time"
)

// SwitchTTL is how long the first check of a request may reuse the setting.
const SwitchTTL = time.Second

// CachedSwitch keeps the answer of read for SwitchTTL. Anybody can reach the
// endpoint and its two documents, also on a deployment that never turned them
// on, so their first check must not cost a database read per request.
//
// It decides only what an anonymous caller is told. A person's call is held to
// the setting as it is stored at that moment by the admission (AdmitResource),
// so a switch-off still closes the endpoint at the next call.
func CachedSwitch(read func(ctx context.Context) bool) func(ctx context.Context) bool {
	return cachedSwitch(read, time.Now)
}

func cachedSwitch(read func(ctx context.Context) bool, now func() time.Time) func(ctx context.Context) bool {
	var (
		mu    sync.Mutex
		on    bool
		until time.Time
	)
	return func(ctx context.Context) bool {
		mu.Lock()
		defer mu.Unlock()
		if now().Before(until) {
			return on
		}
		// The caller that reads must not decide for the others by going
		// away: a cancelled read answers "off".
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		on = read(ctx)
		until = now().Add(SwitchTTL)
		return on
	}
}
