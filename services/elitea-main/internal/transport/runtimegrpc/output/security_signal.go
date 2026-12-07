package output

// The worker's security signal frame (ADR-0058 section 4, "The worker
// path"; story E3.1, issue #2369).
//
// A SecuritySignalV1 frame rides the output stream but is not run state:
//   - it has its own logical stream "<execution_id>:<generation>:signals"
//     and its own sequence, so it never consumes a run-stream sequence, and
//     the committed-sequence and terminal rules of run frames do not apply;
//   - it names the lease under which the worker saw the event, and Main
//     accepts it from the workload identity that really held that lease,
//     also after the lease ended (stored with attribution stale_lease). Only
//     a lease that was never issued to this workload for this execution is
//     refused, and then nothing is written;
//   - a signal that ingest refuses (it does not fit the registry or the
//     worker's types) is counted by ingest and the frame is acknowledged
//     all the same; a malformed frame, or one that names a lease never
//     issued to this workload, gets a non-retryable rejection ack and
//     nothing is written. Neither ends the stream: a signal is advisory and
//     must never cost the run its output channel. Only a retryable failure
//     (the store is unavailable) ends the stream, so the worker reconnects
//     and resends.
//
// The store (runtimesignal.WorkerSignalStore) is set by the composition
// root; this package never imports internal/securitysignal. Without a store
// a signal frame is refused as a protocol violation.

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

// Bounds of a signal frame's strings (the durable-message rule): each
// string field of SecuritySignalV1 is one of these grammars, never free
// text (securitySignalStringGrammar, checked by reflection in the tests).
const (
	maxSignalLabels     = 16
	maxSignalLabelBytes = 128
	maxSignalTypeBytes  = 128
	maxSignalWordBytes  = 32
	// A host and a name become the labels host:<host>, tool:<name> and
	// toolkit:<name> (securitysignal.DeriveWorkerSignal), which must fit the
	// ledger's 128-byte label: each bound leaves room for its prefix.
	maxSignalHostBytes    = maxSignalLabelBytes - len("host:")
	maxSignalToolBytes    = maxSignalLabelBytes - len("tool:")
	maxSignalToolkitBytes = maxSignalLabelBytes - len("toolkit:")
	signalStreamSuffix    = ":signals"
	maxSignalFutureClock  = 5 * time.Minute
	// maxSignalAge bounds how far back a signal may be dated. A frame that
	// is older (also one sent long after its lease ended) is kept at Main's
	// receipt time, so it cannot be backdated out of the coalescing window,
	// a rule's window or the retention horizon.
	maxSignalAge = 24 * time.Hour
)

// errInvalidSecuritySignal is a malformed signal frame.
var errInvalidSecuritySignal = errors.New("invalid security signal output frame")

// WithSecuritySignals gives the server the store of the worker's security
// signals (ADR-0058 E3.1). Nil refuses every signal frame.
func (s *Server) WithSecuritySignals(store runtimesignal.WorkerSignalStore) *Server {
	s.signals = store
	return s
}

// isSecuritySignalFrame reports a frame that claims to be a signal: by its
// event type or by its payload. Either one routes it here, so a signal
// payload under a run event type (or the reverse) is refused here and never
// reaches the run-state ingest.
func isSecuritySignalFrame(message *runtimev1.ExecutionOutputFrameV1) bool {
	return message.GetEventType() == runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_SECURITY_SIGNAL ||
		message.GetSecuritySignal() != nil
}

// publishSecuritySignal stores one signal frame and acknowledges it. done
// is true when the stream ends: only after a retryable failure. A
// non-retryable refusal is acknowledged and the stream goes on.
func (s *Server) publishSecuritySignal(
	ctx context.Context,
	stream grpc.BidiStreamingServer[runtimev1.ExecutionOutputFrameV1, runtimev1.ExecutionOutputAckV1],
	message *runtimev1.ExecutionOutputFrameV1,
	workloadIdentity string,
) (done bool, err error) {
	signal, err := s.securitySignalFrame(message, workloadIdentity)
	if err == nil && s.signals == nil {
		err = errInvalidSecuritySignal
	}
	var outcome runtimesignal.WorkerSignalOutcome
	if err == nil {
		outcome, err = s.signals.StoreWorkerSignal(ctx, signal)
	}
	if err != nil {
		code, safeMessage, retryable := securitySignalError(err)
		faults.Log(ctx, slog.Default(), slog.LevelWarn, faults.New(
			faults.OutputFrameRejected,
			err,
			appendOutputTraceAttrs(ctx,
				slog.String("execution_id", message.GetIdentity().GetExecutionId()),
				slog.Uint64("generation", message.GetIdentity().GetGeneration()),
				slog.String("event_type", message.GetEventType().String()),
				slog.Uint64("sequence", message.GetSequence()),
				slog.String("error_code", code.String()),
				slog.Bool("retryable", retryable),
			)...,
		))
		return retryable, stream.Send(rejectionAck(message, code, safeMessage, retryable))
	}
	if outcome.Refused {
		slog.Default().LogAttrs(ctx, slog.LevelWarn, "A worker security signal was refused by ingest and counted; the frame is acknowledged",
			appendOutputTraceAttrs(ctx,
				slog.String("execution_id", signal.ExecutionID),
				slog.Uint64("sequence", message.GetSequence()),
			)...)
	}
	return false, stream.Send(&runtimev1.ExecutionOutputAckV1{
		StreamId:                    message.GetStreamId(),
		Identity:                    proto.Clone(message.GetIdentity()).(*runtimev1.ExecutionIdentityV1),
		Fence:                       proto.Clone(message.GetFence()).(*runtimev1.ExecutionFenceV1),
		CommittedContiguousSequence: message.GetSequence(),
		ClaimHandoffWatermark:       message.GetClaimHandoffWatermark(),
		CreditFrames:                s.config.CreditFrames,
		CreditBytes:                 s.config.CreditBytes,
		DesiredState:                runtimev1.DesiredExecutionStateV1_DESIRED_EXECUTION_STATE_V1_RUNNING,
	})
}

