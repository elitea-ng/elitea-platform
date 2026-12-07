// Package egresssignal decodes the egress proxy's refusal signals
// (EgressAuditService.ReportSignals, ADR-0058 section 3, story E3.6, issue
// #2376) into validated values, and names the store they go to.
//
// It sits below both sides: the service on the internal listener
// (internal/transport/runtimegrpc/egressaudit) decodes with it and hands the
// result to a Store; the composition root's store
// (internal/securitysignal/egresssink) implements Store. This package imports
// neither the ledger nor the transport, so the no-content journey
// (internal/securitysignal/signaltest) can run the same decoding without
// pulling in the gRPC server's dependencies.
//
// The proxy is a trusted workload: its client certificate identity is the
// one ReportRunSummary admits, and the execution and project come from a run
// token it verified. A signal whose run is unknown (a token refusal, or a
// refusal before the token was read) names no project and carries the
// client key instead; it lands in the platform partition.
package egresssignal

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// Bounds of one ReportSignals request and of its fields.
const (
	MaxSignals      = 256
	maxSignalCount  = 1 << 40
	maxClientKeyLen = 64
	maxIDBytes      = 128
	maxHostBytes    = 253 + 2 // a bracketed IPv6 literal fits
)

// Signal is one validated egress proxy signal.
type Signal struct {
	EventID string
	Type    refusalsignal.Type
	// Reason is one of the proxy's policy refusal reasons
	// (refusalsignal.TypeOf).
	Reason string
	// Host is the refused host the client asked for; empty when it is not
	// a printable host text of at most 255 bytes (ingest applies the host
	// grammar). Port is 0 when unknown.
	Host string
	Port int
	// ExecutionID and ProjectID come from the run token the proxy verified;
	// empty and 0 for a signal whose run is unknown, which has a ClientKey.
	ExecutionID string
	ProjectID   int64
	ClientKey   string
	Count       int64
	FirstSeen   time.Time
	LastSeen    time.Time
}

// Store stores signals. It answers how many it refused one by one (stored
// nothing of them); the rest are stored. An error means nothing was stored
// and the proxy may retry: ErrUnavailable, or any other error.
type Store interface {
	IngestEgressSignals(ctx context.Context, signals []Signal) (refused int, err error)
}

// ErrUnavailable is a batch that could not be stored now (no deployment key
// yet, a database failure).
var ErrUnavailable = errors.New("egress signals cannot be stored now")

// ErrMalformedRequest is a request that is refused whole: no valid replica
// id, or more than MaxSignals signals.
var ErrMalformedRequest = errors.New("the egress signal request is malformed")

// Decode checks a request and its signals. A malformed signal, or a repeated
// event id, is left out and counted in junk; a malformed request is
// ErrMalformedRequest.
func Decode(request *runtimev1.ReportSignalsRequestV1) (signals []Signal, junk int, err error) {
	switch {
	case request == nil || !validID(request.GetReplicaId()):
		return nil, 0, ErrMalformedRequest
	case len(request.GetSignals()) > MaxSignals:
		return nil, 0, ErrMalformedRequest
	}
	signals = make([]Signal, 0, len(request.GetSignals()))
	seen := map[string]bool{}
	for _, entry := range request.GetSignals() {
		signal, ok := decodeSignal(entry)
		if !ok || seen[signal.EventID] {
			junk++
			continue
		}
		seen[signal.EventID] = true
		signals = append(signals, signal)
	}
	return signals, junk, nil
}

// decodeSignal checks one entry: a known type with a reason of that type, a
// UUID event id, a count and a window, and either a verified run (with no
// client key) or a client key (with no run).
func decodeSignal(e *runtimev1.EgressSignalV1) (Signal, bool) {
	id, err := uuid.Parse(e.GetEventId())
	if err != nil || id == uuid.Nil || id.String() != e.GetEventId() {
		return Signal{}, false
	}
	want, ok := refusalsignal.TypeOf(e.GetReason())
	if !ok || signalType(e.GetType()) != want {
		return Signal{}, false
	}
	if e.GetCount() < 1 || e.GetCount() > maxSignalCount || e.GetPort() > 65535 {
		return Signal{}, false
	}
	first, last := time.UnixMilli(e.GetFirstSeenUnixMs()).UTC(), time.UnixMilli(e.GetLastSeenUnixMs()).UTC()
	if e.GetFirstSeenUnixMs() <= 0 || last.Before(first) {
		return Signal{}, false
	}
	signal := Signal{
		EventID: e.GetEventId(), Type: want, Reason: e.GetReason(), Port: int(e.GetPort()),
		Count: e.GetCount(), FirstSeen: first, LastSeen: last,
	}
	if validText(e.GetHost(), maxHostBytes) {
		signal.Host = e.GetHost()
	}
	runKnown := e.GetExecutionId() != "" || e.GetProjectId() != 0
	switch {
	case runKnown && want == refusalsignal.TokenInvalid:
		// A token refusal never has a verified run.
		return Signal{}, false
	case runKnown:
		if !validID(e.GetExecutionId()) || e.GetProjectId() <= 0 || e.GetClientKey() != "" {
			return Signal{}, false
		}
		signal.ExecutionID, signal.ProjectID = e.GetExecutionId(), e.GetProjectId()
	default:
		key, ok := ClientKey(e.GetClientKey())
		if !ok {
			return Signal{}, false
		}
		signal.ClientKey = key
	}
	return signal, true
}

// ClientKey accepts the proxy's client key forms: an IPv4 address, or an
// IPv6 /64 prefix, in canonical text.
func ClientKey(text string) (string, bool) {
	if text == "" || len(text) > maxClientKeyLen {
		return "", false
	}
	if a, err := netip.ParseAddr(text); err == nil && a.Is4() && a.String() == text {
		return text, true
	}
	if p, err := netip.ParsePrefix(text); err == nil && p.Addr().Is6() && p.Bits() == 64 && p.Masked() == p && p.String() == text {
		return text, true
	}
	return "", false
}

func signalType(t runtimev1.EgressSignalTypeV1) refusalsignal.Type {
	switch t {
	case runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED:
		return refusalsignal.HostRefused
	case runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_VOLUME_LIMIT:
		return refusalsignal.VolumeLimit
	case runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID:
		return refusalsignal.TokenInvalid
	}
	return ""
}

// validID is the id grammar of the egress audit service.
func validID(id string) bool {
	if id == "" || len(id) > maxIDBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func validText(text string, limit int) bool {
	if text == "" || len(text) > limit {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] <= ' ' || text[i] >= 0x7f {
			return false
		}
	}
	return true
}
