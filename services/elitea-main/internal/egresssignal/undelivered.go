package egresssignal

// The egress proxy's count of signals it could not deliver
// (EgressAuditService.ReportUndeliveredSignals, ADR-0058 section 3, issue
// #3648). Main raises platform.signal_dropped from it
// (internal/securitysignal/egresssink).

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// Undelivered is one proxy process's report: per signal type, the
// cumulative count of signals it could not deliver, and the counts Main
// last acknowledged to it.
type Undelivered struct {
	// ProcessID names the proxy process (never stored in a signal).
	ProcessID string
	// Counts and Acknowledged are keyed by signal type; every count is at
	// least 0, and an acknowledged count is at most its count.
	Counts       map[refusalsignal.Type]int64
	Acknowledged map[refusalsignal.Type]int64
}

// UndeliveredStore records a report and raises what it adds. An error
// means nothing was recorded and the proxy reports again.
type UndeliveredStore interface {
	RecordUndelivered(ctx context.Context, report Undelivered) error
}

// ErrMalformedUndelivered is a report refused whole.
var ErrMalformedUndelivered = errors.New("the undelivered signal report is malformed")

// DecodeUndelivered checks a report: a valid process id, one entry per
// known type, counts from 0 to the signal count bound, and an
// acknowledged count only for a reported type and never above its count.
func DecodeUndelivered(request *runtimev1.ReportUndeliveredSignalsRequestV1) (Undelivered, error) {
	if request == nil || !validID(request.GetProcessId()) {
		return Undelivered{}, ErrMalformedUndelivered
	}
	counts, ok := undeliveredCounts(request.GetUndelivered())
	if !ok {
		return Undelivered{}, ErrMalformedUndelivered
	}
	acknowledged, ok := undeliveredCounts(request.GetAcknowledged())
	if !ok {
		return Undelivered{}, ErrMalformedUndelivered
	}
	for t, n := range acknowledged {
		if c, known := counts[t]; !known || n > c {
			return Undelivered{}, ErrMalformedUndelivered
		}
	}
	return Undelivered{ProcessID: request.GetProcessId(), Counts: counts, Acknowledged: acknowledged}, nil
}

func undeliveredCounts(entries []*runtimev1.EgressUndeliveredSignalsV1) (map[refusalsignal.Type]int64, bool) {
	out := make(map[refusalsignal.Type]int64, len(entries))
	for _, e := range entries {
		t := signalType(e.GetType())
		if t == "" || e.GetCount() < 0 || e.GetCount() > maxSignalCount {
			return nil, false
		}
		if _, seen := out[t]; seen {
			return nil, false
		}
		out[t] = e.GetCount()
	}
	return out, true
}
