package plans

// The approval of a critical plan from a client (ADR-0064 section 5, "The
// approval page of a critical plan" and "Rules for the critical apply from the
// client"; issues 3836 and 3837).
//
// A critical plan that no `console_only` step is in may be applied by the client
// that made it when `critical_in_client` is on and the person of the plan signed
// in again, now, on the plan page and approved THIS content of it. The page asks
// (StartApproval) and, when the person comes back from the sign-in, records the
// approval (CompleteApproval); the apply consumes it in the transaction that
// takes the lease of the plan (consumeApproval). Every refusal is an
// *ApprovalError: it is raised as access.agent_admin_refused with its own reason,
// and a refusal of an apply is audited as a row of its own.

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// ToolApplyPlan is the tool whose row records a refused apply.
const ToolApplyPlan = "apply_plan"

// The reasons of a refusal of an approval, besides those of package approvals.
// They are the closed reasons of access.agent_admin_refused.
const (
	ReasonApprovalOff     = "critical_in_client_off"
	ReasonConsoleOnlyStep = "console_only_step"
	ReasonSignInReused    = "approval_sign_in_reused"
	ReasonSignIn          = "approval_sign_in_refused"
	ReasonOtherPerson     = "approval_other_person"
	ReasonFormRefused     = "approval_form_refused"
	ReasonStale           = "approval_plan_stale"
)

// ApprovalError is a refusal of the approval of a critical plan, or of an apply
// that needs one.
type ApprovalError struct {
	// Reason is the closed reason of the signal.
	Reason string
	// Code is the registered code the caller is answered with.
	Code faults.Code
	// Status is the HTTP status the refusal stands for.
	Status int
}

func (e *ApprovalError) Error() string { return "plans: approval refused: " + e.Reason }

// ApprovalRefusal makes the refusal of a reason. A reason that is not one of the
// closed reasons is an unavailable approval.
func ApprovalRefusal(reason string) *ApprovalError {
	code, status := faults.AdminMcpPlanApprovalUnavailable, http.StatusServiceUnavailable
	switch reason {
	case approvals.ReasonRequired:
		code, status = faults.AdminMcpPlanApprovalRequired, http.StatusConflict
	case approvals.ReasonExpired:
		code, status = faults.AdminMcpPlanApprovalExpired, http.StatusConflict
	case approvals.ReasonUsed:
		code, status = faults.AdminMcpPlanApprovalUsed, http.StatusConflict
	case approvals.ReasonChanged:
		code, status = faults.AdminMcpPlanApprovalChanged, http.StatusConflict
	case approvals.ReasonOtherGrant:
		code, status = faults.AdminMcpPlanApprovalOtherGrant, http.StatusForbidden
	case ReasonApprovalOff:
		code, status = faults.AdminMcpPlanApprovalOff, http.StatusForbidden
	case ReasonConsoleOnlyStep:
		code, status = faults.AdminMcpPlanConsoleOnly, http.StatusForbidden
	case ReasonSignInReused:
		code, status = faults.AdminMcpPlanApprovalSignInReused, http.StatusConflict
	case ReasonSignIn, ReasonFormRefused:
		code, status = faults.AdminMcpPlanApprovalSignInRefused, http.StatusForbidden
	case ReasonOtherPerson:
		code, status = faults.AdminMcpPlanApprovalOtherPerson, http.StatusNotFound
	case ReasonStale:
		code, status = faults.AdminMcpPlanStale, http.StatusConflict
	}
	return &ApprovalError{Reason: reason, Code: code, Status: status}
}

// HTTPStatus is the status of the refusal.
func (e *ApprovalError) HTTPStatus() int { return e.Status }

// ApprovalStatus is where the approval of a plan is.
type ApprovalStatus string

// The statuses the plan page shows.
const (
	// ApprovalNone: no request was made.
	ApprovalNone ApprovalStatus = "none"
	// ApprovalRequested: the person left for the sign-in and has not come back.
	ApprovalRequested ApprovalStatus = "requested"
	// ApprovalApproved: the person signed in and approved; the client may apply.
	ApprovalApproved ApprovalStatus = "approved"
)

// ApprovalState is what the page of a critical plan shows of its approval.
type ApprovalState struct {
	// Available: the plan can be approved from its page now. False says that
	// the console applies it (the setting is off, or a step is `console_only`).
	Available bool
	Status    ApprovalStatus
	// ExpiresAt is the end of an approval, or of the time to sign in.
	ExpiresAt *time.Time
	// ClientName and GrantedAt name the client that made the plan and when its
	// person granted it.
	ClientName string
	GrantedAt  *time.Time
	// Flow is the sign-in a requested approval waits for.
	Flow string
}

