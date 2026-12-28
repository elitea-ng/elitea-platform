package tokenstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/tokenstream"
)

type published struct {
	channel, eventType string
	frame              map[string]any
}

type recordingBus struct {
	mu     sync.Mutex
	frames []published
}

func (b *recordingBus) Publish(_ context.Context, channel, eventType string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.frames = append(b.frames, published{channel, eventType, frame})
	return nil
}

func (b *recordingBus) all() []published {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]published(nil), b.frames...)
}

// script is a provider token stream: its events, then the error that ends it
// (io.EOF after a terminal event, as gRPC reports a stream that ended).
func script(events []*subappv1.InvokeEvent, end error) tokenstream.Recv {
	var mu sync.Mutex
	at := 0
	return func() (*subappv1.InvokeEvent, error) {
		mu.Lock()
		defer mu.Unlock()
		if at < len(events) {
			at++
			return events[at-1], nil
		}
		return nil, end
	}
}

func token(text string) *subappv1.InvokeEvent {
	return &subappv1.InvokeEvent{Status: "InProgress", Token: &subappv1.TokenDelta{Text: text}}
}

var target = tokenstream.Target{ProjectID: "7", UserID: objectids.UserIDFromTestNumber(11), InvocationID: "invocation_a"}

// One stream, end to end: the fragments arrive as frames of the invoking
// user's audience on the project's provider token channel, joined in order,
// numbered without a gap, and one end frame carries the status and the usage.
func TestARelayedStreamIsTheAnswerInOrderThenOneEnd(t *testing.T) {
	bus := &recordingBus{}
	relay := tokenstream.New(bus, nil, tokenstream.WithFlushEvery(time.Millisecond))
	if !relay.Acquire() {
		t.Fatal("no room for one stream")
	}
	relay.Run(context.Background(), target, script([]*subappv1.InvokeEvent{
		token("Refunds "), token("live in "), token("billing."),
		{Status: "InProgress", Usage: &subappv1.TokenUsage{TokensIn: 30, TokensOut: 6, DurationMs: 900}},
		{Status: "Completed", Terminal: true},
	}, io.EOF))

	frames := bus.all()
	var text strings.Builder
	for i, f := range frames {
		if f.channel != "project:7:provider_tokens" {
			t.Fatalf("frame %d on %q", i, f.channel)
		}
		if f.frame["invocation_id"] != "invocation_a" {
			t.Fatalf("frame %d names %v", i, f.frame["invocation_id"])
		}
		if audience, _ := f.frame["audience"].([]any); len(audience) != 1 || audience[0] != "00000000-0000-0000-0000-000000000011" {
			t.Fatalf("frame %d audience %v, want only the invoking user", i, f.frame["audience"])
		}
		if f.frame["seq"] != float64(i) {
			t.Fatalf("frame %d has seq %v", i, f.frame["seq"])
		}
		if i < len(frames)-1 {
			if f.eventType != tokenstream.EventToken {
				t.Fatalf("frame %d is %q before the end", i, f.eventType)
			}
			text.WriteString(f.frame["text"].(string))
		}
	}
	if text.String() != "Refunds live in billing." {
		t.Fatalf("the frames joined to %q", text.String())
	}
	end := frames[len(frames)-1]
	if end.eventType != tokenstream.EventEnd || end.frame["status"] != "Completed" || end.frame["complete"] != true ||
		end.frame["tokens_in"] != float64(30) || end.frame["tokens_out"] != float64(6) || end.frame["duration_ms"] != float64(900) {
		t.Fatalf("the end frame %+v", end)
	}
	// Cleanup: the stream's reservation is back.
	for i := 0; i < tokenstream.DefaultMaxStreams; i++ {
		if !relay.Acquire() {
			t.Fatalf("reservation %d refused: the finished stream kept its slot", i)
		}
	}
}

