package commandbus

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

type fakeConsumer struct {
	jetstream.Consumer
	pending, ackPending int
}

func (c fakeConsumer) Info(context.Context) (*jetstream.ConsumerInfo, error) {
	return &jetstream.ConsumerInfo{NumPending: uint64(c.pending), NumAckPending: c.ackPending}, nil
}

type fakeStream struct {
	jetstream.Stream
	msgs      uint64
	consumers map[string]fakeConsumer
}

func (s fakeStream) Info(context.Context, ...jetstream.StreamInfoOpt) (*jetstream.StreamInfo, error) {
	return &jetstream.StreamInfo{State: jetstream.StreamState{Msgs: s.msgs}}, nil
}

func (s fakeStream) Consumer(_ context.Context, name string) (jetstream.Consumer, error) {
	if c, ok := s.consumers[name]; ok {
		return c, nil
	}
	return nil, jetstream.ErrConsumerNotFound
}

type fakeLookup map[string]fakeStream

func (l fakeLookup) Stream(_ context.Context, name string) (jetstream.Stream, error) {
	if s, ok := l[name]; ok {
		return s, nil
	}
	return nil, jetstream.ErrStreamNotFound
}

func TestPendingCommandsCountsWaitingAndUnacknowledged(t *testing.T) {
	ctx := context.Background()
	if n, err := pendingCommands(ctx, fakeLookup{}); err != nil || n != 0 {
		t.Fatalf("no streams = %d, %v; want 0", n, err)
	}
	js := fakeLookup{
		StreamAgent: {msgs: 50, consumers: map[string]fakeConsumer{
			ConsumerAgent:         {pending: 2, ackPending: 1},
			ConsumerAgentGoverned: {pending: 4},
		}},
		StreamValidate: {msgs: 9, consumers: map[string]fakeConsumer{ConsumerValidate: {}}},
	}
	if n, err := pendingCommands(ctx, js); err != nil || n != 7 {
		t.Fatalf("pending = %d, %v; want 7 (2 waiting + 1 not acknowledged + 4 governed)", n, err)
	}
	// A stream with messages and no durable cannot be told apart: all count.
	js[StreamIndex] = fakeStream{msgs: 3}
	if n, err := pendingCommands(ctx, js); err != nil || n != 10 {
		t.Fatalf("pending = %d, %v; want 10", n, err)
	}
}

type purgeStream struct {
	fakeStream
	purged *[]string
	name   string
	fail   bool
}

func (s purgeStream) Purge(context.Context, ...jetstream.StreamPurgeOpt) error {
	if s.fail {
		return errors.New("the stream refused")
	}
	*s.purged = append(*s.purged, s.name)
	return nil
}

type purgeLookup map[string]purgeStream

func (l purgeLookup) Stream(_ context.Context, name string) (jetstream.Stream, error) {
	if s, ok := l[name]; ok {
		return s, nil
	}
	return nil, jetstream.ErrStreamNotFound
}

// A stream with messages is purged and counted, an empty or missing one is left,
// and a failed purge says which stream and is an error.
func TestPurgeCommandsEmptiesTheStreamsThatHoldMessages(t *testing.T) {
	ctx := context.Background()
	var purged []string
	js := purgeLookup{
		StreamAgent:    {fakeStream: fakeStream{msgs: 5}, purged: &purged, name: StreamAgent},
		StreamValidate: {fakeStream: fakeStream{msgs: 0}, purged: &purged, name: StreamValidate},
		StreamIndex:    {fakeStream: fakeStream{msgs: 2}, purged: &purged, name: StreamIndex},
	}
	n, err := purgeCommands(ctx, js)
	if err != nil || n != 7 {
		t.Fatalf("removed %d, %v; want 7", n, err)
	}
	if len(purged) != 2 {
		t.Fatalf("purged %v; want the two streams that held messages", purged)
	}
	if n, err := purgeCommands(ctx, purgeLookup{}); err != nil || n != 0 {
		t.Fatalf("no streams = %d, %v; want 0", n, err)
	}
	js[StreamAgent] = purgeStream{fakeStream: fakeStream{msgs: 5}, purged: &purged, name: StreamAgent, fail: true}
	if _, err := purgeCommands(ctx, js); err == nil || !strings.Contains(err.Error(), StreamAgent) {
		t.Fatalf("a failed purge gave %v; want an error that names the stream", err)
	}
}
