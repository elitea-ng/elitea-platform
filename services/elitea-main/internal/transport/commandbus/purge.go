package commandbus

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/nats-io/nats.go/jetstream"
)

// PurgeCommands removes every message from every command stream and returns how
// many it removed. A stream that does not exist holds nothing. The streams and
// their durable consumers stay, so a server that starts afterwards finds them as
// they were.
//
// The GUID upgrade calls it after the databases are swapped and before the new
// servers start: every command that waits belongs to a run that the upgrade
// ended, and a command carries numbers that nothing reads afterwards (ADR-0068).
// Calling it twice is safe.
func PurgeCommands(ctx context.Context, js jetstream.JetStream) (int64, error) {
	if js == nil {
		return 0, errors.New("command bus JetStream context is required")
	}
	return purgeCommands(ctx, js)
}

func purgeCommands(ctx context.Context, js streamLookup) (int64, error) {
	names := make([]string, 0, len(KnownStreams))
	for name := range KnownStreams {
		names = append(names, name)
	}
	sort.Strings(names)
	var removed int64
	for _, name := range names {
		stream, err := js.Stream(ctx, name)
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			continue
		}
		if err != nil {
			return removed, fmt.Errorf("read command stream %s: %w", name, err)
		}
		info, err := stream.Info(ctx)
		if err != nil {
			return removed, fmt.Errorf("read command stream %s: %w", name, err)
		}
		if info.State.Msgs == 0 {
			continue
		}
		if err := stream.Purge(ctx); err != nil {
			return removed, fmt.Errorf("purge command stream %s: %w", name, err)
		}
		removed += int64(info.State.Msgs)
	}
	return removed, nil
}
