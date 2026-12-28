package commandbus

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/nats-io/nats.go/jetstream"
)

// streamLookup is the part of jetstream.JetStream that PendingCommands uses.
type streamLookup interface {
	Stream(ctx context.Context, name string) (jetstream.Stream, error)
}

// PendingCommands counts the commands that no worker has finished with: for each
// command stream and each of its durable consumers, the messages not yet
// delivered plus the ones delivered and not yet acknowledged. A stream that does
// not exist holds nothing. A stream that holds messages while its main durable
// is missing cannot be read per consumer, so every message of it counts. The
// governed durable is optional (it exists only when governed commands are on).
//
// It only reads. The GUID switch calls it to refuse a start while commands that
// carry old numbers wait (ADR-0068).
func PendingCommands(ctx context.Context, js jetstream.JetStream) (int64, error) {
	if js == nil {
		return 0, errors.New("command bus JetStream context is required")
	}
	return pendingCommands(ctx, js)
}

func pendingCommands(ctx context.Context, js streamLookup) (int64, error) {
	streams := make([]string, 0, len(KnownStreams))
	for name := range KnownStreams {
		streams = append(streams, name)
	}
	sort.Strings(streams)
	governed := map[string]string{
		StreamValidate: ConsumerValidateGoverned, StreamAgent: ConsumerAgentGoverned, StreamIndex: ConsumerIndexGoverned,
	}
	var total int64
	for _, name := range streams {
		stream, err := js.Stream(ctx, name)
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("read command stream %s: %w", name, err)
		}
		main, found, err := consumerPending(ctx, stream, KnownStreams[name])
		if err != nil {
			return 0, fmt.Errorf("read command stream %s: %w", name, err)
		}
		if !found {
			info, err := stream.Info(ctx)
			if err != nil {
				return 0, fmt.Errorf("read command stream %s: %w", name, err)
			}
			main = int64(info.State.Msgs)
		}
		extra, _, err := consumerPending(ctx, stream, governed[name])
		if err != nil {
			return 0, fmt.Errorf("read command stream %s: %w", name, err)
		}
		total += main + extra
	}
	return total, nil
}

// consumerPending is the backlog of one durable; found is false when the
// durable does not exist.
func consumerPending(ctx context.Context, stream jetstream.Stream, durable string) (n int64, found bool, err error) {
	consumer, err := stream.Consumer(ctx, durable)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		return 0, false, err
	}
	return int64(info.NumPending) + int64(info.NumAckPending), true, nil
}
