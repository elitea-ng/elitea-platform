package securitysignal

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
)

const caller = "elitea-subapp-callback"

var now = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// recorder is the fake ingester: it records what it is offered and answers
// err.
type recorder struct {
	batches [][]Signal
	err     error
}

func (r *recorder) Report(_ context.Context, signals []Signal) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	r.batches = append(r.batches, signals)
	return len(signals), nil
}

func peerContext(dnsNames ...string) context.Context {
	certificate := &x509.Certificate{DNSNames: dnsNames}
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{certificate}}},
	}})
}

func newServer(t *testing.T, ingester Ingester) (*Server, *sdkmetric.ManualReader) {
	t.Helper()
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + caller})
	if err != nil {
		t.Fatal(err)
	}
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	server, err := NewServer(Config{Ingester: ingester, Clients: clients, Meter: provider.Meter("t"), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return server, reader
}

// refusals reads the refusal counter: reason -> count, and every attribute
// key it carries (so a test can assert nothing but the reason is a label).
func refusals(t *testing.T, reader *sdkmetric.ManualReader) (map[string]int64, map[string]bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out, keys := map[string]int64{}, map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricRefused {
				continue
			}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				for _, kv := range p.Attributes.ToSlice() {
					keys[string(kv.Key)] = true
				}
				reason, _ := p.Attributes.Value("reason")
				out[reason.AsString()] += p.Value
			}
		}
	}
	return out, keys
}

func valid() *securityv1.ReportedSignalV1 {
	return &securityv1.ReportedSignalV1{
		EventId: "6f1c2a1e-6c1b-4a8e-9a55-0b8f2b1e7c11", Type: "access.authn_failed", Disposition: "rejected",
		OccurredAtUnixMs: now.Add(-time.Minute).UnixMilli(),
		Labels:           []string{"reason:peer_not_allowed", "rpc:/elitea.subapp.v1.ProviderService/Call"},
		ClientKey:        "203.0.113.9",
	}
}

func request(signals ...*securityv1.ReportedSignalV1) *securityv1.ReportRequestV1 {
	return &securityv1.ReportRequestV1{Signals: signals}
}

// A caller without an allowed workload identity is refused, and nothing is
// written.
func TestCallerWithoutAnAllowedIdentityIsRefused(t *testing.T) {
	ingester := &recorder{}
	server, reader := newServer(t, ingester)
	if _, err := server.Report(context.Background(), request(valid())); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no certificate: %v, want Unauthenticated", err)
	}
	if _, err := server.Report(peerContext("elitea-deepwiki-other"), request(valid())); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a certificate off the list: %v, want PermissionDenied", err)
	}
	if len(ingester.batches) != 0 {
		t.Fatalf("a refused caller reached the ingester: %v", ingester.batches)
	}
	got, _ := refusals(t, reader)
	if got[ReasonUnauthenticated] != 1 || got[ReasonNotAllowed] != 1 {
		t.Fatalf("refusals counted %v", got)
	}
	response, err := server.Report(peerContext(caller), request(valid()))
	if err != nil || response.GetAccepted() != 1 || len(ingester.batches) != 1 {
		t.Fatalf("the allowed caller: %v %v", response, err)
	}
	s := ingester.batches[0][0]
	if s.Type != "access.authn_failed" || s.ClientKey != "203.0.113.9" || s.Count != 1 || !s.OccurredAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("the signal reached the ingester as %+v", s)
	}
}

