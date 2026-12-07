package egressaudit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

type capturedSignals struct {
	batches [][]Signal
	refuse  int
	err     error
}

func (c *capturedSignals) IngestEgressSignals(_ context.Context, signals []Signal) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	c.batches = append(c.batches, signals)
	return c.refuse, nil
}

func signalServer(t *testing.T, sink SignalIngester) *Server {
	t.Helper()
	server, err := NewServer(&captured{}, []string{"dns:elitea-egress-proxy"})
	if err != nil {
		t.Fatal(err)
	}
	if sink != nil {
		server.WithSignals(sink)
	}
	return server
}

var signalTime = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func hostRefused() *runtimev1.EgressSignalV1 {
	return &runtimev1.EgressSignalV1{
		EventId: uuid.NewString(), Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED,
		Reason: "host-not-allowed", Host: "evil.example", Port: 443, ExecutionId: "exec-1", ProjectId: 7,
		Count: 3, FirstSeenUnixMs: signalTime.UnixMilli(), LastSeenUnixMs: signalTime.Add(time.Second).UnixMilli(),
	}
}

func tokenInvalid() *runtimev1.EgressSignalV1 {
	return &runtimev1.EgressSignalV1{
		EventId: uuid.NewString(), Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID,
		Reason: "token-expired", Host: "example.com", ClientKey: "203.0.113.9",
		Count: 1, FirstSeenUnixMs: signalTime.UnixMilli(), LastSeenUnixMs: signalTime.UnixMilli(),
	}
}

func signalRequest(signals ...*runtimev1.EgressSignalV1) *runtimev1.ReportSignalsRequestV1 {
	return &runtimev1.ReportSignalsRequestV1{ReplicaId: "elitea-egress-proxy-6d9f-abcde", Signals: signals}
}

func TestReportSignalsMapsEachEntry(t *testing.T) {
	sink := &capturedSignals{}
	server := signalServer(t, sink)
	volume := hostRefused()
	volume.Type, volume.Reason = runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_VOLUME_LIMIT, "run-byte-limit"
	response, err := server.ReportSignals(peerContext("elitea-egress-proxy"), signalRequest(hostRefused(), volume, tokenInvalid()))
	if err != nil || response.GetAccepted() != 3 || response.GetRefused() != 0 {
		t.Fatalf("%v %v", response, err)
	}
	got := sink.batches[0]
	if got[0].Type != refusalsignal.HostRefused || got[0].ExecutionID != "exec-1" || got[0].ProjectID != 7 ||
		got[0].Host != "evil.example" || got[0].Port != 443 || got[0].ClientKey != "" || got[0].Count != 3 ||
		!got[0].FirstSeen.Equal(signalTime) || !got[0].LastSeen.Equal(signalTime.Add(time.Second)) {
		t.Fatalf("host refused: %+v", got[0])
	}
	if got[1].Type != refusalsignal.VolumeLimit || got[1].Reason != "run-byte-limit" {
		t.Fatalf("volume limit: %+v", got[1])
	}
	if got[2].Type != refusalsignal.TokenInvalid || got[2].ExecutionID != "" || got[2].ProjectID != 0 || got[2].ClientKey != "203.0.113.9" {
		t.Fatalf("token invalid: %+v", got[2])
	}
}

// A refused caller changes nothing: the ingester is never called.
func TestReportSignalsRefusesAnUnlistedCaller(t *testing.T) {
	sink := &capturedSignals{}
	server := signalServer(t, sink)
	if _, err := server.ReportSignals(context.Background(), signalRequest(hostRefused())); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no certificate: %v", err)
	}
	if _, err := server.ReportSignals(peerContext("elitea-agent-worker"), signalRequest(hostRefused())); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another workload: %v", err)
	}
	if len(sink.batches) != 0 {
		t.Fatal("a refused caller reached the ingester")
	}
}

