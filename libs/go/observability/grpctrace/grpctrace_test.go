package grpctrace_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"go.opentelemetry.io/otel/baggage"
	otelcodes "go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthgrpc "google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	testgrpc "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/grpcrecover"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/grpctrace"
)

const remoteTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"

// testService records the incoming metadata and context of each call; it
// panics when panicking is set.
type testService struct {
	testgrpc.UnimplementedTestServiceServer
	panicking bool
	seen      metadata.MD
	seenSpan  trace.SpanContext
	// seenBaggage is the number of baggage members in the handler's context.
	seenBaggage int
}

func (s *testService) EmptyCall(ctx context.Context, _ *testgrpc.Empty) (*testgrpc.Empty, error) {
	s.seen, _ = metadata.FromIncomingContext(ctx)
	s.seenSpan = trace.SpanContextFromContext(ctx)
	s.seenBaggage = baggage.FromContext(ctx).Len()
	if s.panicking {
		panic("handler failure")
	}
	return &testgrpc.Empty{}, nil
}

type harness struct {
	service *testService
	server  *tracetest.SpanRecorder
	// serverEnded receives once for every server-side span that ends. The
	// server span ends after the response is written, so it can end after
	// the client call has already returned: a test waits on this rather
	// than reading the recorder at once.
	serverEnded chan struct{}
	client      *tracetest.SpanRecorder
	clientTP    *sdktrace.TracerProvider
	conn        *grpc.ClientConn
	// plain dials the same server with no client option.
	plain func(t *testing.T) *grpc.ClientConn
}

// newHarness serves testService over a bufconn with the server option (and
// grpcrecover first in the chain, as every platform server has it) and dials
// it with the client option. mutual selects mTLS; otherwise the client
// presents no certificate.
func newHarness(t *testing.T, mutual bool) *harness {
	t.Helper()
	pki := newTestPKI(t)
	h := &harness{
		service: &testService{},
		server:  tracetest.NewSpanRecorder(),
		// Buffered beyond what any test ends, so OnEnd never blocks.
		serverEnded: make(chan struct{}, 64),
		client:      tracetest.NewSpanRecorder(),
	}
	serverTP := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(h.server),
		sdktrace.WithSpanProcessor(endSignal{ended: h.serverEnded}))
	h.clientTP = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(h.client))
	t.Cleanup(func() {
		_ = serverTP.Shutdown(context.Background())
		_ = h.clientTP.Shutdown(context.Background())
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(
		grpc.ChainUnaryInterceptor(grpcrecover.UnaryServerInterceptor(logger)),
		grpc.Creds(credentials.NewTLS(pki.serverTLS(mutual))),
		grpctrace.ServerOption(grpctrace.WithTracerProvider(serverTP)),
	)
	testgrpc.RegisterTestServiceServer(server, h.service)
	healthv1.RegisterHealthServer(server, healthgrpc.NewServer())
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(credentials.NewTLS(pki.clientTLS(mutual))),
		grpctrace.ClientOption(grpctrace.WithTracerProvider(h.clientTP)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h.conn = conn
	h.plain = func(t *testing.T) *grpc.ClientConn {
		t.Helper()
		plain, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
			grpc.WithTransportCredentials(credentials.NewTLS(pki.clientTLS(mutual))),
		)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = plain.Close() })
		return plain
	}
	return h
}

// onlyServerSpan waits for the call's server span to end, then answers it.
func (h *harness) onlyServerSpan(t *testing.T) sdktrace.ReadOnlySpan {
	t.Helper()
	select {
	case <-h.serverEnded:
	case <-time.After(30 * time.Second):
		t.Fatal("the server span never ended")
	}
	spans := h.server.Ended()
	if len(spans) != 1 {
		t.Fatalf("server spans = %d, want 1", len(spans))
	}
	return spans[0]
}

