package commandbus

import (
	"context"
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
