// Package steprunner is the administration step runner (ADR-0064 decision 5,
// "Admission and the step runner"; story M0.5, issue 3813).
//
// The gates of the administration surface (ADR-0059) are router middleware for
// a REST call. A tool of the administration MCP endpoint does not come through
// the router, so each tool step comes through this runner instead. For one
// step it:
//
//  1. builds a real auth.User for the person, with the credential kind the
//     step runs under (Person.User);
//  2. refuses the reserved break-glass account, a person under an active
//     elevation (ActiveElevation, asked on every call) and a caller over the
//     read limit;
//  3. resolves the person's administration set, cut to the granted scopes by
//     the permission resolver, and refuses a person it leaves with none;
//  4. runs adminaccess.Admit for the step's (method, route, action) entries:
//     the one admission function the REST middleware wraps. There is no second
//     admission path in this package;
//  5. runs the step's function in process, with no HTTP self-dispatch;
//  6. writes ONE audit row through audit.Recorder, built from the same
//     audit.AnnotationSlot a REST request uses and by the same middleware
//     functions (ApplyAnnotation, ApplyRoleUse).
//
// It fails closed. A refusal, a decision that cannot be made, an audit row
// that cannot be written and a recorder that is not composed all answer an
// error and no result: a result is returned only when the row of the call was
// accepted by the recorder.
package steprunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ToolWhoami is the one tool that runs during an active elevation: it says why
// every other call is refused (ADR-0064 decision 4, "Break-glass").
const ToolWhoami = "whoami"

// The reasons of a refusal the runner decides itself; a refusal of the
// admission function carries its own code as the reason (ReasonOf).
const (
	ReasonCredentialRefused = "credential_refused"
	ReasonReservedAccount   = "reserved_account"
	ReasonElevationActive   = "elevation_active"
	ReasonRateLimited       = "rate_limited"
	ReasonNoAccess          = "no_administration_access"
	// ReasonWritesDisabled is a plan tool called while `writes_enabled` is off.
	ReasonWritesDisabled = "writes_disabled"
)

// Config wires a Runner.
type Config struct {
	// Resolver resolves the administration set of the principal.
	Resolver auth.PermissionResolver
	// Audit records the row of every step. A nil or typed-nil recorder
	// refuses every step.
	Audit audit.Recorder
	// Elevation answers whether the person holds an active elevation in any
	// session: adminaccess.ActiveElevation over the pool.
	Elevation func(ctx context.Context, userID objectids.UserID, at time.Time) (bool, error)
	// ReadsPerHour is the read limit of a person and client now
	// (agenticadmin.Settings(ctx).RateLimits.ReadsPerHour).
	ReadsPerHour func(ctx context.Context) int
	// Limiter counts the reads. Nil is a limiter of one hour.
	Limiter *ReadLimiter
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Signal raises the security signal of a refusal; nil is accesssignal.Emit.
	Signal func(ctx context.Context, refusal accesssignal.Refusal)
}

// Runner runs administration steps.
type Runner struct {
	cfg Config
	now func() time.Time
}

// New builds a runner.
func New(cfg Config) *Runner {
	r := &Runner{cfg: cfg, now: cfg.Now}
	if r.now == nil {
		r.now = time.Now
	}
	if r.cfg.Limiter == nil {
		r.cfg.Limiter = NewReadLimiter(time.Hour, r.now)
	}
	return r
}

// Step is one step of a tool call.
type Step struct {
	// Tool is the registered name of the tool, written to the audit row.
	Tool string
	// View is the view a read tool reads, written to the audit row.
	View string
	// Route is the route pattern of the step, written to the audit row as its
	// path: the REST route the step stands for, or the endpoint's own path.
	Route string
	// Method is the HTTP method of the step's entry; "" is GET.
	Method string
	// Entries are the action-table entries the step may be. A GET has none
	// in the table (it needs no entry), so a read names one with the
	// permission its route's gate requires, or none for a read that every
	// session may make.
	Entries []adminaccess.Action
	// Arguments are the tool's arguments, as sent: only their hash is kept.
	Arguments json.RawMessage
	// Plan marks a step that is only being planned (M1).
	Plan bool
	// Reason, SignedInRecently and Classify are what the gates that read
	// more than the principal decide on: the reason of a dangerous or
	// critical write, the recent sign-in of a browser session, and the
	// outcome of the classifier a route's entries are split by. A step that
	// does not give one gets the gate's own refusal, as a REST request that
	// does not carry it would.
	Reason           adminaccess.ReasonInput
	SignedInRecently func() bool
	Classify         adminaccess.ClassifierInput
	// ProjectID is the project the step touches, the zero id for none: it goes on the audit
	// row as the REST route's project does (a step's function may set it too, and
	// then its value stands).
	ProjectID objectids.ProjectID
	// Via is the audit `via` of a step whose credential kind does not say it:
	// a console apply of an agent plan. Ignored for `mcp` and `run`.
	Via string
	// Ref names the plan the step belongs to, for the row of a plan call or
	// of a plan step: the row then points to the plan (audit plan_id) and says
	// what was done to it, in place of "read".
	Ref *PlanRef
	// Approval is the approval of a critical plan that the apply consumed in the
	// transaction that took the lease of the plan (approvals.Consume). It is the
	// only way a step of an `mcp` credential is admitted to a critical entry:
	// nothing else sets the exception of the admission function, and only
	// approvals.Consume makes a value that is valid.
	Approval *approvals.Consumed
}