func TestAnInternalCallIsOneTraceTheServerSpanIsTheClientSpansChild(t *testing.T) {
	h := newHarness(t, true)
	ctx, parent := h.clientTP.Tracer("test").Start(context.Background(), "caller")
	if _, err := testgrpc.NewTestServiceClient(h.conn).EmptyCall(ctx, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	parent.End()

	var clientSpan sdktrace.ReadOnlySpan
	for _, span := range h.client.Ended() {
		if span.SpanKind() == trace.SpanKindClient {
			clientSpan = span
		}
	}
	if clientSpan == nil {
		t.Fatal("the client recorded no client span")
	}
	if clientSpan.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Fatal("the client span is not the caller's child")
	}
	serverSpan := h.onlyServerSpan(t)
	if serverSpan.SpanKind() != trace.SpanKindServer {
		t.Fatalf("server span kind = %v", serverSpan.SpanKind())
	}
	if serverSpan.SpanContext().TraceID() != parent.SpanContext().TraceID() ||
		serverSpan.Parent().SpanID() != clientSpan.SpanContext().SpanID() || !serverSpan.Parent().IsRemote() {
		t.Fatalf("server span parent = %v, want the client span %v", serverSpan.Parent(), clientSpan.SpanContext())
	}
	if serverSpan.Name() != "grpc.testing.TestService/EmptyCall" {
		t.Fatalf("server span name = %q", serverSpan.Name())
	}
	if h.service.seenSpan.SpanID() != serverSpan.SpanContext().SpanID() {
		t.Fatal("the handler does not run under the server span")
	}
}

func TestAPanicIsTheRecoveredFaultStatusAndAnErrorOnTheServerSpan(t *testing.T) {
	h := newHarness(t, true)
	h.service.panicking = true
	_, err := testgrpc.NewTestServiceClient(h.conn).EmptyCall(context.Background(), &testgrpc.Empty{})
	if status.Code(err) != codes.Internal || status.Convert(err).Message() != status.Convert(grpcrecover.Status()).Message() {
		t.Fatalf("panicking call = %v, want grpcrecover's status %v", err, grpcrecover.Status())
	}
	span := h.onlyServerSpan(t)
	if span.Status().Code != otelcodes.Error {
		t.Fatalf("server span status = %v, want Error", span.Status())
	}
	found := false
	for _, attribute := range span.Attributes() {
		if attribute.Key == "rpc.response.status_code" && attribute.Value.AsString() == "INTERNAL" {
			found = true
		}
	}
	if !found {
		t.Fatalf("server span attributes %v lack the INTERNAL status code", span.Attributes())
	}
}

