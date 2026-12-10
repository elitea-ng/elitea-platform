package securitysignal

// The runtime control plane's authentication refusals (ADR-0058 section 3,
// story E2.4b, issue #2361).
//
// The control, output, workspace and content servers (the content plane:
// E2.4d, issue 3340) describe each refusal that answers gRPC
// Unauthenticated or the in-band AUTHENTICATION_FAILED as a
// runtimesignal.Refusal (internal/runtimesignal); RuntimeRefusalSignals is
// their sink. Each refusal becomes one access.authn_failed, offered to the
// request-path buffer's PRE-AUTHENTICATION budget: the workload was not
// authenticated, so a refused workload cannot crowd the authenticated
// budget, and the row caps apply (rowcap.go). Offer never blocks; a full
// budget drops and counts.
//
//   - Labels: plane:<control|output|workspace|content>, rpc:<method>,
//     reason:<workload_session_not_accepted|command_authentication|peer_unverified|claim_invalid>,
//     and peer:<verified workload identity> when the peer has one
//     (runtimesignal.Refusal.PeerLabel).
//   - signal.api is the full gRPC method.
//   - The client key is the refused peer's address (the IPv4 address, the
//     IPv6 /64), so the pods of one workload identity stay apart and the
//     prefix-level bounds apply.
//   - The execution id, when the request named one in the form Main mints
//     (runtimesignal.ExecutionIDForm), is the refused
//     caller's CLAIM. The signal names no project, so it stays in the
//     platform partition and ingest attaches nothing of the run
//     (attribution unresolved, attributionOf): a forged execution id cannot
//     place a signal in another tenant's partition or attach its run.
//   - The pre-auth aggregation table never folds a signal with an
//     execution id (aggregatable). A Worker whose session was revoked keeps
//     polling with its execution id, so only the FIRST refusal of one key
//     (plane, rpc, reason, peer, client key) in one second keeps its
//     execution id; every further one in that second is offered without it
//     and folds per client key per second like any pre-authentication
//     signal. The gate is fixed-size (runtimeRefusalGateKeys per second);
//     once full, every further refusal of that second is offered without
//     its execution id. A refusal with an execution id therefore takes at
//     most one budget entry per key per second, then the ledger's row caps.
//
// The signal never holds the workload session id, the producer id, the
// signed command or certificate bytes: the Refusal does not carry them.

import (
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

// runtimeRefusalType is the type of a runtime refusal (named apart from the
// other authentication refusal producers' constants).
const runtimeRefusalType = "access.authn_failed"

// Labels of a runtime refusal (LabelReason is shared).
const (
	// LabelPlane is where an authentication refusal was decided: the runtime
	// server that refused (control, output, workspace, content), a sign-in plane
	// (form, oidc, saml), or the authentication middleware's credential
	// source (session_cookie, bearer_token, ...).
	LabelPlane = "plane:"
	// LabelRPC is the refused gRPC method name.
	LabelRPC = "rpc:"
)

// runtimeRefusalGateKeys bounds the keys whose first refusal of a second
// keeps its execution id.
const runtimeRefusalGateKeys = 4096

// RuntimeRefusalSignals offers each runtime refusal to buffer's
// pre-authentication budget (NewRuntimeRefusalSignals).
type RuntimeRefusalSignals struct {
	buffer *Buffer

	mu     sync.Mutex
	second int64
	seen   map[string]struct{}
}

var _ runtimesignal.Sink = (*RuntimeRefusalSignals)(nil)

// NewRuntimeRefusalSignals is the sink of the runtime refusals; a nil
// buffer sends nothing.
func NewRuntimeRefusalSignals(buffer *Buffer) *RuntimeRefusalSignals {
	return &RuntimeRefusalSignals{buffer: buffer, seen: make(map[string]struct{}, runtimeRefusalGateKeys)}
}

// WorkloadRefused offers one refusal's signal. It never blocks (a mutex
// over a fixed-size set, then Buffer.Offer).
func (s *RuntimeRefusalSignals) WorkloadRefused(r runtimesignal.Refusal) {
	if s == nil || s.buffer == nil {
		return
	}
	in, ok := DeriveRuntimeRefusalSignal(r)
	if !ok {
		return
	}
	if in.ExecutionID != "" && !s.firstOfSecond(in) {
		// A repeat in this second: it folds with its key's other refusals.
		in.ExecutionID = ""
	}
	s.buffer.Offer(BudgetPreAuth, in)
}

// firstOfSecond reports whether in is the first refusal of its key in its
// second (and the gate still had room for its key).
func (s *RuntimeRefusalSignals) firstOfSecond(in Input) bool {
	key := in.ClientKey + "\x00" + strings.Join(in.Labels, "\x00")
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec := in.Time.Unix(); sec != s.second {
		if sec < s.second {
			return false
		}
		s.second = sec
		clear(s.seen)
	}
	if _, ok := s.seen[key]; ok || len(s.seen) >= runtimeRefusalGateKeys {
		return false
	}
	s.seen[key] = struct{}{}
	return true
}

// DeriveRuntimeRefusalSignal answers the access.authn_failed of one runtime
// refusal, and false for a plane or a reason outside the closed sets.
func DeriveRuntimeRefusalSignal(r runtimesignal.Refusal) (Input, bool) {
	switch r.Plane {
	case runtimesignal.PlaneControl, runtimesignal.PlaneOutput, runtimesignal.PlaneWorkspace, runtimesignal.PlaneContent:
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
	if peer := r.PeerLabel(); peer != "" {
		labels = append(labels, peer)
	}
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