// A provider stream that breaks before the invocation ends still gets its
// one end frame, marked incomplete, so the browser falls back to the poll.
func TestABrokenStreamEndsIncomplete(t *testing.T) {
	for name, end := range map[string]error{"broken": errors.New("connection reset"), "an older host": io.EOF} {
		bus := &recordingBus{}
		relay := tokenstream.New(bus, nil, tokenstream.WithFlushEvery(time.Millisecond))
		relay.Acquire()
		relay.Run(context.Background(), target, script([]*subappv1.InvokeEvent{token("Refunds ")}, end))
		frames := bus.all()
		last := frames[len(frames)-1]
		if last.eventType != tokenstream.EventEnd || last.frame["complete"] != false || last.frame["status"] != "" {
			t.Fatalf("%s: the stream ended with %+v", name, last)
		}
		if frames[0].eventType != tokenstream.EventToken || frames[0].frame["text"] != "Refunds " {
			t.Fatalf("%s: the fragment before the break was lost: %+v", name, frames)
		}
	}
}

// A stream that outlives its context (its lifetime, or the process
// stopping) ends at once with an incomplete end frame, and gives its
// reservation back.
func TestAStreamEndsWithItsContext(t *testing.T) {
	bus := &recordingBus{}
	relay := tokenstream.New(bus, nil, tokenstream.WithMaxStreams(1))
	if !relay.Acquire() {
		t.Fatal("no room")
	}
	if relay.Acquire() {
		t.Fatal("a second stream past the limit was admitted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	blocked := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		relay.Run(ctx, target, func() (*subappv1.InvokeEvent, error) {
			<-blocked
			return nil, context.Canceled
		})
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay outlived its context")
	}
	close(blocked)
	frames := bus.all()
	if len(frames) != 1 || frames[0].eventType != tokenstream.EventEnd || frames[0].frame["complete"] != false {
		t.Fatalf("frames %+v", frames)
	}
	if !relay.Acquire() {
		t.Fatal("the ended stream kept its reservation")
	}
}

func TestUserIDNamesOnlyAUserGUID(t *testing.T) {
	for raw, want := range map[string]bool{"00000000-0000-0000-0000-000000000011": true, "00000000-0000-0000-0000-000000000000": false, "11": false, "0": false, "-3": false, "": false, "t-1": false} {
		if _, ok := tokenstream.UserID(raw); ok != want {
			t.Errorf("UserID(%q) = %v, want %v", raw, ok, want)
		}
	}
	var none *tokenstream.Relay
	if none.Acquire() {
		t.Fatal("no relay admitted a stream")
	}
}

type refusingBus struct {
	recordingBus
	refuse int
}

func (b *refusingBus) Publish(ctx context.Context, channel, eventType string, payload any) error {
	b.mu.Lock()
	refused := b.refuse > 0
	if refused {
		b.refuse--
	}
	b.mu.Unlock()
	if refused {
		return errors.New("bus refused")
	}
	return b.recordingBus.Publish(ctx, channel, eventType, payload)
}

// A frame the bus refused keeps its seq: the next frame does not look like
// it followed a lost one (code review of #3975). The last frames go out even
// when the stream's context has ended.
func TestARefusedFrameKeepsItsSeqAndAnEndedStreamStillFlushes(t *testing.T) {
	bus := &refusingBus{refuse: 1}
	relay := tokenstream.New(bus, nil, tokenstream.WithFlushEvery(time.Hour))
	relay.Acquire()
	ctx, cancel := context.WithCancel(context.Background())
	gate := make(chan struct{})
	calls := 0
	relay.Run(ctx, target, func() (*subappv1.InvokeEvent, error) {
		calls++
		switch calls {
		case 1:
			return token("refused "), nil
		case 2:
			cancel()
			<-gate
		}
		return nil, context.Canceled
	})
	close(gate)
	frames := bus.all()
	if len(frames) != 1 || frames[0].eventType != tokenstream.EventEnd || frames[0].frame["seq"] != float64(0) {
		t.Fatalf("frames %+v", frames)
	}
}