func TestAPeerWithoutAVerifiedCertificateCannotParentTheServerSpan(t *testing.T) {
	h := newHarness(t, false)
	ctx := metadata.AppendToOutgoingContext(context.Background(),
		"traceparent", "00-"+remoteTraceHex+"-00f067aa0ba902b7-01",
		"tracestate", "vendor=forged")
	// A connection with no client option: the peer writes the headers
	// itself, as any caller could.
	if _, err := testgrpc.NewTestServiceClient(h.plain(t)).EmptyCall(ctx, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	span := h.onlyServerSpan(t)
	if span.SpanContext().TraceID().String() == remoteTraceHex || span.Parent().IsValid() {
		t.Fatalf("an unverified peer parented the server span: %v", span.Parent())
	}
	if len(h.service.seen.Get("traceparent")) != 0 || len(h.service.seen.Get("tracestate")) != 0 {
		t.Fatalf("the handler still sees the unverified peer's trace metadata: %v", h.service.seen)
	}
}

func TestBaggageNeverCrossesAHop(t *testing.T) {
	h := newHarness(t, true)
	member, err := baggage.NewMember("tenant", "forged")
	if err != nil {
		t.Fatal(err)
	}
	bag, err := baggage.New(member)
	if err != nil {
		t.Fatal(err)
	}
	ctx := baggage.ContextWithBaggage(context.Background(), bag)
	ctx, parent := h.clientTP.Tracer("test").Start(ctx, "caller")
	defer parent.End()
	if _, err := testgrpc.NewTestServiceClient(h.conn).EmptyCall(ctx, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	if got := h.service.seen.Get("baggage"); len(got) != 0 {
		t.Fatalf("the client option wrote baggage: %v", got)
	}
	if len(h.service.seen.Get("traceparent")) != 1 {
		t.Fatalf("the client option wrote no traceparent: %v", h.service.seen)
	}
	// A server never reads baggage a peer sends.
	sent := metadata.AppendToOutgoingContext(context.Background(), "baggage", "tenant=forged")
	if _, err := testgrpc.NewTestServiceClient(h.plain(t)).EmptyCall(sent, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	if h.service.seenBaggage != 0 {
		t.Fatalf("the server option read %d baggage members", h.service.seenBaggage)
	}
}

func TestAMethodThisProcessDoesNotKnowGetsNoSpan(t *testing.T) {
	h := newHarness(t, true)
	for _, method := range []string{"/grpc.testing.TestService/NotAMethod", "/peer.Chosen/Name", "/no-slash"} {
		err := h.conn.Invoke(context.Background(), method, &testgrpc.Empty{}, &testgrpc.Empty{})
		if status.Code(err) != codes.Unimplemented {
			t.Fatalf("%s = %v, want Unimplemented", method, err)
		}
	}
	if started := len(h.server.Started()); started != 0 {
		t.Fatalf("a method chosen by the peer started %d server spans", started)
	}
	if started := len(h.client.Started()); started != 0 {
		t.Fatalf("an unknown method started %d client spans", started)
	}
}

func TestHealthChecksStartNoSpan(t *testing.T) {
	h := newHarness(t, true)
	if _, err := healthv1.NewHealthClient(h.conn).Check(context.Background(), &healthv1.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
	if started := len(h.server.Started()); started != 0 {
		t.Fatalf("a health check started %d server spans", started)
	}
}

// With export off, a call without trace context costs no allocation in the
// handlers.
func TestExportOffAddsNoAllocationWithoutTraceContext(t *testing.T) {
	off := grpctrace.WithTracerProvider(tracenoop.NewTracerProvider())
	info := &stats.RPCTagInfo{FullMethodName: "/grpc.testing.TestService/EmptyCall"}
	end := &stats.End{}
	for name, handler := range map[string]stats.Handler{
		"server": grpctrace.NewServerHandler(off),
		"client": grpctrace.NewClientHandler(off),
	} {
		ctx := context.Background()
		if name == "server" {
			ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer x"))
		}
		allocs := testing.AllocsPerRun(100, func() {
			tagged := handler.TagRPC(ctx, info)
			handler.HandleRPC(tagged, end)
		})
		if allocs != 0 {
			t.Fatalf("%s handler allocates %v times per call with export off", name, allocs)
		}
	}
}

// With export off, trace context a verified caller sent still passes
// through, so the trace does not break at this hop.
func TestExportOffStillPassesTraceContextOn(t *testing.T) {
	pki := newTestPKI(t)
	service := &testService{}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(pki.serverTLS(true))),
		grpctrace.ServerOption(grpctrace.WithTracerProvider(tracenoop.NewTracerProvider())),
	)
	testgrpc.RegisterTestServiceServer(server, service)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(credentials.NewTLS(pki.clientTLS(true))),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := metadata.AppendToOutgoingContext(context.Background(), "traceparent", "00-"+remoteTraceHex+"-00f067aa0ba902b7-01")
	if _, err := testgrpc.NewTestServiceClient(conn).EmptyCall(ctx, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	if service.seenSpan.TraceID().String() != remoteTraceHex {
		t.Fatalf("handler trace = %s, want the caller's %s", service.seenSpan.TraceID(), remoteTraceHex)
	}
}

// An insecure connection (no TLS at all) is never a verified peer either.
func TestAPlaintextPeerIsNotVerified(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	service := &testService{}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(grpctrace.ServerOption(grpctrace.WithTracerProvider(tp)))
	testgrpc.RegisterTestServiceServer(server, service)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := metadata.AppendToOutgoingContext(context.Background(), "traceparent", "00-"+remoteTraceHex+"-00f067aa0ba902b7-01")
	if _, err := testgrpc.NewTestServiceClient(conn).EmptyCall(ctx, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	if service.seenSpan.TraceID().String() == remoteTraceHex || len(service.seen.Get("traceparent")) != 0 {
		t.Fatal("a plaintext peer parented the call")
	}
}

// endSignal is a span processor that reports each span's end on a channel
// (registered after the recorder, so the span is in the recorder by then).
type endSignal struct{ ended chan<- struct{} }

func (endSignal) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (e endSignal) OnEnd(sdktrace.ReadOnlySpan) {
	select {
	case e.ended <- struct{}{}:
	default:
	}
}

func (endSignal) Shutdown(context.Context) error { return nil }

func (endSignal) ForceFlush(context.Context) error { return nil }