func TestReportSignalsRefusesMalformedEntriesOneByOne(t *testing.T) {
	sink := &capturedSignals{}
	server := signalServer(t, sink)
	duplicate := hostRefused()
	bad := map[string]func(*runtimev1.EgressSignalV1){
		"no event id":         func(s *runtimev1.EgressSignalV1) { s.EventId = "" },
		"an unknown reason":   func(s *runtimev1.EgressSignalV1) { s.Reason = "because" },
		"a reason of a type":  func(s *runtimev1.EgressSignalV1) { s.Reason = "token-expired" },
		"no type":             func(s *runtimev1.EgressSignalV1) { s.Type = 0 },
		"no count":            func(s *runtimev1.EgressSignalV1) { s.Count = 0 },
		"a window backwards":  func(s *runtimev1.EgressSignalV1) { s.LastSeenUnixMs = s.FirstSeenUnixMs - 1 },
		"a run without a key": func(s *runtimev1.EgressSignalV1) { s.ExecutionId, s.ProjectId = "", 0 },
		"a run and a key":     func(s *runtimev1.EgressSignalV1) { s.ClientKey = "203.0.113.9" },
		"a run and no project": func(s *runtimev1.EgressSignalV1) {
			s.ProjectId = 0
		},
		"a port past 65535": func(s *runtimev1.EgressSignalV1) { s.Port = 70000 },
	}
	entries := []*runtimev1.EgressSignalV1{duplicate, duplicate}
	for _, mutate := range bad {
		entry := hostRefused()
		mutate(entry)
		entries = append(entries, entry)
	}
	tokenWithRun := tokenInvalid()
	tokenWithRun.ExecutionId, tokenWithRun.ProjectId = "exec-1", 7
	wideKey := tokenInvalid()
	wideKey.ClientKey = "2001:db8::/48"
	entries = append(entries, tokenWithRun, wideKey)
	response, err := server.ReportSignals(peerContext("elitea-egress-proxy"), signalRequest(entries...))
	if err != nil {
		t.Fatal(err)
	}
	want := len(entries) - 1
	if response.GetAccepted() != 1 || int(response.GetRefused()) != want || len(sink.batches[0]) != 1 {
		t.Fatalf("%v, %d reached the ingester", response, len(sink.batches[0]))
	}
	// A host that is not printable text is left out; the signal stays.
	odd := hostRefused()
	odd.Host = "a b"
	if _, err := server.ReportSignals(peerContext("elitea-egress-proxy"), signalRequest(odd)); err != nil || sink.batches[1][0].Host != "" {
		t.Fatalf("%v %+v", err, sink.batches)
	}
}

func TestReportSignalsRequestBounds(t *testing.T) {
	server := signalServer(t, &capturedSignals{})
	ctx := peerContext("elitea-egress-proxy")
	if _, err := server.ReportSignals(ctx, &runtimev1.ReportSignalsRequestV1{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("no replica: %v", err)
	}
	var many []*runtimev1.EgressSignalV1
	for range maxSignals + 1 {
		many = append(many, hostRefused())
	}
	if _, err := server.ReportSignals(ctx, signalRequest(many...)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("too many: %v", err)
	}
	if _, err := signalServer(t, nil).ReportSignals(ctx, signalRequest(hostRefused())); status.Code(err) != codes.Unimplemented {
		t.Fatalf("no ingester: %v", err)
	}
	failing := signalServer(t, &capturedSignals{err: errors.New("database down")})
	if _, err := failing.ReportSignals(ctx, signalRequest(hostRefused())); status.Code(err) != codes.Unavailable {
		t.Fatalf("a store failure: %v", err)
	}
}

func TestClientKeyForms(t *testing.T) {
	for text, ok := range map[string]bool{
		"203.0.113.9":       true,
		"2001:db8:1:2::/64": true,
		"2001:db8::1":       false,
		"2001:db8::1/64":    false,
		"203.0.113.0/24":    false,
		"":                  false,
		"unknown":           false,
	} {
		if _, got := clientKey(text); got != ok {
			t.Errorf("%q: %v", text, got)
		}
	}
}