// Every refusal is InvalidArgument, counted with its bounded reason, and
// offers nothing to the ingester.
func TestOutOfBoundsSignalsAreRefused(t *testing.T) {
	long := strings.Repeat("a", MaxLabelBytes+1)
	many := make([]string, MaxLabels+1)
	for i := range many {
		many[i] = "l"
	}
	cases := []struct {
		name   string
		reason string
		mutate func(*securityv1.ReportedSignalV1)
	}{
		{"an over-long label", ReasonLabel, func(s *securityv1.ReportedSignalV1) { s.Labels = []string{long} }},
		{"a label with a line break", ReasonLabel, func(s *securityv1.ReportedSignalV1) { s.Labels = []string{"a\nb"} }},
		{"a label with an export separator", ReasonLabel, func(s *securityv1.ReportedSignalV1) { s.Labels = []string{"a=b"} }},
		{"a label with a trailing space", ReasonLabel, func(s *securityv1.ReportedSignalV1) { s.Labels = []string{"ab "} }},
		{"a non-ASCII label", ReasonLabel, func(s *securityv1.ReportedSignalV1) { s.Labels = []string{"pаypal"} }},
		{"too many labels", ReasonLabel, func(s *securityv1.ReportedSignalV1) { s.Labels = many }},
		{"an unknown type", ReasonType, func(s *securityv1.ReportedSignalV1) { s.Type = "access.made_up" }},
		{"a Main-only type", ReasonType, func(s *securityv1.ReportedSignalV1) { s.Type = "admin.access.changed" }},
		{"a derived type", ReasonType, func(s *securityv1.ReportedSignalV1) { s.Type = "derived.admin_membership_spread" }},
		{"a Main-only platform type", ReasonType, func(s *securityv1.ReportedSignalV1) { s.Type = "platform.signal_dropped" }},
		{"an over-long type", ReasonType, func(s *securityv1.ReportedSignalV1) { s.Type = strings.Repeat("a", MaxTypeBytes+1) }},
		{"a disposition the type cannot have", ReasonDisposition, func(s *securityv1.ReportedSignalV1) { s.Disposition = "blocked" }},
		{"no event id", ReasonEventID, func(s *securityv1.ReportedSignalV1) { s.EventId = "" }},
		{"an event id that is not a UUID", ReasonEventID, func(s *securityv1.ReportedSignalV1) { s.EventId = "event-1" }},
		{"the nil event id", ReasonEventID, func(s *securityv1.ReportedSignalV1) { s.EventId = "00000000-0000-0000-0000-000000000000" }},
		{"no time", ReasonTime, func(s *securityv1.ReportedSignalV1) { s.OccurredAtUnixMs = 0 }},
		{"older than an hour", ReasonTime, func(s *securityv1.ReportedSignalV1) {
			s.OccurredAtUnixMs = now.Add(-MaxAge - time.Second).UnixMilli()
		}},
		{"more than five minutes ahead", ReasonTime, func(s *securityv1.ReportedSignalV1) {
			s.OccurredAtUnixMs = now.Add(MaxClockAhead + time.Second).UnixMilli()
		}},
		{"a number as the project", ReasonProject, func(s *securityv1.ReportedSignalV1) { s.ProjectId = "-1" }},
		{"a number as the person", ReasonActor, func(s *securityv1.ReportedSignalV1) { s.ActorUserId = "4" }},
		{"a person in upper case", ReasonActor, func(s *securityv1.ReportedSignalV1) { s.ActorUserId = "0000000A-0000-0000-0000-000000000004" }},
		{"the nil person", ReasonActor, func(s *securityv1.ReportedSignalV1) { s.ActorUserId = "00000000-0000-0000-0000-000000000000" }},
		{"a client key that is not an address", ReasonClientKey, func(s *securityv1.ReportedSignalV1) { s.ClientKey = "alice@example.com" }},
		{"a full IPv6 address as client key", ReasonClientKey, func(s *securityv1.ReportedSignalV1) { s.ClientKey = "2001:db8::1" }},
		{"an IPv6 prefix that is neither a /64 nor a /48", ReasonClientKey, func(s *securityv1.ReportedSignalV1) { s.ClientKey = "2001:db8::/56" }},
		{"a client key on a type that is not access.*", ReasonClientKey, func(s *securityv1.ReportedSignalV1) {
			s.Type, s.Disposition = "egress.host_refused", "blocked"
		}},
		{"a negative count", ReasonCount, func(s *securityv1.ReportedSignalV1) { s.Count = -1 }},
		{"a count above the bound", ReasonCount, func(s *securityv1.ReportedSignalV1) {
			s.Count, s.FirstSeenUnixMs = MaxCount+1, now.Add(-time.Minute).UnixMilli()
		}},
		{"a summary without its first occurrence", ReasonCount, func(s *securityv1.ReportedSignalV1) { s.Count = 3 }},
		{"a summary that starts after it ends", ReasonCount, func(s *securityv1.ReportedSignalV1) {
			s.Count, s.FirstSeenUnixMs = 3, now.UnixMilli()
		}},
		{"a summary that starts too long ago", ReasonCount, func(s *securityv1.ReportedSignalV1) {
			s.Count, s.FirstSeenUnixMs = 3, now.Add(-2*time.Hour).UnixMilli()
		}},
		{"a single occurrence with a first occurrence", ReasonCount, func(s *securityv1.ReportedSignalV1) {
			s.FirstSeenUnixMs = now.Add(-time.Minute).UnixMilli()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ingester := &recorder{}
			server, reader := newServer(t, ingester)
			bad := valid()
			c.mutate(bad)
			other := valid()
			other.EventId = "0d6f2b8e-3c55-4e57-8f1a-2b8d3a9c4e10"
			_, err := server.Report(peerContext(caller), request(other, bad))
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("%s: %v, want InvalidArgument", c.name, err)
			}
			if len(ingester.batches) != 0 {
				t.Fatal("a refused batch reached the ingester")
			}
			got, keys := refusals(t, reader)
			if got[c.reason] != 1 || len(got) != 1 {
				t.Fatalf("counted %v, want one %q", got, c.reason)
			}
			if len(keys) != 1 || !keys["reason"] {
				t.Fatalf("the counter carries attributes %v; only the reason may be a label", keys)
			}
			if msg := status.Convert(err).Message(); strings.Contains(msg, bad.GetEventId()) && bad.GetEventId() != "" ||
				(bad.GetClientKey() != "" && strings.Contains(msg, bad.GetClientKey())) {
				t.Fatalf("the answer repeats a request value: %q", msg)
			}
		})
	}
}

