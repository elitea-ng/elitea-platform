package spi_test

// ADR-0058 E2.4d (#2363): every call the host refuses is offered as one
// access.authn_failed, with the reason, the gRPC method and the peer's
// address as the client key, and nothing a caller sent.

import (
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/securitysignalclient"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/echo"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi/spitest"
)

type recordingReporter struct {
	mu  sync.Mutex
	got []securitysignalclient.Signal
}

func (r *recordingReporter) Offer(s securitysignalclient.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, s)
}

func (r *recordingReporter) take() []securitysignalclient.Signal {
	r.mu.Lock()
	defer r.mu.Unlock()
	got := r.got
	r.got = nil
	return got
}

func reportingServer(t *testing.T, reporter spi.RefusalReporter) *spi.Server {
	t.Helper()
	return reportingServerWith(t, reporter, map[string]string{"ELITEA_ECHO_IDENTITY_SECRET": sharedSecret})
}

func reportingServerWith(t *testing.T, reporter spi.RefusalReporter, pairs map[string]string) *spi.Server {
	t.Helper()
	s, err := spi.SettingsFromEnv("ELITEA_ECHO_", env(pairs))
	if err != nil {
		t.Fatal(err)
	}
	server, err := spi.NewServer(s, echo.App(0), nil, spi.WithRefusalReporter(reporter))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	return server
}

func assertRefusal(t *testing.T, got []securitysignalclient.Signal, reason, method string, secrets ...string) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("%d signals, want 1: %+v", len(got), got)
	}
	s := got[0]
	if s.Type != "access.authn_failed" || s.Disposition != "rejected" ||
		!slices.Equal(s.Labels, []string{"reason:" + reason, "rpc:" + method}) ||
		s.ClientKey != "127.0.0.1" || !s.ProjectID.IsZero() || !s.ActorUserID.IsZero() || s.EventID != "" {
		t.Fatalf("signal %+v", s)
	}
	text := fmt.Sprintf("%#v", s)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("the signal holds %q: %s", secret, text)
		}
	}
}

