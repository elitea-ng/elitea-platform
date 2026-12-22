package agentexecution

// The runtime mode of credential governance at admission (ADR-0039
// Amendment 2, story 2).
//
// Submit resolves the mode ONCE, before the freeze, and carries the one
// resolution through the freeze, the pin and the security context
// (profile.WithResolution). A mode change between those steps cannot produce a
// mixed admission, and the pin reads no mode of its own.
//
//   - A continuation of a governed run is Enforce in every mode: the freeze
//     stores its credential references again, and the pin copies its
//     predecessor's.
//   - Any other admission reads the effective mode (a missing or unreadable
//     mode is Enforce, with this replica's boot revision).
//   - Enforce runs the freeze as it always did. Audit only never refuses and
//     never rewrites the input: the optional evaluator works on a copy. Off
//     does not call the freeze.

import (
	"context"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

// GovernedContinuations answers whether a continuation scope has a governed
// pin (repos.RunGovernance).
type GovernedContinuations interface {
	GovernedContinuationScope(ctx context.Context, scope string) (bool, error)
}

// AuditOnlyEvaluator records what Enforce would refuse for an admission that
// runs the legacy path. It is given a copy of the request, never refuses and
// never changes the input. Its errors are the evaluator's own to record: the
// admission ignores them.
type AuditOnlyEvaluator interface {
	EvaluateAuditOnly(ctx context.Context, request SubmitRequest)
}

// WithCredentialModes makes admission mode-aware. admission is the boot
// ceiling and its mode reader; continuations tells a governed continuation. A
// nil continuations leaves a continuation to the stored mode only when the
// scope cannot be read, which is Enforce (fail closed): see resolveCredentialMode.
func (s *AdmissionService) WithCredentialModes(admission profile.Admission, continuations GovernedContinuations) *AdmissionService {
	if s != nil {
		s.modes = &credentialModes{admission: admission, continuations: continuations}
	}
	return s
}

// WithAuditOnlyEvaluator sets the evaluator Audit only calls.
func (s *AdmissionService) WithAuditOnlyEvaluator(evaluator AuditOnlyEvaluator) *AdmissionService {
	if s != nil && evaluator != nil {
		s.auditOnly = evaluator
	}
	return s
}

type credentialModes struct {
	admission     profile.Admission
	continuations GovernedContinuations
}

// ContinuationOf names the logical run an admission resumes: the scope its
// admission pin is written and inherited under, and whether the admission is a
// continuation of an earlier run in that scope.
func ContinuationOf(
	current *CurrentApplicationTurn, adhoc *CurrentAdhocTurn, regenerate *CurrentRegenerateTurn,
	continued *CurrentContinueTurn, fanoutWake *CurrentFanoutWakeTurn, idleCompaction *CurrentIdleCompactionTurn,
) (scope string, continuation bool) {
	var conversationID, responseID string
	switch {
	case current != nil:
		conversationID, responseID = current.ConversationUUID, current.ResponseMessageID
	case adhoc != nil:
		conversationID, responseID = adhoc.ConversationUUID, adhoc.ResponseMessageID
	case regenerate != nil:
		conversationID, responseID = regenerate.ConversationUUID, regenerate.ResponseMessageID
	case continued != nil:
		conversationID, responseID = continued.ConversationUUID, continued.ResponseMessageID
		continuation = true
	case fanoutWake != nil:
		// A parked fan-out resumes the same response under its run's pin.
		conversationID, responseID = fanoutWake.ConversationUUID, fanoutWake.ResponseMessageID
		continuation = true
	case idleCompaction != nil:
		// An idle compaction continues the source's session under its pin.
		conversationID, responseID = idleCompaction.ConversationUUID, idleCompaction.ResponseMessageID
		continuation = true
	}
	return ContinuationScope(conversationID, responseID), continuation
}

// resolveCredentialMode is the one resolution of an admission. A governed
// continuation is Enforce; an unreadable scope is Enforce too.
func (s *AdmissionService) resolveCredentialMode(ctx context.Context, request SubmitRequest) profile.Resolution {
	modes := s.modes
	if modes == nil {
		// No mode wiring: the flag-on admission of before the mode existed.
		return profile.Resolution{Mode: profile.ModeEnforce}
	}
	scope, continuation := ContinuationOf(request.CurrentTurn, request.CurrentAdhocTurn, request.CurrentRegenerateTurn,
		request.CurrentContinueTurn, request.CurrentFanoutWakeTurn, request.CurrentIdleCompactionTurn)
	if continuation && scope != "" && modes.admission.ContinuationGuard() {
		if modes.continuations == nil {
			return modes.admission.ResolveContinuation()
		}
		governed, err := modes.continuations.GovernedContinuationScope(ctx, scope)
		if err != nil || governed {
			// An unreadable predecessor is Enforce: fail closed. The pin
			// still copies a governed predecessor's revision, and a legacy
			// one is pinned under the boot revision.
			return modes.admission.ResolveContinuation()
		}
	}
	// An operation that resolved the mode before (a schedule, a trigger or an
	// index schedule checks its mandate under it) keeps that one resolution:
	// the stop check and the admission are judged by one mode.
	if carried, ok := profile.ResolutionFrom(ctx); ok {
		return carried
	}
	return modes.admission.Resolve(ctx)
}

// freezeForMode runs the credential freeze the resolution asks for. The input
// of the returned request is the one the bundle is built from.
func (s *AdmissionService) freezeForMode(
	ctx context.Context, request SubmitRequest, resolution profile.Resolution,
) (*runtimev1.AgentExecutionInputV1, *GovernedCredentialFreeze, error) {
	switch {
	case resolution.Enforcing():
		return s.governed.Freeze(ctx, request)
	case resolution.Mode == profile.ModeAudit && s.auditOnly != nil:
		// A copy: the evaluator cannot change what the run is admitted with.
		copied := request
		if request.Input != nil {
			copied.Input = proto.Clone(request.Input).(*runtimev1.AgentExecutionInputV1)
		}
		s.auditOnly.EvaluateAuditOnly(ctx, copied)
	}
	return request.Input, nil, nil
}
