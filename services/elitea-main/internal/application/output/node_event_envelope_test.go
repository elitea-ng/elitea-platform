package output

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// A delta frame, the kind a long answer is mostly made of.
func deltaNodeEventFrame(i int) NodeEventFrame {
	frame := validNodeEventFrame()
	frame.BrowserData = []byte(fmt.Sprintf(
		`{"type":"partial_message","stream_id":"s","message_id":"m","execution_generation":"g","sio_event":"chat_predict","content":%q,"response_metadata":{"finish_reason":null,"index":%d}}`,
		strings.Repeat("word ", 20), i))
	return frame
}

// Every stage that asks for the envelope of the frame the service hands on
// gets the one decode, and a frame the service never saw still decodes.
func TestNodeEventEnvelopeIsDecodedOncePerFrame(t *testing.T) {
	var seen []NodeEventFrame
	projector := projectorFunc(func(_ context.Context, frame NodeEventFrame) (ProjectionOutcome, error) {
		seen = append(seen, frame)
		return ProjectionOutcome{Inserted: true, Cursor: 9, CommittedSequence: frame.Sequence}, nil
	})
	frame := deltaNodeEventFrame(1)
	service, err := NewNodeEventService(fenceVerifierStub{expected: &frame.Fence}, projector)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.IngestNodeEvent(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	first, err := seen[0].Envelope()
	if err != nil || first.Type != "partial_message" || first.SIOEvent != "chat_predict" {
		t.Fatalf("envelope = %+v, %v", first, err)
	}
	second, _ := seen[0].Envelope()
	if reflect.ValueOf(first.ResponseMetadata).Pointer() != reflect.ValueOf(second.ResponseMetadata).Pointer() {
		t.Fatal("the second ask decoded the frame again")
	}
	// A copy of the frame shares the decode.
	copyOf := seen[0]
	third, _ := copyOf.Envelope()
	if reflect.ValueOf(first.ResponseMetadata).Pointer() != reflect.ValueOf(third.ResponseMetadata).Pointer() {
		t.Fatal("a copy of the frame decoded again")
	}
	// A frame built by hand has no shared place and decodes on each ask.
	plain := deltaNodeEventFrame(2)
	a, errA := plain.Envelope()
	b, errB := plain.Envelope()
	if errA != nil || errB != nil || a.Type != b.Type {
		t.Fatalf("a frame with no place failed: %v %v", errA, errB)
	}
}

// The notice rewrite changes the bytes: the decode made before it is not the
// one the stages behind it read.
func TestNodeEventEnvelopeFollowsTheRewrittenNotice(t *testing.T) {
	frame := validNodeEventFrame()
	frame.BrowserData = []byte(`{"type":"agent_tool_error","response_metadata":{"blocked_notice":{"kind":"tool_denied","stage":"secret","reference":"zz"}}}`)
	frame = frame.WithEnvelope()
	if early, err := frame.Envelope(); err != nil || len(early.ResponseMetadata) == 0 {
		t.Fatalf("early decode: %+v %v", early, err)
	}
	var projected NodeEventFrame
	projector := projectorFunc(func(_ context.Context, f NodeEventFrame) (ProjectionOutcome, error) {
		projected = f
		return ProjectionOutcome{Inserted: true, Cursor: 9, CommittedSequence: f.Sequence}, nil
	})
	service, err := NewNodeEventService(fenceVerifierStub{expected: &frame.Fence}, projector)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.IngestNodeEvent(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(projected.BrowserData, []byte("secret")) {
		t.Fatalf("the unvetted notice reached the projector: %s", projected.BrowserData)
	}
	envelope, _ := projected.Envelope()
	notice := string(envelope.ResponseMetadata["blocked_notice"])
	if strings.Contains(notice, "secret") || !strings.Contains(notice, "tool_denied") {
		t.Fatalf("the envelope holds the old notice: %s", notice)
	}
}

// A frame that carries no notice reaches the projector with the bytes it came
// in with, and the digest the stores key on is of those bytes.
func TestNodeEventDeltaFrameIsStoredByteForByte(t *testing.T) {
	frame := deltaNodeEventFrame(3)
	want := append([]byte(nil), frame.BrowserData...)
	var projected NodeEventFrame
	projector := projectorFunc(func(_ context.Context, f NodeEventFrame) (ProjectionOutcome, error) {
		projected = f
		return ProjectionOutcome{Inserted: true, Cursor: 9, CommittedSequence: f.Sequence}, nil
	})
	service, err := NewNodeEventService(fenceVerifierStub{expected: &frame.Fence}, projector)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.IngestNodeEvent(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(projected.BrowserData, want) {
		t.Fatalf("browser data changed:\n%s\n%s", projected.BrowserData, want)
	}
}

type projectorFunc func(context.Context, NodeEventFrame) (ProjectionOutcome, error)

func (f projectorFunc) ProjectNodeEvent(ctx context.Context, frame NodeEventFrame) (ProjectionOutcome, error) {
	return f(ctx, frame)
}

// BenchmarkIngestNodeEvent is the application part of one 200-delta turn:
// Validate, the fence check, the notice step, and the stages behind the service
// that look at the frame's type (three of them in the store, and the wake). The
// figures to read are allocs/op and B/op.
func BenchmarkIngestNodeEvent(b *testing.B) {
	frames := make([]NodeEventFrame, 200)
	for i := range frames {
		frames[i] = deltaNodeEventFrame(i)
	}
	fence := frames[0].Fence
	// Four consumers ask the frame's type, as the store's stages and the wake do.
	const stagesThatReadTheType = 4
	b.Run("each stage decodes its own", func(b *testing.B) {
		b.ReportAllocs()
		projector := projectorFunc(func(_ context.Context, f NodeEventFrame) (ProjectionOutcome, error) {
			for range stagesThatReadTheType {
				_, _ = decodeEnvelope(f.BrowserData)
			}
			return ProjectionOutcome{Inserted: true, Cursor: 9, CommittedSequence: f.Sequence}, nil
		})
		service, _ := NewNodeEventService(fenceVerifierStub{expected: &fence}, projector)
		for range b.N {
			for _, frame := range frames {
				_, _ = service.IngestNodeEvent(context.Background(), frame)
			}
		}
	})
	b.Run("one shared decode", func(b *testing.B) {
		b.ReportAllocs()
		projector := projectorFunc(func(_ context.Context, f NodeEventFrame) (ProjectionOutcome, error) {
			for range stagesThatReadTheType {
				_, _ = f.Envelope()
			}
			return ProjectionOutcome{Inserted: true, Cursor: 9, CommittedSequence: f.Sequence}, nil
		})
		service, _ := NewNodeEventService(fenceVerifierStub{expected: &fence}, projector)
		for range b.N {
			for _, frame := range frames {
				_, _ = service.IngestNodeEvent(context.Background(), frame)
			}
		}
	})
}