// eligible answers nil when the approval of the plan may be asked now, and the
// refusal that says why not.
func (s *Service) eligible(ctx context.Context, plan Plan) error {
	switch {
	case plan.Level != LevelCritical || auth.CredentialKind(plan.CredentialKind) != auth.CredentialKindMCP:
		return ErrNotConfirmable
	case plan.ConsoleOnly:
		return ApprovalRefusal(ReasonConsoleOnlyStep)
	case !s.cfg.Settings(ctx).CriticalInClient:
		return ApprovalRefusal(ReasonApprovalOff)
	}
	switch plan.State {
	case StateReady:
	case StateExpired:
		return ErrStale
	case StatePendingSlots:
		return ErrNotReady
	case StateApplying:
		return ErrApplying
	default:
		return ErrTerminal
	}
	return nil
}

// approvalState reads what the page shows of the approval of an open critical
// plan.
func (s *Service) approvalState(ctx context.Context, plan Plan) (*ApprovalState, error) {
	state := &ApprovalState{Status: ApprovalNone}
	state.Available = s.eligible(ctx, plan) == nil
	grant, live, err := approvals.ReadGrant(ctx, s.cfg.Pool, plan.PersonID, plan.ClientID, plan.TokenID)
	if err != nil {
		return nil, err
	}
	if live {
		state.ClientName, state.GrantedAt = grant.ClientName, &grant.GrantedAt
	}
	row, found, err := approvals.Find(ctx, s.cfg.Pool, plan.ID)
	if err != nil {
		return nil, err
	}
	if found && row.ExpiresAt.After(time.Now()) && (!row.Approved() || row.PlanDigest == plan.Digest) {
		state.Status, state.ExpiresAt, state.Flow = ApprovalRequested, &row.ExpiresAt, row.FlowID
		if row.Approved() {
			state.Status, state.Flow = ApprovalApproved, ""
		}
	}
	return state, nil
}

// refuseApproval raises the signal of a refusal of the approval of a plan.
func (s *Service) refuseApproval(ctx context.Context, plan Plan, refusal *ApprovalError) *ApprovalError {
	s.cfg.Signal(ctx, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminRefused, Reason: refusal.Reason, UserGUID: plan.PersonID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: plan.ClientID,
	})
	return refusal
}

// refuseApply audits and raises the refusal of an apply that needed an approval:
// the row of the call, the signal, and the answer.
func (s *Service) refuseApply(ctx context.Context, in ApplyInput, plan Plan, refusal *ApprovalError) error {
	step := steprunner.Step{
		Tool: ToolApplyPlan, View: "plan", Route: nativeauth.AdminMCPPath, Method: http.MethodPost, Plan: true,
		Entries: []adminaccess.Action{{Method: http.MethodPost, Pattern: nativeauth.AdminMCPPath}},
		Ref:     &steprunner.PlanRef{ID: plan.ID, Op: steprunner.OpApply},
	}
	refused := &steprunner.Refused{
		Code: string(refusal.Code), Message: refusal.Code.Sentence(), Reason: refusal.Reason, Status: refusal.Status,
	}
	if err := s.cfg.Runner.Refuse(ctx, in.Person, step, refused); err != nil {
		s.cfg.Log.ErrorContext(ctx, "the refusal of an approval could not be recorded", "plan", plan.ID, "reason", refusal.Reason)
	}
	return refusal
}

// guardCritical is what an apply of a critical plan by its client asks before it
// takes the lease: no `console_only` step, `critical_in_client` on, and a grant
// and standing set that are what the plan was made under. Each refusal is audited
// and raised. The approval itself is consumed under the lock (consumeApproval).
func (s *Service) guardCritical(ctx context.Context, plan Plan, in ApplyInput) error {
	switch {
	case plan.ConsoleOnly:
		return s.refuseApply(ctx, in, plan, ApprovalRefusal(ReasonConsoleOnlyStep))
	case plan.Level != LevelCritical:
		return ErrConfirmationRequired
	case !s.cfg.Settings(ctx).CriticalInClient:
		return s.refuseApply(ctx, in, plan, ApprovalRefusal(ReasonApprovalOff))
	}
	if plan.State != StateReady && plan.State != StateApplying {
		return nil
	}
	code, err := s.changed(ctx, plan)
	if err != nil {
		return err
	}
	if code != "" {
		if err := s.expire(ctx, plan, code); err != nil {
			return err
		}
		return s.refuseApply(ctx, in, plan, ApprovalRefusal(ReasonStale))
	}
	return nil
}