// PlanRef is the plan a step belongs to, and what the step does to it.
type PlanRef struct {
	// ID is the plan id, written to the row's plan_id.
	ID string
	// Op is OpCreate (a plan tool made the plan), OpShow, OpDiscard, OpApply (the
	// gate of an apply) or OpStep.
	Op string
	// Index and Kind name a plan step (OpStep): its place in the plan and its
	// registered kind. Never its input.
	Index int
	Kind  string
	// ApprovalID and CriticalApply are the approval a critical apply consumed
	// and where it was applied (audit.CriticalApply*); empty for none.
	ApprovalID    string
	CriticalApply string
}

// The operations of a PlanRef.
const (
	// OpCreate is the call of a plan tool. Its ID is set by the tool once the
	// plan exists (the row is written when the call ends).
	OpCreate  = "create"
	OpShow    = "show"
	OpDiscard = "discard"
	OpApply   = "apply"
	OpStep    = "step"
	// OpSlot is a person who opens or fills the credential slot of a step.
	OpSlot = "slot"
)

// Facts is what a step's function is told about its caller.
type Facts struct {
	User       auth.User
	Resolution auth.PermissionResolution
	// Elevated is true when the person holds an active elevation. It is true
	// only for ToolWhoami: every other step is refused before it runs.
	Elevated bool
	// RequestID is the trace id of the step's audit row: what a client quotes
	// to explain_refusal.
	RequestID string
	// Reason is the reason the step was admitted with, and SignedInRecently says
	// that the person's sign-in was recent when it was admitted. A step that
	// calls a route of the console gives them to the route's own gates, which ask
	// the same two questions; the answers were decided by Admit already.
	Reason           adminaccess.ReasonInput
	SignedInRecently bool
}

// Outcome is what a step's function answers.
type Outcome struct {
	// Value is the structured content of the tool result.
	Value any
	// Count is the number of results, for the audit row.
	Count int
}

// Do is the step's function: it runs in process, under ctx, which carries the
// audit annotation slot of the step.
type Do func(ctx context.Context, facts Facts) (Outcome, error)

// Refused is a refusal of a step. Nothing of the step ran.
type Refused struct {
	// Code is the registered code of the refusal.
	Code string
	// Message is the sentence the client is shown.
	Message string
	// Reason is the closed reason of the security signal.
	Reason string
	// Status is the HTTP status the refusal stands for in the audit row.
	Status int
	// RetryAfter is when to call again, for a rate limit.
	RetryAfter time.Duration
	// RequestID is the trace id of the refusal's audit row.
	RequestID string
	// Scopes are the scopes that would allow the call, when the refusal is a
	// missing scope and the call knows which: the endpoint then answers 403
	// insufficient_scope and names them.
	Scopes []string
}

func (r *Refused) Error() string { return r.Code + ": " + r.Message }

// ReasonOf is the signal reason of a refusal code of the admission function:
// the code without its `admin.` prefix and with its other dots as underscores
// (`admin.scope_missing` is `scope_missing`).
func ReasonOf(code string) string {
	return strings.NewReplacer(".", "_").Replace(strings.TrimPrefix(code, "admin."))
}

func refusedCode(code faults.Code, reason string, status int) *Refused {
	return &Refused{Code: string(code), Message: code.Sentence(), Reason: reason, Status: status}
}