// securitySignalError maps a refused signal frame to its acknowledgement.
func securitySignalError(err error) (runtimev1.RuntimeErrorCodeV1, string, bool) {
	switch {
	case errors.Is(err, runtimesignal.ErrLeaseNotIssued):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The signal frame names a lease that was not issued to this workload.", false
	case errors.Is(err, errInvalidSecuritySignal):
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION, "The signal frame is malformed.", false
	}
	return safeOutputError(err)
}

// securitySignalFrame checks a signal frame's shape and reads it. It reads
// the lease the frame names and leaves its check to the store (the claim
// row is the authority); the fence token is checked for size only.
func (s *Server) securitySignalFrame(message *runtimev1.ExecutionOutputFrameV1, workloadIdentity string) (runtimesignal.WorkerSignal, error) {
	bad := runtimesignal.WorkerSignal{}
	if message == nil || message.GetOutputSchemaRevision() != s.config.OutputSchemaRevision || hasUnknown(message.ProtoReflect()) {
		return bad, errInvalidSecuritySignal
	}
	encodedFrame, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil || len(encodedFrame) > s.config.MaxFrameBytes {
		return bad, errInvalidSecuritySignal
	}
	payload := message.GetSecuritySignal()
	if message.GetEventType() != runtimev1.ExecutionOutputEventTypeV1_EXECUTION_OUTPUT_EVENT_TYPE_V1_SECURITY_SIGNAL ||
		payload == nil || message.GetTerminal() || message.GetSettlementProposal() != nil || message.GetSequence() == 0 ||
		!validSignalStreamIdentity(message) {
		return bad, errInvalidSecuritySignal
	}
	encodedPayload, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil || !matchesDigest(message.GetPayloadDigest(), encodedPayload) {
		return bad, errInvalidSecuritySignal
	}
	identity, fence := message.GetIdentity(), message.GetFence()
	if workloadIdentity == "" || fence.GetClaimAttempt() == 0 || fence.GetLeaseEpoch() == 0 ||
		fence.GetWorkloadSessionId() == "" || fence.GetProducerId() == "" || len(fence.GetFenceToken()) != 32 ||
		!runtimesignal.ExecutionIDForm(identity.GetExecutionId()) {
		return bad, errInvalidSecuritySignal
	}
	signal := runtimesignal.WorkerSignal{
		ExecutionID:       identity.GetExecutionId(),
		Generation:        identity.GetGeneration(),
		ClaimAttempt:      fence.GetClaimAttempt(),
		LeaseEpoch:        fence.GetLeaseEpoch(),
		WorkloadSessionID: fence.GetWorkloadSessionId(),
		ProducerID:        fence.GetProducerId(),
		FenceToken:        append([]byte(nil), fence.GetFenceToken()...),
		WorkloadIdentity:  workloadIdentity,
		EventID:           payload.GetEventId(),
		Type:              payload.GetSignalType(),
		Disposition:       payload.GetDisposition(),
		Confidence:        payload.GetConfidence(),
		Labels:            append([]string(nil), payload.GetLabels()...),
		Host:              payload.GetHost(),
		Port:              payload.GetPort(),
		ToolName:          payload.GetToolName(),
		ToolkitType:       payload.GetToolkitType(),
		Count:             payload.GetCount(),
		DroppedBefore:     payload.GetDroppedBefore(),
	}
	millis := payload.GetOccurredAtUnixMillis()
	if millis <= 0 {
		millis = message.GetOccurredAtUnixMillis()
	}
	if millis <= 0 {
		return bad, errInvalidSecuritySignal
	}
	signal.OccurredAt = time.UnixMilli(millis).UTC()
	if now := time.Now().UTC(); signal.OccurredAt.After(now.Add(maxSignalFutureClock)) || signal.OccurredAt.Before(now.Add(-maxSignalAge)) {
		// A worker clock ahead of Main's, or a signal dated further back
		// than maxSignalAge: the signal is kept at Main's time.
		signal.OccurredAt = now
	}
	if !validWorkerSignal(signal) {
		return bad, errInvalidSecuritySignal
	}
	return signal, nil
}