// consumeApproval is called with the row of the plan locked, in the transaction
// that takes the lease. It consumes the approval of the plan by one conditional
// statement, or, when an earlier lease of this same apply consumed it, finds it.
// The reason the person gave on the page becomes the reason of every step.
func (s *Service) consumeApproval(ctx context.Context, q querier, plan Plan, in *ApplyInput, resume bool) error {
	if !s.cfg.Settings(ctx).CriticalInClient {
		return ApprovalRefusal(ReasonApprovalOff)
	}
	open, err := readOpen(ctx, q, plan)
	if err != nil {
		return err
	}
	binding := approvals.Binding{
		PlanID: plan.ID, PersonID: plan.PersonID, ClientID: in.Person.ClientID, TokenID: in.Person.TokenID, PlanDigest: open.digest,
	}
	take := approvals.Consume
	if resume {
		take = approvals.Resume
	}
	consumed, err := take(ctx, q, binding)
	var refused *approvals.RefusedError
	if errors.As(err, &refused) {
		return ApprovalRefusal(refused.Reason)
	}
	if err != nil {
		return err
	}
	in.consumed, in.resumed = consumed, resume
	in.Reason = adminaccess.ReasonInput{Code: consumed.ReasonCode(), Text: consumed.Reason()}
	return nil
}

// raiseCriticalApplied raises access.agent_admin_critical_applied for the apply
// of a critical plan from a client, once, when its approval was consumed.
func (s *Service) raiseCriticalApplied(ctx context.Context, plan Plan, in ApplyInput) {
	if !in.consumed.Valid() || in.resumed {
		return
	}
	s.cfg.Signal(ctx, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminCriticalApplied, UserGUID: plan.PersonID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: plan.ClientID, Route: plan.Tool, TraceID: plan.ID,
	})
}

/* ── the approval page ──────────────────────────────────────────────────── */

// StartApprovalInput is the request of a person, on the plan page, to approve a
// critical plan.
type StartApprovalInput struct {
	// Person is the browser session of the person.
	Person steprunner.Person
	PlanID string
	// Digest is the content the person saw; TypedName and Reason are what they
	// gave.
	Digest    string
	TypedName string
	Reason    adminaccess.ReasonInput
	// SessionDigest is the digest of the browser session (freshauth.SessionDigest).
	SessionDigest string
	// Begin starts the fresh sign-in for the plan, once every rule of the page
	// held, and answers its flow. It returns an *ApprovalError for a refusal
	// that has a reason of its own.
	Begin func(ctx context.Context, plan Plan) (Flow, error)
}

// Flow is a started fresh sign-in.
type Flow struct {
	ID        string
	ExpiresAt time.Time
	// URL is the sign-in route to send the browser to.
	URL string
}

// OtherPersonsPlan reports whether the plan exists and belongs to another
// person; the page answers it as not found, and raises the signal.
func (s *Service) otherPersonsPlan(ctx context.Context, person steprunner.Person, id string) error {
	var owner objectids.UserID
	var client string
	err := s.cfg.Pool.QueryRow(ctx, `SELECT person_id, client_id FROM elitea_auth.admin_plans WHERE id = $1`, id).Scan(&owner, &client)
	if err != nil || owner == person.UserID {
		return nil
	}
	s.cfg.Signal(ctx, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminRefused, Reason: ReasonOtherPerson, UserGUID: person.UserID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: client,
	})
	return ApprovalRefusal(ReasonOtherPerson)
}