// Run runs one step for the person and answers its outcome. The error is a
// *Refused when the step was refused, and another error when it could not be
// decided or done: in both the step's function returned no result to the
// caller.
func (r *Runner) Run(ctx context.Context, person Person, step Step, do Do) (any, error) {
	if r == nil || r.cfg.Resolver == nil || r.cfg.Elevation == nil || r.cfg.ReadsPerHour == nil || do == nil {
		return nil, errors.New("steprunner: the runner is not composed")
	}
	if step.Tool == "" || step.Route == "" {
		return nil, errors.New("steprunner: a step names its tool and its route")
	}
	ctx, slot := audit.ContextWithAnnotationSlot(ctx)
	requestID, spanID := audit.TraceIdentity(ctx)
	started := r.now()
	run := &stepRun{runner: r, person: person, step: step, requestID: requestID}
	if !recorderComposed(r.cfg.Audit) {
		// No row can be written, so nothing may run: the trail has no hole
		// by construction. The refusal is still a signal.
		refused := refusedCode(faults.AdminMcpAuditUnavailable, ReasonAuditUnavailable, http.StatusServiceUnavailable)
		refused.RequestID = requestID
		r.signal(ctx, run, refused)
		return nil, refused
	}
	user, outcome, err := run.execute(ctx, do)
	return r.finish(ctx, slot, run, user, outcome, err, started, spanID)
}

// Refuse records a refusal that the caller decided: it writes the one audit row
// of the call, with the refusal as its outcome, and raises the signal, and does
// nothing else. It is for a step that is refused after the gates of Run let it
// start, by a rule they do not read (the approval of a critical plan). The
// answer is the refusal, with the trace id of its row.
func (r *Runner) Refuse(ctx context.Context, person Person, step Step, refused *Refused) error {
	if r == nil || !recorderComposed(r.cfg.Audit) || step.Tool == "" || step.Route == "" || step.Ref == nil {
		return refused
	}
	ctx, slot := audit.ContextWithAnnotationSlot(ctx)
	requestID, spanID := audit.TraceIdentity(ctx)
	run := &stepRun{runner: r, person: person, step: step, requestID: requestID}
	user, err := person.User()
	if err != nil {
		return refused
	}
	_, err = r.finish(ctx, slot, run, user, Outcome{}, refused, r.now(), spanID)
	return err
}

// Check asks the gates of Run for a step and runs nothing: nil means that Run
// would let the step's function start now. A refusal is audited and raised as a
// refusal of Run is, and answered; an admitted check leaves no row, because
// nothing happened.
func (r *Runner) Check(ctx context.Context, person Person, step Step) error {
	if r == nil || r.cfg.Resolver == nil || r.cfg.Elevation == nil || r.cfg.ReadsPerHour == nil || !recorderComposed(r.cfg.Audit) {
		return errors.New("steprunner: the runner is not composed")
	}
	if step.Tool == "" || step.Route == "" {
		return errors.New("steprunner: a step names its tool and its route")
	}
	ctx, slot := audit.ContextWithAnnotationSlot(ctx)
	requestID, spanID := audit.TraceIdentity(ctx)
	started := r.now()
	run := &stepRun{runner: r, person: person, step: step, requestID: requestID}
	user, _, err := run.execute(ctx, func(context.Context, Facts) (Outcome, error) { return Outcome{}, nil })
	if err == nil {
		return nil
	}
	_, err = r.finish(ctx, slot, run, user, Outcome{}, err, started, spanID)
	return err
}

// ReasonAuditUnavailable is the reason of a call refused because its audit row
// could not be written.
const ReasonAuditUnavailable = "audit_unavailable"

type stepRun struct {
	runner    *Runner
	person    Person
	step      Step
	requestID string
}