func TestEveryRefusedCallGivesOneSignal(t *testing.T) {
	reporter := &recordingReporter{}
	l := spitest.Start(t, reportingServer(t, reporter))
	client := l.Provider()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const slots = "/elitea.subapp.v1.ProviderService/Slots"

	// Allowed, signed: no signal. Health unsigned: allowed, no signal.
	if _, err := client.Slots(signedContext(spi.Identity{ProjectID: "1", UserID: "7"}), &subappv1.SlotsRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Health(ctx, &subappv1.HealthRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := reporter.take(); len(got) != 0 {
		t.Fatalf("an admitted call gave signals: %+v", got)
	}

	// No signature.
	if _, err := client.Slots(ctx, &subappv1.SlotsRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal(err)
	}
	assertRefusal(t, reporter.take(), spi.RefusalIdentitySignatureMissing, slots)

	// A signature that does not verify (a forged project id under it).
	md := spi.IdentityMetadata(spi.Identity{ProjectID: "1", UserID: "7"}, []byte(sharedSecret))
	md.Set("x-elitea-project-id", "999")
	signature := md.Get(spi.HeaderSignature)[0]
	if _, err := client.Slots(metadata.NewOutgoingContext(ctx, md), &subappv1.SlotsRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal(err)
	}
	assertRefusal(t, reporter.take(), spi.RefusalIdentitySignatureInvalid, slots, signature, "999", sharedSecret)

	// A certificate the CA signed for a client the allowlist does not name.
	other := l.PKI.Leaf(t, "elitea-worker", x509.ExtKeyUsageClientAuth)
	conn := l.Dial(t, l.PKI.ClientTLS(other))
	if _, err := subappv1.NewProviderServiceClient(conn).Describe(signedContext(spi.Identity{ProjectID: "1"}), &subappv1.DescribeRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatal(err)
	}
	assertRefusal(t, reporter.take(), spi.RefusalPeerNotAllowed, "/elitea.subapp.v1.ProviderService/Describe", "elitea-worker", string(other.Certificate[0][:32]))
}

// A host with no identity secret (and no development flag) refuses every
// provider call; each refusal is a missing signature. Health still needs
// none.
func TestAHostWithNoIdentitySecretReportsEveryRefusal(t *testing.T) {
	reporter := &recordingReporter{}
	l := spitest.Start(t, reportingServerWith(t, reporter, map[string]string{spi.InsecureIdentityEnvVar: "false"}))
	ctx, cancel := context.WithTimeout(signedContext(spi.Identity{ProjectID: "1", UserID: "7"}), 10*time.Second)
	defer cancel()
	if _, err := l.Provider().Slots(ctx, &subappv1.SlotsRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatal(err)
	}
	assertRefusal(t, reporter.take(), spi.RefusalIdentitySignatureMissing, "/elitea.subapp.v1.ProviderService/Slots", sharedSecret)
	if _, err := l.Provider().Health(ctx, &subappv1.HealthRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := reporter.take(); len(got) != 0 {
		t.Fatalf("health gave signals: %+v", got)
	}
}

// A connection without a verified certificate cannot finish the handshake
// of the real listener; the authorisation still names it peer_unverified
// when a transport hands one over.
func TestACallWithoutAVerifiedCertificateIsPeerUnverified(t *testing.T) {
	reporter := &recordingReporter{}
	ctx := peer.NewContext(context.Background(), &peer.Peer{
		Addr:     &net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:3:4:5:6"), Port: 4433},
		AuthInfo: credentials.TLSInfo{},
	})
	err := spi.AuthorizeCall(ctx, "/elitea.subapp.v1.PlatformOperations/DeleteProject", []string{spitest.Caller}, reporter)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatal(err)
	}
	got := reporter.take()
	if len(got) != 1 || got[0].ClientKey != "2001:db8:1:2::/64" ||
		!slices.Equal(got[0].Labels, []string{"reason:peer_unverified", "rpc:/elitea.subapp.v1.PlatformOperations/DeleteProject"}) {
		t.Fatalf("signals %+v", got)
	}
	// A method name outside the label grammar is not copied.
	_ = spi.AuthorizeCall(ctx, "/x/y z", nil, reporter)
	if got := reporter.take(); len(got) != 1 || got[0].Labels[1] != "rpc:unknown" {
		t.Fatalf("signals %+v", got)
	}
}

// blockingSignals is Main's report service never answering.
type blockingSignals struct{ release chan struct{} }

func (b blockingSignals) Report(ctx context.Context, _ *securityv1.ReportRequestV1, _ ...grpc.CallOption) (*securityv1.ReportResponseV1, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return nil, status.Error(codes.Unavailable, "down")
}

// Refused calls never wait for Main: with a report service that never
// answers, 1 000 concurrent refused calls answer inside the deadline, the
// aggregator's table and the client's queue bound what is held, and the
// excess is dropped and counted.
func TestRefusedCallsNeverWaitForMain(t *testing.T) {
	block := blockingSignals{release: make(chan struct{})}
	defer close(block.release)
	client, err := securitysignalclient.New(securitysignalclient.Config{Client: block, QueueSize: 4, CallTimeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	aggregator := securitysignalclient.NewAggregator(client, securitysignalclient.AggregatorConfig{Size: securitysignalclient.MinAggregateSize, Tick: time.Millisecond})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_ = aggregator.Close(ctx)
		_ = client.Close(ctx)
	}()
	l := spitest.Start(t, reportingServer(t, aggregator))
	provider := l.Provider()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 1000)
	for range 1000 {
		wg.Go(func() {
			if _, err := provider.Slots(ctx, &subappv1.SlotsRequest{}); status.Code(err) != codes.Unauthenticated {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("a refused call answered %v", err)
	}
	if ctx.Err() != nil {
		t.Fatal("the refused calls did not answer inside the deadline")
	}
}
