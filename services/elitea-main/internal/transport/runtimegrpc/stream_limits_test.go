package runtimegrpc

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

const watchedService = "svc"

func TestStreamLimitPolicyBounds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		streams uint32
		grace   time.Duration
		wantErr bool
	}{
		{"one stream", 1, 30 * time.Second, false},
		{"the transport maximum", MaxPrivateConcurrentStreams, 30 * time.Second, false},
		{"zero", 0, 30 * time.Second, true},
		{"above the maximum", MaxPrivateConcurrentStreams + 1, 30 * time.Second, true},
		{"unlimited grace", 32, ConnectionAgeGraceUnlimited, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := testGRPCServerPolicy()
			policy.MaxConcurrentStreams = tc.streams
			policy.MaxConnectionAgeGrace = tc.grace
			if err := validateGRPCServerPolicy(policy); (err != nil) != tc.wantErr {
				t.Fatalf("validateGRPCServerPolicy(%d, %v) = %v, wantErr %v", tc.streams, tc.grace, err, tc.wantErr)
			}
		})
	}
}

// startHealthServer serves the standard health service (its Watch is a server
// stream that stays open) with the production private-listener options.
func startHealthServer(t *testing.T, policy GRPCServerPolicy) (*health.Server, *grpc.ClientConn) {
	t.Helper()
	certificate, roots := runtimeServerCertificate(t)
	codec, err := NewStrictProtoCodec(64 * 1024)
	if err != nil {
		t.Fatal(err)
	}
	serverTLS := &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2"}}
	server := grpc.NewServer(privateGRPCServerOptions(codec, serverTLS, policy)...)
	healthServer := health.NewServer()
	// The strict codec refuses an empty message, so the watched service has a
	// name and a status whose encoding is not empty.
	healthServer.SetServingStatus(watchedService, healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, healthServer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); <-done })
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		RootCAs:    roots,
		ServerName: "runtime.internal.test",
		MinVersion: tls.VersionTLS13,
	})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return healthServer, conn
}

// watchOpen opens one Watch stream and waits for its first message.
func watchOpen(ctx context.Context, conn *grpc.ClientConn) (healthpb.Health_WatchClient, error) {
	stream, err := healthpb.NewHealthClient(conn).Watch(ctx, &healthpb.HealthCheckRequest{Service: watchedService})
	if err != nil {
		return nil, err
	}
	if _, err := stream.Recv(); err != nil {
		return nil, err
	}
	return stream, nil
}

func TestStreamLimitHoldsExactlyTheConfiguredConcurrentStreams(t *testing.T) {
	policy := testGRPCServerPolicy()
	policy.MaxConcurrentStreams = 2
	_, conn := startHealthServer(t, policy)

	first, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	if _, err := watchOpen(first, conn); err != nil {
		t.Fatalf("first stream: %v", err)
	}
	if _, err := watchOpen(t.Context(), conn); err != nil {
		t.Fatalf("second stream: %v", err)
	}

	// The third stream has no quota on the one connection: it waits.
	thirdDone := make(chan error, 1)
	go func() {
		_, err := watchOpen(t.Context(), conn)
		thirdDone <- err
	}()
	select {
	case err := <-thirdDone:
		t.Fatalf("a third concurrent stream was served at a limit of 2 (err=%v)", err)
	case <-time.After(500 * time.Millisecond):
	}

	// When one stream ends the waiting one runs.
	cancelFirst()
	select {
	case err := <-thirdDone:
		if err != nil {
			t.Fatalf("waiting stream failed after a slot was freed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting stream never ran after a slot was freed")
	}
}

func TestStreamLimitOf32ServesThirtyTwoConcurrentStreams(t *testing.T) {
	policy := testGRPCServerPolicy()
	policy.MaxConcurrentStreams = 32
	_, conn := startHealthServer(t, policy)

	results := make(chan error, 32)
	for i := 0; i < 32; i++ {
		go func() {
			_, err := watchOpen(t.Context(), conn)
			results <- err
		}()
	}
	for i := 0; i < 32; i++ {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("stream %d: %v", i, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of 32 concurrent streams ran", i)
		}
	}
}

// A stream that is open when its connection reaches MaxConnectionAge keeps
// running when the grace is unlimited, and is cut when the grace is short. The
// short grace is the negative control: without it the first half could pass on
// a server that never ages a connection.
func TestOpenStreamFinishesAtConnectionAgeWhenGraceIsUnlimited(t *testing.T) {
	for _, tc := range []struct {
		name      string
		grace     time.Duration
		wantAlive bool
	}{
		{"unlimited grace", ConnectionAgeGraceUnlimited, true},
		{"short grace", time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := testGRPCServerPolicy()
			policy.MaxConcurrentStreams = 4
			policy.MaxConnectionIdle = time.Second
			policy.MaxConnectionAge = time.Second
			policy.MaxConnectionAgeGrace = tc.grace
			healthServer, conn := startHealthServer(t, policy)

			stream, err := watchOpen(t.Context(), conn)
			if err != nil {
				t.Fatal(err)
			}
			// Well past the age plus the short grace.
			time.Sleep(3500 * time.Millisecond)

			healthServer.SetServingStatus(watchedService, healthpb.HealthCheckResponse_NOT_SERVING)
			result := make(chan error, 1)
			go func() {
				_, err := stream.Recv()
				result <- err
			}()
			select {
			case err := <-result:
				if tc.wantAlive && err != nil {
					t.Fatalf("a stream open at connection age was cut: %v", err)
				}
				if !tc.wantAlive && err == nil {
					t.Fatal("the short grace did not cut the stream: the age is not enforced in this test")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("stream neither delivered nor failed")
			}

			// New calls go to a new connection.
			if _, err := watchOpen(t.Context(), conn); err != nil {
				t.Fatalf("a new stream after the connection aged: %v", err)
			}
		})
	}
}
