package egresssignal

import (
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

func entry(t runtimev1.EgressSignalTypeV1, n int64) *runtimev1.EgressUndeliveredSignalsV1 {
	return &runtimev1.EgressUndeliveredSignalsV1{Type: t, Count: n}
}

const (
	hostRefusedV1 = runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED
	tokenV1       = runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID
)

func TestDecodeUndeliveredKeepsTheCountsByType(t *testing.T) {
	got, err := DecodeUndelivered(&runtimev1.ReportUndeliveredSignalsRequestV1{
		ProcessId:    "elitea-egress-proxy-a-0a1b2c",
		Undelivered:  []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, 7), entry(tokenV1, 0)},
		Acknowledged: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, 3)},
	})
	if err != nil || got.ProcessID != "elitea-egress-proxy-a-0a1b2c" || got.Counts[refusalsignal.HostRefused] != 7 ||
		got.Counts[refusalsignal.TokenInvalid] != 0 || len(got.Counts) != 2 || got.Acknowledged[refusalsignal.HostRefused] != 3 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestDecodeUndeliveredRefusesAMalformedReport(t *testing.T) {
	for name, request := range map[string]*runtimev1.ReportUndeliveredSignalsRequestV1{
		"nil":                nil,
		"no process":         {Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, 1)}},
		"a bad process id":   {ProcessId: "a b", Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, 1)}},
		"an unknown type":    {ProcessId: "p", Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{entry(0, 1)}},
		"a negative count":   {ProcessId: "p", Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, -1)}},
		"a huge count":       {ProcessId: "p", Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, maxSignalCount+1)}},
		"a repeated type":    {ProcessId: "p", Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, 1), entry(hostRefusedV1, 2)}},
		"an ack above":       {ProcessId: "p", Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, 1)}, Acknowledged: []*runtimev1.EgressUndeliveredSignalsV1{entry(hostRefusedV1, 2)}},
		"an ack of no count": {ProcessId: "p", Acknowledged: []*runtimev1.EgressUndeliveredSignalsV1{entry(tokenV1, 1)}},
	} {
		if _, err := DecodeUndelivered(request); !errors.Is(err, ErrMalformedUndelivered) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
