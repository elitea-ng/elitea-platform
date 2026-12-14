package egressaudit

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/egresssignal"
)

type capturedUndelivered struct {
	reports []egresssignal.Undelivered
	err     error
}

func (c *capturedUndelivered) RecordUndelivered(_ context.Context, report egresssignal.Undelivered) error {
	if c.err != nil {
		return c.err
	}
	c.reports = append(c.reports, report)
	return nil
}

func undeliveredRequest(n int64) *runtimev1.ReportUndeliveredSignalsRequestV1 {
	return &runtimev1.ReportUndeliveredSignalsRequestV1{
		ProcessId: "elitea-egress-proxy-6d9f-abcde-0a1b2c3d4e5f",
		Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{{
			Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED, Count: n,
		}},
	}
}

func undeliveredServer(t *testing.T, store egresssignal.UndeliveredStore) *Server {
	t.Helper()
	server := signalServer(t, nil)
	if store != nil {
		server.WithUndelivered(store)
	}
	return server
}

func TestReportUndeliveredSignalsReachesTheStore(t *testing.T) {
	store := &capturedUndelivered{}
	if _, err := undeliveredServer(t, store).ReportUndeliveredSignals(peerContext("elitea-egress-proxy"), undeliveredRequest(4)); err != nil {
		t.Fatal(err)
	}
	if len(store.reports) != 1 || store.reports[0].Counts[refusalsignal.HostRefused] != 4 {
		t.Fatalf("%+v", store.reports)
	}
}

func TestReportUndeliveredSignalsAnswers(t *testing.T) {
	store := &capturedUndelivered{}
	server := undeliveredServer(t, store)
	if _, err := server.ReportUndeliveredSignals(context.Background(), undeliveredRequest(1)); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no certificate: %v", err)
	}
	if _, err := server.ReportUndeliveredSignals(peerContext("elitea-agent-worker"), undeliveredRequest(1)); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another workload: %v", err)
	}
	ctx := peerContext("elitea-egress-proxy")
	if _, err := server.ReportUndeliveredSignals(ctx, undeliveredRequest(-1)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a negative count: %v", err)
	}
	if len(store.reports) != 0 {
		t.Fatal("a refused report reached the store")
	}
	if _, err := undeliveredServer(t, nil).ReportUndeliveredSignals(ctx, undeliveredRequest(1)); status.Code(err) != codes.Unimplemented {
		t.Fatalf("no store: %v", err)
	}
	failing := undeliveredServer(t, &capturedUndelivered{err: errors.New("database down")})
	if _, err := failing.ReportUndeliveredSignals(ctx, undeliveredRequest(1)); status.Code(err) != codes.Unavailable {
		t.Fatalf("a store failure: %v", err)
	}
}
