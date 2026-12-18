package spi_test

// The token stream (issue #3975): an Invoke that asks for `stream_tokens`
// keeps its stream open and carries the answer as the run writes it, over the
// same mutual-TLS listener and identity gate as every other call.

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi/spitest"
)

// answerRunner writes progress, the answer in fragments and its usage, a
// pause between fragments, then completes — or stops at a cancel.
type answerRunner struct{ pause time.Duration }

func (answerRunner) Name() string { return "answer" }
func (r answerRunner) Invoke(ctx context.Context, _ spi.Invoke, tc *spi.Context) (map[string]any, error) {
	_ = tc.Thinking(ctx, "Searching")
	for _, fragment := range []string{"Refunds ", "live in ", "billing."} {
		if err := tc.Checkpoint(); err != nil {
			return nil, err
		}
		_ = tc.Token(ctx, fragment)
		time.Sleep(r.pause)
	}
	tc.Usage(spi.TokenUsage{TokensIn: 30, TokensOut: 6, DurationMS: 120})
	return spi.Completed(tc.InvocationID()), nil
}

type streamed struct {
	accepted *subappv1.InvokeEvent
	text     string
	usage    *subappv1.TokenUsage
	last     *subappv1.InvokeEvent
	order    []string
}

func readTokenStream(t *testing.T, stream subappv1.ProviderService_InvokeClient) streamed {
	t.Helper()
	var got streamed
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case got.accepted == nil:
			got.accepted = event
		case event.GetToken() != nil:
			got.text += event.GetToken().GetText()
			got.order = append(got.order, "token")
		case event.GetUsage() != nil:
			got.usage = event.GetUsage()
			got.order = append(got.order, "usage")
		default:
			got.last = event
			got.order = append(got.order, "end")
		}
		if len(event.GetBodyJson()) > 0 && got.accepted != event {
			t.Fatalf("a token-stream event carried a body (it would drain the poll): %s", event.GetBodyJson())
		}
	}
}

func TestATokenStreamCarriesTheAnswerInOrderAndLeavesThePollWhole(t *testing.T) {
	l := spitest.Start(t, echoServer(t, "", 0, answerRunner{}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := l.Provider().Invoke(ctx, &subappv1.InvokeRequest{Toolkit: "Echo", Tool: "echo", RequestJson: []byte(`{}`), StreamTokens: true})
	if err != nil {
		t.Fatal(err)
	}
	got := readTokenStream(t, stream)
	if got.accepted.GetStatus() != "Started" {
		t.Fatalf("the first event is not the acceptance: %+v", got.accepted)
	}
	if got.text != "Refunds live in billing." {
		t.Fatalf("the stream carried %q", got.text)
	}
	if strings.Join(got.order, ",") != "token,token,token,usage,end" {
		t.Fatalf("events in the order %v", got.order)
	}
	if got.usage.GetTokensIn() != 30 || got.usage.GetTokensOut() != 6 || got.usage.GetDurationMs() != 120 {
		t.Fatalf("usage %+v", got.usage)
	}
	if !got.last.GetTerminal() || got.last.GetStatus() != "Completed" {
		t.Fatalf("the stream ended with %+v", got.last)
	}
	// The poll still has every event: the stream drained nothing.
	read, err := l.Provider().GetInvocation(ctx, &subappv1.GetInvocationRequest{Toolkit: "Echo", Tool: "echo", InvocationId: got.accepted.GetInvocationId()})
	if err != nil {
		t.Fatal(err)
	}
	body := string(read.GetBodyJson())
	for _, want := range []string{"Searching", "llm_chunk", "billing."} {
		if !strings.Contains(body, want) {
			t.Fatalf("the poll lost %q: %s", want, body)
		}
	}
}

// Cancel stops the run, and the token stream ends with the cancellation's
// status — the browser's Stop ends both.
func TestCancelEndsATokenStream(t *testing.T) {
	l := spitest.Start(t, echoServer(t, "", 0, answerRunner{pause: 300 * time.Millisecond}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := l.Provider().Invoke(ctx, &subappv1.InvokeRequest{Toolkit: "Echo", Tool: "echo", RequestJson: []byte(`{}`), StreamTokens: true})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if first, err := stream.Recv(); err != nil || first.GetToken() == nil {
		t.Fatalf("no first fragment: %+v %v", first, err)
	}
	if _, err := l.Provider().Cancel(ctx, &subappv1.CancelRequest{Toolkit: "Echo", Tool: "echo", InvocationId: accepted.GetInvocationId()}); err != nil {
		t.Fatal(err)
	}
	for {
		event, err := stream.Recv()
		if err != nil {
			t.Fatalf("the cancelled stream ended without its last event: %v", err)
		}
		if event.GetTerminal() {
			if event.GetStatus() != "Error" {
				t.Fatalf("a cancelled run ended as %q", event.GetStatus())
			}
			return
		}
	}
}

// A followed invoke ignores stream_tokens: it carries poll bodies as before.
func TestAFollowedInvokeIgnoresStreamTokens(t *testing.T) {
	l := spitest.Start(t, echoServer(t, "", 0, answerRunner{}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := l.Provider().Invoke(ctx, &subappv1.InvokeRequest{Toolkit: "Echo", Tool: "echo", RequestJson: []byte(`{}`), Follow: true, StreamTokens: true})
	if err != nil {
		t.Fatal(err)
	}
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if event.GetToken() != nil || event.GetUsage() != nil {
			t.Fatal("a followed invoke carried token events")
		}
	}
}
