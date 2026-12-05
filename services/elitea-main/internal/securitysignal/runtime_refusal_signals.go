package securitysignal

// The runtime control plane's authentication refusals (ADR-0058 section 3,
// story E2.4b, issue #2361).
//
// The control, output and workspace servers describe each refusal that
// answers gRPC Unauthenticated or the in-band AUTHENTICATION_FAILED as a
// runtimesignal.Refusal (internal/runtimesignal); RuntimeRefusalSignals is
// their sink. Each refusal becomes one access.authn_failed, offered to the
// request-path buffer's PRE-AUTHENTICATION budget: the workload was not
// authenticated, so a refused workload cannot crowd the authenticated
// budget, and the row caps apply (rowcap.go). Offer never blocks; a full
// budget drops and counts.
//
//   - Labels: plane:<control|output|workspace>, rpc:<method>,
//     reason:<workload_session_not_accepted|command_authentication|peer_unverified>.
//   - signal.api is the full gRPC method.
//   - The client key is the refused peer: its verified workload identity
//     when it has one, else its address (the IPv4 address, the IPv6 /64).
//   - The execution id, when the request named one in the form Main mints
//     (runtimesignal.ExecutionIDForm), is the refused
//     caller's CLAIM. The signal names no project, so it stays in the
//     platform partition and ingest attaches nothing of the run
//     (attribution unresolved, attributionOf): a forged execution id cannot
//     place a signal in another tenant's partition or attach its run.
//   - A signal with an execution id is never folded by the pre-auth
//     aggregation table (aggregatable); it takes a budget entry of its own,
//     so its flood bound is the pre-authentication budget plus the ledger
//     row caps. A signal without one (a refused claim) folds per client key
//     per second.
//
// The signal never holds the workload session id, the producer id, the
// signed command or certificate bytes: the Refusal does not carry them.

import (
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

// runtimeRefusalType is the type of a runtime refusal (named apart from the
// other authentication refusal producers' constants).
const runtimeRefusalType = "access.authn_failed"

// Labels of a runtime refusal (LabelReason is shared).
const (
	// LabelPlane is the runtime server that refused.
	LabelPlane = "plane:"
	// LabelRPC is the refused gRPC method name.
	LabelRPC = "rpc:"
)

// RuntimeRefusalSignals offers each runtime refusal to Buffer's
// pre-authentication budget. A nil Buffer sends nothing.
type RuntimeRefusalSignals struct {
	Buffer *Buffer
}

var _ runtimesignal.Sink = RuntimeRefusalSignals{}

// WorkloadRefused offers one refusal's signal. It never blocks.
func (s RuntimeRefusalSignals) WorkloadRefused(r runtimesignal.Refusal) {
	if s.Buffer == nil {
		return
	}
	in, ok := DeriveRuntimeRefusalSignal(r)
	if !ok {
		return
	}
	s.Buffer.Offer(BudgetPreAuth, in)
}

// DeriveRuntimeRefusalSignal answers the access.authn_failed of one runtime
// refusal, and false for a plane or a reason outside the closed sets.
func DeriveRuntimeRefusalSignal(r runtimesignal.Refusal) (Input, bool) {
	switch r.Plane {
	case runtimesignal.PlaneControl, runtimesignal.PlaneOutput, runtimesignal.PlaneWorkspace:
	default:
		return Input{}, false
	}
	known := false
	for _, reason := range runtimesignal.Reasons {
		known = known || r.Reason == reason
	}
	if !known {
		return Input{}, false
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return Input{}, false
	}
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	labels := []string{LabelPlane + string(r.Plane)}
	if r.RPC != "" {
		labels = append(labels, LabelRPC+r.RPC)
	}
	labels = append(labels, LabelReason+string(r.Reason))
	in := Input{
		EventID:     id.String(),
		Time:        at.UTC(),
		Actor:       InputActor{Type: "unknown", Role: "subject"},
		Type:        runtimeRefusalType,
		Disposition: DispositionRejected,
		Labels:      labels,
		API:         r.API(),
		ClientKey:   r.ClientKey(),
	}
	if runtimesignal.ExecutionIDForm(r.ExecutionID) {
		// A claim: ProjectID stays 0, so ingest never attaches the run.
		in.ExecutionID = r.ExecutionID
	}
	return in, true
}