func (s *stepRun) execute(ctx context.Context, do Do) (user auth.User, outcome Outcome, err error) {
	user, err = s.person.User()
	if err != nil {
		return auth.User{}, Outcome{}, refusedCode(faults.AdminMcpStepCredentialRefused, ReasonCredentialRefused, http.StatusForbidden)
	}
	if adminaccess.IsReservedBreakGlassEmail(user.Email) {
		return user, Outcome{}, refusedCode(faults.AdminMcpReservedAccount, ReasonReservedAccount, http.StatusForbidden)
	}
	r := s.runner
	// The read limit: before any database read, so a client over it costs the
	// platform nothing.
	// Plans and applies have limits of their own (M1); only a read counts here.
	if retry, ok := s.allowRead(ctx); !ok {
		refusal := refusedCode(faults.AdminMcpReadRateLimited, ReasonRateLimited, http.StatusTooManyRequests)
		refusal.RetryAfter = retry
		return user, Outcome{}, refusal
	}
	at := r.now().UTC()
	elevated, err := r.cfg.Elevation(ctx, s.person.UserID, at)
	if err != nil {
		// The closed failure: an elevation that cannot be read is one that
		// may be active.
		return user, Outcome{}, fmt.Errorf("read the active elevation of the person: %w", err)
	}
	exempt := s.elevationExempt()
	if elevated && !exempt {
		return user, Outcome{}, refusedCode(faults.AdminMcpElevationActive, ReasonElevationActive, http.StatusForbidden)
	}
	resolution, err := r.cfg.Resolver.ResolvePermissions(ctx, user, auth.PermissionModeAdministration, "")
	var resolved *auth.PermissionResolution
	switch {
	case err == nil:
		resolved = &resolution
	case errors.Is(err, auth.ErrPermissionDenied):
		// Admit refuses a request whose set it was not given.
	default:
		return user, Outcome{}, fmt.Errorf("resolve the administration set of the person: %w", err)
	}
	if resolved != nil && len(resolved.Permissions) == 0 {
		// A person with only emergency_access, or whose granted scopes cover
		// none of their permissions, gets no tool at all.
		return user, Outcome{}, refusedCode(faults.AdminMcpNoAdministrationAccess, ReasonNoAccess, http.StatusForbidden)
	}
	if len(s.step.Entries) == 0 {
		return user, Outcome{}, errors.New("steprunner: a step names the entries it may be")
	}
	var notes adminaccess.AdmissionNotes
	refusal := adminaccess.Admit(ctx, adminaccess.AdmissionRequest{
		Method: s.method(), Pattern: s.step.Route,
		Entries:    s.step.Entries,
		Principal:  user,
		Resolution: resolved,
		Plan:       s.step.Plan,
		// The one exception to the rule that refuses an `mcp` token every
		// critical entry.
		ApprovalConsumed: s.step.Approval.Valid(),
		Reason:           s.step.Reason, SignedInRecently: s.step.SignedInRecently, Classify: s.step.Classify,
		// The elevation was asked above, on this call. ToolWhoami runs under
		// one by design (it only reports), and answers false here for that.
		ElevationActive: func(context.Context) (bool, error) { return elevated && !exempt, nil },
		Notes:           &notes,
	})
	if refusal != nil {
		return user, Outcome{}, &Refused{
			Code: refusal.Code, Message: refusal.Message, Reason: ReasonOf(refusal.Code), Status: refusal.HTTPStatus(),
		}
	}
	if resolved == nil {
		return user, Outcome{}, errors.New("steprunner: admitted with no resolution")
	}
	// The chained security events of the step carry the reason code, as those of
	// a REST request do (the text goes on the audit row only).
	ctx = audit.ContextWithReasonCode(ctx, s.step.Reason.Code)
	// The approval travels to the console's own route as a value of this process,
	// for the method and the route this step was admitted for.
	actions := make([]string, len(s.step.Entries))
	for i, entry := range s.step.Entries {
		actions[i] = entry.Name
	}
	ctx = auth.ContextWithInProcessApproval(ctx, s.step.Approval, s.method(), s.step.Route, actions...)
	recent := s.step.SignedInRecently != nil && s.step.SignedInRecently()
	outcome, err = do(ctx, Facts{
		User: user, Resolution: *resolved, Elevated: elevated, RequestID: s.requestID,
		Reason: s.step.Reason, SignedInRecently: recent,
	})
	return user, outcome, err
}

// elevationExempt is true for the one step an elevated person may run: the
// read of whoami, which only reports.
func (s *stepRun) elevationExempt() bool {
	return s.step.Tool == ToolWhoami && !mutating(s.method())
}

// allowRead counts a read step against the read limit. A step that is not a
// read is not counted and is admitted here.
func (s *stepRun) allowRead(ctx context.Context) (time.Duration, bool) {
	if mutating(s.method()) || s.step.Plan {
		return 0, true
	}
	return s.runner.cfg.Limiter.Allow(s.person.UserID, s.person.ClientID, s.runner.cfg.ReadsPerHour(ctx))
}

func (s *stepRun) method() string {
	if s.step.Method == "" {
		return http.MethodGet
	}
	return s.step.Method
}

func mutating(method string) bool { return method != http.MethodGet && method != http.MethodHead }