// StartApproval checks everything the page asks before the person leaves to sign
// in, starts the sign-in, and records the request. Opening the page asks nothing
// of this: it is the answer to the person's own request, for this content.
func (s *Service) StartApproval(ctx context.Context, in StartApprovalInput) (Flow, error) {
	if !isConsole(in.Person) {
		return Flow{}, ErrNotConfirmable
	}
	plan, err := s.approvable(ctx, in.Person, in.PlanID)
	if err != nil {
		return Flow{}, err
	}
	if in.Digest == "" || in.Digest != plan.Digest {
		return Flow{}, s.refuseApproval(ctx, plan, ApprovalRefusal(approvals.ReasonChanged))
	}
	if err := s.checkName(ctx, plan, in.TypedName); err != nil {
		return Flow{}, err
	}
	if verdict := adminaccess.ReasonGate(dangerousEntry, in.Reason); verdict.Refusal != nil {
		return Flow{}, &steprunner.Refused{
			Code: verdict.Refusal.Code, Message: verdict.Refusal.Message, Reason: steprunner.ReasonOf(verdict.Refusal.Code),
			Status: verdict.Refusal.HTTPStatus(),
		}
	}
	flow, err := in.Begin(ctx, plan)
	var refusal *ApprovalError
	if errors.As(err, &refusal) {
		return Flow{}, s.refuseApproval(ctx, plan, refusal)
	}
	if err != nil {
		return Flow{}, err
	}
	_, err = approvals.Open(ctx, s.cfg.Pool, approvals.Request{
		PlanID: plan.ID, PersonID: plan.PersonID, ClientID: plan.ClientID, TokenID: plan.TokenID, SessionDigest: in.SessionDigest,
		PlanDigest: in.Digest, FlowID: flow.ID, ReasonCode: in.Reason.Code, Reason: in.Reason.Text, At: time.Now().UTC(),
		ExpiresAt: flow.ExpiresAt,
	})
	return flow, err
}

// approvable is the open plan of the person that can be approved now.
func (s *Service) approvable(ctx context.Context, person steprunner.Person, id string) (Plan, error) {
	if !s.cfg.Settings(ctx).WritesEnabled {
		return Plan{}, ErrWritesDisabled
	}
	plan, err := s.Show(ctx, person, id)
	if errors.Is(err, ErrNotFound) {
		if refusal := s.otherPersonsPlan(ctx, person, id); refusal != nil {
			return Plan{}, refusal
		}
		return Plan{}, err
	}
	if err != nil {
		return Plan{}, err
	}
	if err := s.eligible(ctx, plan); err != nil {
		var refusal *ApprovalError
		if errors.As(err, &refusal) {
			return Plan{}, s.refuseApproval(ctx, plan, refusal)
		}
		return Plan{}, err
	}
	return plan, nil
}

// CompleteApprovalInput is the return of a person from the sign-in.
type CompleteApprovalInput struct {
	Person        steprunner.Person
	PlanID        string
	SessionDigest string
	// Flow is the sign-in the request waits for.
	Flow string
	// Authenticated takes the result of the sign-in, once, and answers the
	// authentication instant. It returns an *ApprovalError for a refusal that has
	// a reason of its own.
	Authenticated func(ctx context.Context) (time.Time, error)
}

// CompleteApproval records the approval of the person who came back from the
// sign-in. The rules of the page are asked again, for the content that was
// requested: a plan that changed in the meantime is not approved.
func (s *Service) CompleteApproval(ctx context.Context, in CompleteApprovalInput) (Plan, error) {
	if !isConsole(in.Person) {
		return Plan{}, ErrNotConfirmable
	}
	plan, err := s.approvable(ctx, in.Person, in.PlanID)
	if err != nil {
		return Plan{}, err
	}
	row, found, err := approvals.Find(ctx, s.cfg.Pool, in.PlanID)
	if err != nil {
		return Plan{}, err
	}
	if !found || row.FlowID != in.Flow || row.Approved() {
		return Plan{}, s.refuseApproval(ctx, plan, ApprovalRefusal(approvals.ReasonRequired))
	}
	if row.PlanDigest != plan.Digest {
		return Plan{}, s.refuseApproval(ctx, plan, ApprovalRefusal(approvals.ReasonChanged))
	}
	var refusal *ApprovalError
	at, err := in.Authenticated(ctx)
	if errors.As(err, &refusal) {
		return Plan{}, s.refuseApproval(ctx, plan, refusal)
	}
	if err != nil {
		return Plan{}, err
	}
	_, err = approvals.Complete(ctx, s.cfg.Pool, in.Flow, plan.PersonID, in.SessionDigest, plan.ID, plan.Digest, at)
	switch {
	case errors.Is(err, approvals.ErrInstantReused):
		return Plan{}, s.refuseApproval(ctx, plan, ApprovalRefusal(ReasonSignInReused))
	case errors.Is(err, approvals.ErrInstantOutOfWindow), errors.Is(err, approvals.ErrNoRequest):
		return Plan{}, s.refuseApproval(ctx, plan, ApprovalRefusal(ReasonSignIn))
	case err != nil:
		return Plan{}, err
	}
	return s.Show(ctx, in.Person, in.PlanID)
}
