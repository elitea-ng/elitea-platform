package spi_test

// The listener's span per call (ADR-0058 section 11, E8.5): the gRPC
// callback server opens a bounded span through grpctrace, and no span
// attribute holds the project, the user, the identity signature or a request
// body.

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc/metadata"

	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi/spitest"
)

// globalRecorder installs a recording tracer provider as the process's
// global one (the listener uses the global provider, as in production) for
// the test.
func globalRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = tp.Shutdown(context.Background())
	})
	return recorder
}

func TestTheListenerOpensABoundedSpanPerCallWithNoPlantedMarker(t *testing.T) {
	recorder := globalRecorder(t)
	l := spitest.Start(t, echoServer(t, sharedSecret, 0, nil))

	const (
		projectMarker = "913713"
		userMarker    = "424242"
		bodyMarker    = "body-marker-e85"
	)
	identity := spi.Identity{ProjectID: projectMarker, UserID: userMarker}
	md := spi.IdentityMetadata(identity, []byte(sharedSecret))
	ctx, cancel := context.WithTimeout(metadata.NewOutgoingContext(context.Background(), md), 10*time.Second)
	defer cancel()
	client := l.Provider()
	if _, err := client.Slots(ctx, &subappv1.SlotsRequest{}); err != nil {
		t.Fatalf("Slots: %v", err)
	}
	// A refused call (no identity) with a body marker of the caller's own.
	refusedCtx, refusedCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer refusedCancel()
	if stream, err := client.Invoke(refusedCtx, &subappv1.InvokeRequest{
		Toolkit: bodyMarker, Tool: bodyMarker, RequestJson: []byte(`{"text":"` + bodyMarker + `"}`),
	}); err == nil {
		_, _ = stream.Recv()
	}

	var spans []sdktrace.ReadOnlySpan
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if spans = recorder.Ended(); len(spans) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(spans) < 2 {
		t.Fatalf("the listener ended %d spans, want one per call", len(spans))
	}
	markers := []string{projectMarker, userMarker, bodyMarker, sharedSecret}
	for _, value := range md {
		markers = append(markers, value...)
	}
	for _, span := range spans {
		if !strings.HasPrefix(span.Name(), "elitea.subapp.v1.") {
			t.Fatalf("span name %q is not a compiled method", span.Name())
		}
		for _, kv := range span.Attributes() {
			value := kv.Value.String()
			for _, marker := range markers {
				if marker != "" && strings.Contains(value, marker) {
					t.Fatalf("span %s attribute %s = %q holds %q", span.Name(), kv.Key, value, marker)
				}
			}
		}
		for _, event := range span.Events() {
			for _, kv := range event.Attributes {
				for _, marker := range markers {
					if marker != "" && strings.Contains(kv.Value.String(), marker) {
						t.Fatalf("span %s event %s holds %q", span.Name(), event.Name, marker)
					}
				}
			}
		}
	}
}