// validSignalStreamIdentity is the signal stream's identity rule: the run's
// identity fields are present and the stream id is the run stream's with
// the ":signals" suffix.
func validSignalStreamIdentity(frame *runtimev1.ExecutionOutputFrameV1) bool {
	identity := frame.GetIdentity()
	if identity == nil || identity.GetTenantId() == "" || identity.GetResourceProjectId() == "" ||
		identity.GetProjectionProjectId() == "" || identity.GetCommandId() == "" || identity.GetExecutionId() == "" ||
		identity.GetGeneration() == 0 {
		return false
	}
	return frame.GetStreamId() == SecuritySignalStreamID(identity.GetExecutionId(), identity.GetGeneration())
}

// SecuritySignalStreamID is the logical stream of an execution's signals.
func SecuritySignalStreamID(executionID string, generation uint64) string {
	return executionID + ":" + strconv.FormatUint(generation, 10) + signalStreamSuffix
}

// validWorkerSignal checks every string of the signal against its grammar
// (securitySignalStringGrammar). A value that fails refuses the frame: the
// worker builds these from enumerations and bounded names only, so a
// failure is a protocol error, not content to clean.
func validWorkerSignal(s runtimesignal.WorkerSignal) bool {
	if _, err := uuid.Parse(s.EventID); err != nil || len(s.EventID) != 36 {
		return false
	}
	if !signalTypeGrammar(s.Type) || !signalWordGrammar(s.Disposition) {
		return false
	}
	if s.Confidence != "" && !signalWordGrammar(s.Confidence) {
		return false
	}
	// The structured fields become labels too (DeriveWorkerSignal), and the
	// ledger keeps at most maxSignalLabels: the frame's own labels fit in
	// what the structured ones leave.
	if len(s.Labels) > maxSignalLabels-structuredSignalLabels(s) {
		return false
	}
	for _, label := range s.Labels {
		if !signalLabelGrammar(label) {
			return false
		}
	}
	if s.Host != "" && !signalHostGrammar(s.Host) {
		return false
	}
	if s.Port > 65535 || s.Port != 0 && s.Host == "" {
		return false
	}
	if s.ToolName != "" && !signalNameGrammar(s.ToolName, maxSignalToolBytes) {
		return false
	}
	if s.ToolkitType != "" && !signalNameGrammar(s.ToolkitType, maxSignalToolkitBytes) {
		return false
	}
	return true
}

// structuredSignalLabels is the number of labels DeriveWorkerSignal writes
// from the frame's structured fields (host, port, tool, toolkit, count).
func structuredSignalLabels(s runtimesignal.WorkerSignal) int {
	n := 0
	for _, set := range []bool{s.Host != "", s.Port != 0, s.ToolName != "", s.ToolkitType != "", s.Count > 1} {
		if set {
			n++
		}
	}
	return n
}

// securitySignalStringGrammar names the grammar of each string field of
// SecuritySignalV1. A string or bytes field that is not listed here is free
// text and fails the reflection test (security_signal_test.go).
var securitySignalStringGrammar = map[string]string{
	"event_id":     "uuid",
	"signal_type":  "registry type name",
	"disposition":  "registry word",
	"confidence":   "registry word",
	"labels":       "label grammar, at most 16 with the structured labels",
	"host":         "hostname or IP literal",
	"tool_name":    "bounded name",
	"toolkit_type": "bounded name",
}

func signalTypeGrammar(v string) bool {
	if v == "" || len(v) > maxSignalTypeBytes || !strings.Contains(v, ".") {
		return false
	}
	return !strings.ContainsFunc(v, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_'
	})
}

func signalWordGrammar(v string) bool {
	if v == "" || len(v) > maxSignalWordBytes {
		return false
	}
	return !strings.ContainsFunc(v, func(c rune) bool { return (c < 'a' || c > 'z') && c != '_' })
}

// signalLabelGrammar is the ledger's label grammar: ASCII letters, digits
// and _ - . : / ( ) # +, at most 128 bytes.
func signalLabelGrammar(v string) bool {
	if v == "" || len(v) > maxSignalLabelBytes {
		return false
	}
	return !strings.ContainsFunc(v, func(c rune) bool {
		return !asciiAlnum(c) && !strings.ContainsRune("_-.:/()#+", c)
	})
}

// signalHostGrammar is a DNS name (letters, digits, '-' and '.') or an IP
// literal; never a URL, a path or a query.
func signalHostGrammar(v string) bool {
	if v == "" || len(v) > maxSignalHostBytes {
		return false
	}
	if _, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(v, "["), "]")); err == nil {
		return true
	}
	return !strings.ContainsFunc(v, func(c rune) bool { return !asciiAlnum(c) && c != '-' && c != '.' })
}

// signalNameGrammar is a bounded tool or toolkit name: ASCII letters,
// digits and _ - . :, at most limit bytes.
func signalNameGrammar(v string, limit int) bool {
	if v == "" || len(v) > limit {
		return false
	}
	return !strings.ContainsFunc(v, func(c rune) bool { return !asciiAlnum(c) && !strings.ContainsRune("_-.:", c) })
}

func asciiAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
