package indexschedule

// Mandate-bound index schedules (ADR-0039, issue #1122).
//
// With credential governance on, the composition root calls WithMandates.
// Every scheduled index occurrence then needs the mandate attached to its
// index (tenant 0158, index_schedule_mandates), checked at the occurrence:
//
//   - no mandate, or one that is not usable or no longer covers the
//     schedule's cron: the occurrence is not admitted. It is recorded as an
//     initialization failure whose reason leads with the result code
//     (MANDATE_REQUIRED, MANDATE_NOT_USABLE, ...), and a security audit
//     decision event is appended;
//   - a usable mandate: the admission names it in the run's security
//     context (securitycontext.WithRunAuthority), and the project-system
//     identity preflight is skipped. Neither it nor the claim-time token
//     resolution (storage.EliteaClientTokenService) calls IssueProjectToken
//     for a governed index run.
//
// Without WithMandates the executor is unchanged.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
)

// ScheduleMandates reads an index's attached mandate; empty for none.
type ScheduleMandates interface {
	IndexScheduleMandate(ctx context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID, indexName string) (string, error)
}

// MandateGate is the fire-time mandate check (runmandate.Service).
type MandateGate interface {
	AdmitUnattended(ctx context.Context, mandateID string, target runmandate.Target) (runmandate.Admitted, error)
	Refuse(ctx context.Context, target runmandate.Target, mandateID string, cause error) error
}

// WithMandates makes the executor mandate-bound. Both must be set; a nil
// either leaves the executor as it was.
func (executor *CurrentExecutor) WithMandates(mandates ScheduleMandates, gate MandateGate) *CurrentExecutor {
	if executor != nil && mandates != nil && gate != nil {
		executor.mandates, executor.gate = mandates, gate
	}
	return executor
}

// admitMandate checks the candidate's mandate. It answers the context the
// admission must run in and the user the toolkit is read as (the mandate's
// subject, when it has one), or the outcome of a refused occurrence. An
// error is a dependency failure.
//
// enforced is false under the Off and Audit only modes (ADR-0039 Amendment 2,
// A2.2): the mandate was a stop check only, the run is a legacy run and the
// caller skips the credential freeze and the governed marking.
func (executor *CurrentExecutor) admitMandate(
	ctx context.Context, candidate Candidate, accessUserID objectids.UserID,
) (_ context.Context, _ objectids.UserID, refused *ExecutionOutcome, enforced bool, _ error) {
	mandateID, err := executor.mandates.IndexScheduleMandate(ctx, candidate.ProjectID, candidate.ToolkitID, candidate.IndexMetaID)
	if err != nil {
		return ctx, objectids.UserID{}, nil, false, err
	}
	target := runmandate.Target{
		Origin:          runmandate.OriginIndexSchedule,
		TenantProjectID: candidate.ProjectID,
		ResourceID:      candidate.ToolkitID.String() + ":" + candidate.IndexMetaID,
		Cron:            candidate.Schedule.Cron,
	}
	admitted, err := executor.gate.AdmitUnattended(ctx, mandateID, target)
	if err != nil {
		code := runmandate.Code(err)
		if code == "" {
			return ctx, objectids.UserID{}, nil, false, err
		}
		if auditErr := executor.gate.Refuse(ctx, target, mandateID, err); auditErr != nil {
			return ctx, objectids.UserID{}, nil, false, auditErr
		}
		refused := scheduleInitializationFailure(code + ": " + mandateRefusalReason(code))
		return ctx, objectids.UserID{}, &refused, false, nil
	}
	// One resolution for the stop check and the admission that follows.
	ctx = profile.WithResolution(ctx, admitted.Resolution)
	if !admitted.Enforced() {
		return ctx, accessUserID, nil, false, nil
	}
	if admitted.Authority.SubjectUserID.Valid() {
		accessUserID = admitted.Authority.SubjectUserID
	}
	return securitycontext.WithRunAuthority(ctx, admitted.Authority), accessUserID, nil, true, nil
}

func mandateRefusalReason(code string) string {
	switch code {
	case runmandate.CodeMandateRequired:
		return "attach a mandate to this index schedule; governed schedules run only under one"
	case runmandate.CodeMandateScopeMismatch:
		return "the mandate's scope does not cover this schedule's cron"
	}
	return "the attached mandate is not usable for this index schedule"
}
