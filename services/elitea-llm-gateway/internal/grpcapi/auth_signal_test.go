package grpcapi

// ADR-0058 E2.4c (#2362): each refusal of the gRPC client allowlist
// (Unauthenticated: no verified workload identity; PermissionDenied: an
// identity off the list) publishes one access.authn_failed with the socket
// peer's client key, folded per reason and key per second on the volume
// stream. The answer is unchanged and holds no signal state.

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

type authSignalKeys struct{ priv ed25519.PrivateKey }

func (k authSignalKeys) Sign(message []byte) (signalkeys.Signature, error) {
	return k.SignFramed(func(string) []byte { return message })
}

func (k authSignalKeys) SignFramed(frame func(string) []byte) (signalkeys.Signature, error) {
	return signalkeys.Signature{KeyID: "auth-test", Bytes: ed25519.Sign(k.priv, frame("auth-test"))}, nil
}

func (authSignalKeys) PublicKeys() ([]signalkeys.PublicKey, error) { return nil, nil }

type authCapture struct {
	mu   sync.Mutex
	msgs []*nats.Msg
}

func (c *authCapture) PublishSignal(_ context.Context, msg *nats.Msg) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, msg)
	return nil
}

func (c *authCapture) signals(t *testing.T) []signalpub.Signal {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]signalpub.Signal, 0, len(c.msgs))
	for _, m := range c.msgs {
		if !strings.HasPrefix(m.Subject, signalpub.VolumeSubjectPrefix) {
			t.Fatalf("published on %s, want the volume stream", m.Subject)
		}
		var s signalpub.Signal
		if err := json.Unmarshal(m.Data, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

var authFixedNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func authPublisher(capture *authCapture) *signalpub.Publisher {
	return signalpub.NewPublisher(signalpub.Config{
		Signer:    signalpub.New(authSignalKeys{priv: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}),
		Transport: func() signalpub.Transport { return capture },
		Clock:     func() time.Time { return authFixedNow }, FlushInterval: -1,
	})
}

func peerContext(addr string, cert *x509.Certificate) context.Context {
	tcp, _ := net.ResolveTCPAddr("tcp", addr)
	p := &peer.Peer{Addr: tcp}
	if cert != nil {
		p.AuthInfo = credentials.TLSInfo{State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}}}
	}
	return peer.NewContext(context.Background(), p)
}

func TestAllowlistRefusalsPublishTheirSignal(t *testing.T) {
	const method = "/elitea.gateway.v1.GatewayService/Invoke"
	for _, c := range []struct {
		name   string
		cert   *x509.Certificate
		code   codes.Code
		reason string
	}{
		{"no verified certificate", nil, codes.Unauthenticated, signalpub.EdgeReasonPeerUnverified},
		{"an identity off the list", &x509.Certificate{DNSNames: []string{"stranger.svc"}}, codes.PermissionDenied, signalpub.EdgeReasonPeerNotAllowed},
	} {
		t.Run(c.name, func(t *testing.T) {
			capture := &authCapture{}
			pub := authPublisher(capture)
			allow, err := ParseAllowlist("dns:elitea-main")
			if err != nil {
				t.Fatal(err)
			}
			allow = allow.WithSignals(pub)
			called := false
			handler := func(context.Context, any) (any, error) { called = true; return nil, nil }
			const n = 50
			for range n {
				_, err = allow.UnaryInterceptor()(peerContext("10.9.8.7:5555", c.cert), nil, &grpc.UnaryServerInfo{FullMethod: method}, handler)
				if status.Code(err) != c.code {
					t.Fatalf("code %v, want %v", status.Code(err), c.code)
				}
			}
			stream := func(any, grpc.ServerStream) error { called = true; return nil }
			err = allow.StreamInterceptor()(nil, fakeStream{ctx: peerContext("10.9.8.7:5555", c.cert)}, &grpc.StreamServerInfo{FullMethod: method}, stream)
			if status.Code(err) != c.code || called {
				t.Fatalf("stream: code %v, handler called %v", status.Code(err), called)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			pub.Stop(ctx)
			sigs := capture.signals(t)
			if len(sigs) != 1 {
				t.Fatalf("%d signals, want one folded message", len(sigs))
			}
			s := sigs[0]
			if s.Type != signalpub.TypeAuthnFailed || s.Count != n+1 || s.ClientKey != "10.9.8.7" || string(s.Route) != method ||
				!slices.Contains(s.Labels, signalpub.Label("plane:gateway_grpc")) ||
				!slices.Contains(s.Labels, signalpub.Label("reason:"+c.reason)) {
				t.Fatalf("signal %+v", s)
			}
			raw, _ := json.Marshal(s)
			if strings.Contains(string(raw), "stranger") {
				t.Fatal("the signal holds the peer's certificate identity")
			}
		})
	}
}

func TestAnAdmittedPeerPublishesNothing(t *testing.T) {
	capture := &authCapture{}
	pub := authPublisher(capture)
	allow, err := ParseAllowlist("dns:elitea-main")
	if err != nil {
		t.Fatal(err)
	}
	allow = allow.WithSignals(pub)
	cert := &x509.Certificate{DNSNames: []string{"elitea-main"}}
	if _, err := allow.UnaryInterceptor()(peerContext("10.9.8.7:5555", cert), nil, &grpc.UnaryServerInfo{FullMethod: "/x/y"},
		func(context.Context, any) (any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub.Stop(ctx)
	if got := capture.signals(t); len(got) != 0 {
		t.Fatalf("an admitted peer published %+v", got)
	}
}

// fakeStream is a server stream that only carries a context.
type fakeStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s fakeStream) Context() context.Context { return s.ctx }
