package budgetwriteback

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// streamInfoTimeout bounds one read of the stream's settings.
const streamInfoTimeout = 5 * time.Second

// ReadStreamMaxAge returns the MaxAge of GATEWAY_BUDGET_DELTAS (0: no limit).
// It is the age the dedup ledger's retention is derived from
// (internal/processedevents). The scheduler's NATS identity does not always
// hold the right to read stream info (a cluster exports it only the consumer
// calls), so the caller treats an error as "unknown" and falls back to its
// setting.
func ReadStreamMaxAge(ctx context.Context, js jetstream.JetStream) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, streamInfoTimeout)
	defer cancel()
	stream, err := js.Stream(ctx, DeltasStream)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", DeltasStream, err)
	}
	return stream.CachedInfo().Config.MaxAge, nil
}