// finish writes the row of the call and answers. The row is written once, on
// every path, and a result is answered only when the recorder accepted it.
func (r *Runner) finish(
	ctx context.Context, slot *audit.AnnotationSlot, run *stepRun, user auth.User, outcome Outcome, runErr error,
	started time.Time, spanID string,
) (any, error) {
	var refused *Refused
	var own audit.Annotation
	status := http.StatusOK
	switch {
	case run.step.Ref != nil && errors.As(runErr, &refused):
		status = refused.Status
		refused.RequestID = run.requestID
		own = audit.Annotation{
			Action:     "Administration MCP call refused: " + refused.Reason,
			EntityType: EntityTypeRefusal, EntityName: refused.Code,
		}
		r.signal(ctx, run, refused)
	case run.step.Ref != nil:
		verb := "Administration plan " + run.step.Ref.Op + ": " + run.step.Tool
		if runErr != nil {
			status = http.StatusInternalServerError
			var coded interface{ HTTPStatus() int }
			if errors.As(runErr, &coded) {
				status = coded.HTTPStatus()
			}
			verb = "Administration plan " + run.step.Ref.Op + " failed: " + run.step.Tool
		}
		own = audit.Annotation{Action: verb, EntityType: EntityTypePlan, EntityName: run.step.Ref.detail(outcome.Count)}
	case errors.As(runErr, &refused):
		status = refused.Status
		refused.RequestID = run.requestID
		own = audit.Annotation{
			Action:     "Administration MCP call refused: " + refused.Reason,
			EntityType: EntityTypeRefusal, EntityName: refused.Code,
		}
		r.signal(ctx, run, refused)
	case runErr != nil:
		status = http.StatusInternalServerError
		var coded interface{ HTTPStatus() int }
		if errors.As(runErr, &coded) {
			status = coded.HTTPStatus()
		}
		own = audit.Annotation{
			Action:     "Administration MCP read failed: " + run.step.Tool,
			EntityType: EntityTypeRead,
			EntityName: ReadDetail{View: run.step.View, ArgsHash: ArgsHash(run.step.Arguments)}.String(),
		}
	default:
		own = audit.Annotation{
			Action:     "Administration MCP read: " + run.step.Tool,
			EntityType: EntityTypeRead,
			EntityName: ReadDetail{View: run.step.View, ArgsHash: ArgsHash(run.step.Arguments), Count: outcome.Count}.String(),
		}
	}
	// What the row says it is, from the runner alone.
	audit.Annotate(ctx, own)
	// The row is built where it is recorded: the audit writers guard
	// (internal/audit) holds every Event to a Record call.
	if !r.record(ctx, r.event(ctx, slot, own, run, user, status, started, spanID)) {
		// The row was not accepted: the call is answered as failed, whatever
		// it did, and the refusal (if any) stays a refusal.
		if refused != nil {
			return nil, refused
		}
		lost := refusedCode(faults.AdminMcpAuditUnavailable, ReasonAuditUnavailable, http.StatusServiceUnavailable)
		lost.RequestID = run.requestID
		r.signal(ctx, run, lost)
		return nil, lost
	}
	if runErr != nil {
		return nil, runErr
	}
	return outcome.Value, nil
}

