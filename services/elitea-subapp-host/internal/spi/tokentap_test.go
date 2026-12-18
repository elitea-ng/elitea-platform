package spi

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"

	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
)

// A tap that falls a whole buffer behind is CUT, never given a gap: what it
// carried is a prefix of the answer, and every later fragment is withheld,
// even when there is room again (#3975).
func TestATapThatFallsBehindIsCutNotGapped(t *testing.T) {
	tap := NewTokenTap(2)
	tap.offer(TapEvent{Text: "a"})
	tap.offer(TapEvent{Text: "b"})
	tap.offer(TapEvent{Text: "c"}) // full: cut
	<-tap.Events()
	tap.offer(TapEvent{Text: "d"}) // room again, but the tap is cut
	if !tap.Cut() {
		t.Fatal("a full tap was not cut")
	}
	got := []string{"a"}
	for len(tap.Events()) > 0 {
		got = append(got, (<-tap.Events()).Text)
	}
	if len(got) != 2 || got[1] != "b" {
		t.Fatalf("the tap carried %q, want the prefix [a b]", got)
	}
}

// The run's end closes Done once, with the final wire status; a detached
// tap queues nothing more; a nil tap (no stream asked for) is harmless.
func TestATapEndsOnceWithTheStatusAndANilTapIsInert(t *testing.T) {
	tap := NewTokenTap(4)
	tap.finish(map[string]any{"status": "Completed"})
	tap.finish(map[string]any{"status": "Error"})
	select {
	case <-tap.Done():
	default:
		t.Fatal("Done is open after the run ended")
	}
	if tap.Status() != "Completed" {
		t.Fatalf("status %q", tap.Status())
	}
	tap.offer(TapEvent{Text: "late"})
	if len(tap.Events()) != 0 {
		t.Fatal("an ended tap took a fragment")
	}

	detached := NewTokenTap(4)
	detached.Detach()
	detached.offer(TapEvent{Text: "x"})
	if len(detached.Events()) != 0 {
		t.Fatal("a detached tap took a fragment")
	}

	var none *TokenTap
	none.offer(TapEvent{Text: "x"})
	none.Detach()
	none.finish(nil)
}

// The manager feeds a tap attached at submission with the run's fragments
// and usage, in order, closes it when the run ends — and the poll still
// carries every fragment: the stream is a copy, never a drain.
func TestASubmittedTapCarriesTheAnswerAndThePollKeepsIt(t *testing.T) {
	manager := NewManager(nil, time.Hour, nil)
	manager.Start(context.Background())
	defer manager.Stop()
	tap := NewTokenTap(TokenTapCapacity)
	ctx := context.Background()
	invocation, err := manager.SubmitWith(ctx, "Kit", "ask", Submission{Tap: tap}, func(ctx context.Context, tc *Context) (map[string]any, error) {
		_ = tc.Thinking(ctx, "Searching")
		_ = tc.Token(ctx, "The ")
		_ = tc.Token(ctx, "")
		_ = tc.Token(ctx, "answer.")
		tc.Usage(TokenUsage{TokensIn: 9, TokensOut: 2, DurationMS: 30})
		return Completed(tc.InvocationID()), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-tap.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the tap never ended")
	}
	var text string
	var usage *TokenUsage
	for len(tap.Events()) > 0 {
		event := <-tap.Events()
		if event.Usage != nil {
			usage = event.Usage
			continue
		}
		if usage != nil {
			t.Fatal("a fragment after the usage")
		}
		text += event.Text
	}
	if text != "The answer." || usage == nil || *usage != (TokenUsage{TokensIn: 9, TokensOut: 2, DurationMS: 30}) {
		t.Fatalf("the tap carried %q and %+v", text, usage)
	}
	if tap.Status() != "Completed" {
		t.Fatalf("status %q", tap.Status())
	}
	body, err := manager.Poll(ctx, "Kit", "ask", invocation.ID)
	if err != nil {
		t.Fatal(err)
	}
	events, _ := body["custom_events"].([]map[string]any)
	if len(events) != 3 {
		t.Fatalf("the poll lost events to the stream: %v", events)
	}
}

// A refused invocation (the replica drains) ends its tap at once: a token
// stream must not wait for a run that never starts.
func TestARefusedInvocationEndsItsTap(t *testing.T) {
	manager := NewManager(nil, time.Hour, nil)
	manager.SetSlots(1)
	manager.SetAdmitting(false)
	tap := NewTokenTap(4)
	if _, err := manager.SubmitWith(context.Background(), "Kit", "ask", Submission{HoldsSlot: true, Tap: tap}, func(context.Context, *Context) (map[string]any, error) {
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tap.Done():
	default:
		t.Fatal("a refused invocation left its tap open")
	}
	if tap.Status() != "Error" {
		t.Fatalf("status %q", tap.Status())
	}
}

type recordingStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent []*subappv1.InvokeEvent
}

func (s *recordingStream) Context() context.Context { return s.ctx }
func (s *recordingStream) Send(event *subappv1.InvokeEvent) error {
	s.sent = append(s.sent, event)
	return nil
}

// A cut tap carried a prefix only: its stream ends WITHOUT the terminal
// event, as a broken one would, so no reader takes the prefix for the whole
// answer (code review of #3975). An uncut one ends with it.
func TestACutTokenStreamEndsWithoutTheTerminalEvent(t *testing.T) {
	for _, cut := range []bool{true, false} {
		tap := NewTokenTap(1)
		tap.offer(TapEvent{Text: "prefix"})
		if cut {
			tap.offer(TapEvent{Text: "lost"})
		}
		tap.finish(map[string]any{"status": "Completed"})
		stream := &recordingStream{ctx: context.Background()}
		if err := (&providerService{}).streamTokens(stream, tap, "invocation_x"); err != nil {
			t.Fatal(err)
		}
		last := stream.sent[len(stream.sent)-1]
		if last.GetTerminal() == cut {
			t.Fatalf("cut=%v: the stream ended with %+v", cut, last)
		}
		if stream.sent[0].GetToken().GetText() != "prefix" {
			t.Fatalf("cut=%v: the prefix was not sent: %+v", cut, stream.sent)
		}
	}
}