// An event id in another spelling is the same event: it reaches the
// ingester in canonical form, and two spellings in one batch are one id.
func TestEventIDIsCanonical(t *testing.T) {
	ingester := &recorder{}
	server, _ := newServer(t, ingester)
	upper := valid()
	upper.EventId = strings.ToUpper(upper.EventId)
	if _, err := server.Report(peerContext(caller), request(upper)); err != nil {
		t.Fatal(err)
	}
	if got := ingester.batches[0][0].EventID; got != valid().EventId {
		t.Fatalf("event id reached the ingester as %q", got)
	}
	if _, err := server.Report(peerContext(caller), request(valid(), upper)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("one event id in two spellings: %v", err)
	}
}

func TestBatchBounds(t *testing.T) {
	ingester := &recorder{}
	server, reader := newServer(t, ingester)
	if _, err := server.Report(peerContext(caller), request()); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("an empty batch: %v", err)
	}
	batch := make([]*securityv1.ReportedSignalV1, MaxSignals+1)
	for i := range batch {
		batch[i] = valid()
		batch[i].EventId = eventID(i)
	}
	if _, err := server.Report(peerContext(caller), request(batch...)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a batch of %d: %v", len(batch), err)
	}
	duplicate := valid()
	if _, err := server.Report(peerContext(caller), request(valid(), duplicate)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("one event id twice in a batch: %v", err)
	}
	got, _ := refusals(t, reader)
	if got[ReasonBatch] != 2 || got[ReasonDuplicate] != 1 || len(ingester.batches) != 0 {
		t.Fatalf("counted %v, offered %d batches", got, len(ingester.batches))
	}
	response, err := server.Report(peerContext(caller), request(batch[:MaxSignals]...))
	if err != nil || response.GetAccepted() != MaxSignals {
		t.Fatalf("a batch of %d: %v %v", MaxSignals, response, err)
	}
}

func TestSummaryAndEdges(t *testing.T) {
	ingester := &recorder{}
	server, _ := newServer(t, ingester)
	summary := valid()
	summary.Count, summary.FirstSeenUnixMs = 40, now.Add(-30*time.Minute).UnixMilli()
	edge := valid()
	edge.EventId = eventID(7)
	edge.OccurredAtUnixMs = now.Add(-MaxAge).UnixMilli()
	edge.ClientKey = "2001:db8:1:2::/64"
	edge.Labels = []string{strings.Repeat("a", MaxLabelBytes), "kind:x (y) #1+2/3"}
	host := &securityv1.ReportedSignalV1{
		EventId: eventID(8), Type: "egress.host_refused", Disposition: "blocked",
		OccurredAtUnixMs: now.Add(MaxClockAhead).UnixMilli(), ProjectId: "00000000-0000-0000-0000-000000000012", ActorUserId: "00000000-0000-0000-0000-000000000005",
	}
	if _, err := server.Report(peerContext(caller), request(summary, edge, host)); err != nil {
		t.Fatal(err)
	}
	got := ingester.batches[0]
	if got[0].Count != 40 || !got[0].FirstSeen.Equal(now.Add(-30*time.Minute)) {
		t.Fatalf("summary: %+v", got[0])
	}
	if got[2].ProjectID != objectids.ProjectIDFromTestNumber(12) || got[2].ActorUserID != objectids.UserIDFromTestNumber(5) || got[2].ClientKey != "" {
		t.Fatalf("host signal: %+v", got[2])
	}
}

// The ingester's answers: a refusal is InvalidArgument with its reason, any
// other failure Unavailable (the reporter retries).
func TestIngesterAnswers(t *testing.T) {
	for _, c := range []struct {
		err    error
		code   codes.Code
		reason string
	}{
		{&RefusedError{Reason: ReasonProject}, codes.InvalidArgument, ReasonProject},
		{ErrUnavailable, codes.Unavailable, ReasonUnavailable},
		{errors.New("database down"), codes.Unavailable, ReasonUnavailable},
	} {
		server, reader := newServer(t, &recorder{err: c.err})
		_, err := server.Report(peerContext(caller), request(valid()))
		if status.Code(err) != c.code {
			t.Fatalf("%v: %v, want %s", c.err, err, c.code)
		}
		if strings.Contains(status.Convert(err).Message(), "database down") {
			t.Fatal("an internal error reached the reporter")
		}
		if got, _ := refusals(t, reader); got[c.reason] != 1 {
			t.Fatalf("%v: counted %v", c.err, got)
		}
	}
}

func TestNewServerRefusesAnEmptyAllowlist(t *testing.T) {
	if _, err := NewServer(Config{Ingester: &recorder{}}); err == nil {
		t.Fatal("a server nobody may call was built")
	}
	clients, _ := grpcauth.NewAllowlist([]string{"dns:x"})
	if _, err := NewServer(Config{Clients: clients}); err == nil {
		t.Fatal("a server without an ingester was built")
	}
}

func TestPlatformServiceNamesTheService(t *testing.T) {
	server, _ := newServer(t, &recorder{})
	service := server.PlatformService()
	if service.Name != "elitea.security.v1.SecuritySignalService" || !service.Clients.Allows("dns:"+caller) {
		t.Fatalf("platform service %+v", service)
	}
}

func eventID(i int) string { return fmt.Sprintf("6f1c2a1e-6c1b-4a8e-9a55-%012d", i) }