// event builds the audit row of the step from its slot, as the audit
// middleware builds the row of a REST request.
func (r *Runner) event(
	ctx context.Context, slot *audit.AnnotationSlot, own audit.Annotation, run *stepRun, user auth.User, status int, started time.Time,
	spanID string,
) audit.Event {
	code := int32(status)
	elapsed := float64(r.now().Sub(started).Nanoseconds()) / 1e6
	event := audit.Event{
		Timestamp: r.now().UTC(), EventType: audit.EventTypeAPI,
		HTTPMethod: run.method(), HTTPRoute: run.step.Route, StatusCode: &code, DurationMS: &elapsed,
		IsError: status >= http.StatusBadRequest,
		TraceID: run.requestID, SpanID: spanID,
		Tool: run.step.Tool, MCPClient: run.person.ClientID,
		Via: via(run.person.Kind),
	}
	if ref := run.step.Ref; ref != nil {
		event.PlanID, event.ApprovalID, event.CriticalApply = ref.ID, ref.ApprovalID, ref.CriticalApply
	}
	// The assistant's turn: its grant is one turn's, so the row names the turn.
	// The grant credential and its digest are in no row.
	event.TurnID = run.person.AssistantTurn
	if event.Via == "" {
		event.Via = run.step.Via
	}
	if id, ok := user.OwningUserID(); ok {
		event.UserGUID = &id
	} else if run.person.UserID.Valid() {
		id := run.person.UserID
		event.UserGUID = &id
	}
	// A step's function (a route that a read tool runs in process annotates
	// on the same slot) may add context to the row: the project it touched, a
	// reason, a flag for the review. It cannot change what the row is: that is
	// the runner's own annotation, applied last (see rowContext).
	annotation := own
	if function, present := slot.Read(); present {
		annotation = rowContext(function)
		annotation.Action, annotation.EntityType, annotation.EntityName = own.Action, own.EntityType, own.EntityName
	}
	// Why the step was made, as the REST route's reason check writes it. A plan
	// call has none; the step of a plan carries the reason of the confirmation.
	if annotation.ReasonCode == "" && !run.step.Plan {
		annotation.ReasonCode, annotation.Reason = run.step.Reason.Code, run.step.Reason.Text
	}
	if annotation.ProjectID == nil && run.step.ProjectID.Valid() {
		id := run.step.ProjectID
		annotation.ProjectID = &id
	}
	apimw.ApplyAnnotation(&event, annotation, status, event.UserGUID != nil)
	apimw.ApplyRoleUse(ctx, slot, user, true, &event)
	// The credential kind is the step's, whether or not the resolver ran.
	event.CredentialKind = apimw.CredentialKindColumn(run.person.Kind)
	return event
}

// rowContext is the part of an annotation that a step's function may put on the
// row of its step: where it happened and why. What the row IS (the type of
// event, the action, the entity it names and its id, the non-user actor) is the
// runner's alone, and is applied from its own annotation, not read back from
// the slot. The fields are copied one by one: a field that the annotation gains
// later stays off the row until it is named here.
func rowContext(from audit.Annotation) audit.Annotation {
	return audit.Annotation{
		ProjectID: from.ProjectID, CentralOverride: from.CentralOverride,
		ReasonCode: from.ReasonCode, Reason: from.Reason, ReasonMissing: from.ReasonMissing,
		ElevationFlagged: from.ElevationFlagged,
	}
}

// checkedRecorder is a recorder that says whether it accepted this row
// (audit.PostgresRecorder).
type checkedRecorder interface {
	RecordChecked(ctx context.Context, event audit.Event) error
}

// record hands the row to the recorder and reports whether it was accepted.
// Record cannot fail a call by its contract, so a recorder that can say
// whether it took this row is asked that (RecordChecked), and one that cannot
// is trusted to have taken it. A recorder that panics did not take it.
func (r *Runner) record(ctx context.Context, event audit.Event) (accepted bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(ctx, "the audit recorder panicked on the row of an administration step", "panic", recovered)
			accepted = false
		}
	}()
	if checked, ok := r.cfg.Audit.(checkedRecorder); ok {
		return checked.RecordChecked(ctx, event) == nil
	}
	r.cfg.Audit.Record(ctx, event)
	return true
}

// signal raises the security signals of a refusal: access.agent_admin_refused
// with its reason, and resource.rate_limited for the read limit.
func (r *Runner) signal(ctx context.Context, run *stepRun, refused *Refused) {
	if refused.Reason == ReasonRateLimited && !r.cfg.Limiter.NoticeDue(run.person.UserID, run.person.ClientID) {
		// A client over its limit raises its signals once a minute.
		return
	}
	refusal := accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminRefused, Reason: refused.Reason, UserGUID: run.person.UserID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: run.person.ClientID,
		TraceID: run.requestID, Route: run.step.Route,
	}
	emit := r.cfg.Signal
	if emit == nil {
		emit = accesssignal.Emit
	}
	emit(ctx, refusal)
	if refused.Reason == ReasonRateLimited {
		refusal.Kind = accesssignal.KindResourceRateLimited
		emit(ctx, refusal)
	}
}

// recorderComposed reports whether a recorder can take a row: not nil, and
// not a typed nil.
func recorderComposed(recorder audit.Recorder) bool {
	if recorder == nil {
		return false
	}
	if typed, ok := recorder.(*audit.PostgresRecorder); ok && typed == nil {
		return false
	}
	return true
}

// Scopes are the area scopes among the granted ones, sorted, for whoami.
func Scopes(user auth.User) []string {
	scopes := slices.Clone(user.CredentialScopes)
	slices.Sort(scopes)
	return slices.Compact(scopes)
}
