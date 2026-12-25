package securitysignal

// The runtime safety-control signals (ADR-0058 section 3, stories E3.7a
// #2377, E3.7b #2378 and E3.7c #2379): the outcomes Main decides itself.
//
//   - tool.approval_rejected: a person rejected a tool call. Derived from the
//     ai.elitea.security.v1.agent.approval event that recordApproval appends
//     in the ledger row's transaction (action agent.approval.rejected), by
//     the audit append observer (InstallAuditSignals). recordApproval
//     appends nothing on a replayed ledger write, so a replay adds no
//     signal. A rejection from a desktop local turn (path desktop) has
//     origin client (ADR-0058 decision 3: Main derives it from the local
//     turn commit), and only a commit at the signal contract gives one
//     (E9.8b): its event carries the reason signal_contract:<n>; a desktop
//     from before (no such reason) gives none.
//   - resource.breaker_tripped and, for the tool_failure_streak rule,
//     tool.failure_streak: derived from the ai.elitea.security.v1.agent.breaker
//     event that AgentBreaker.Trip appends in the suspension's transaction.
//     A suspension that got there first appends no event, so it gives no
//     signal.
//   - resource.cap_reached: a run stopped at a cap (the worker's cap, the
//     wall cap, the spend cap), and resource.suspended: a suspension start
//     or end. The repositories hand both to the safety signal hook
//     (safety.InstallSignalHook, SafetySignals) in the transaction that
//     records the fact.
//
// Every signal is ingested in the fact's transaction under a savepoint: a
// refused or failed signal is counted and dropped, and never fails or rolls
// back the approval, the trip, the cap stop or the suspension.
//
// Fields: identifiers, closed enumerations, numbers and the call's argument
// digest as the ledger row holds it. Never a tool argument, an answer, the
// suspension's free-text reason or detail, or the breaker's Reason()
// sentence.

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The types of this file.
const (
	TypeApprovalRejected = "tool.approval_rejected"
	TypeCapReached       = "resource.cap_reached"
	TypeBreakerTripped   = "resource.breaker_tripped"
	TypeFailureStreak    = "tool.failure_streak"
	TypeSuspended        = "resource.suspended"
)

// Labels of the runtime safety signals (LabelPath, LabelSource are shared).
const (
	LabelTriggerOrigin  = "trigger_origin:"
	LabelGuardrail      = "guardrail:"
	LabelTool           = "tool:"
	LabelToolkit        = "toolkit:"
	LabelCap            = "cap:"
	LabelStop           = "stop:"
	LabelRule           = "rule:"
	LabelUnit           = "unit:"
	LabelObserved       = "observed:"
	LabelThreshold      = "threshold:"
	LabelPhase          = "phase:"
	LabelScope          = "scope:"
	LabelResumeRequires = "resume_requires:"
)

// Facts of the source audit events, mirrored from internal/infra/db/repos
// (this package cannot import it; a test keeps them equal).
const (
	ApprovalRejectedAction = "agent.approval.rejected"
	BreakerTrippedAction   = "agent.breaker.tripped"
	ApprovalPathDesktop    = "desktop"
	// ApprovalSignalContractReason prefixes the reason code that names a
	// desktop commit's signal contract (repos.approvalSignalContractReason).
	ApprovalSignalContractReason = "signal_contract:"
	BreakerRuleToolStreak        = "tool_failure_streak"
	auditUserPrefix              = "user:"
)

// runtimeSafetyNamespace makes each signal's event id from its fact, so a
// redelivered audit event, a replayed output frame or a second pass over
// the same fact stores one signal (ingest is idempotent on the event id).
var runtimeSafetyNamespace = uuid.MustParse("3c7e1b90-5d2a-5f64-8e1b-9a4d2c6f0e73")

func runtimeSafetyEventID(parts ...string) string {
	return uuid.NewSHA1(runtimeSafetyNamespace, []byte(strings.Join(parts, "\x00"))).String()
}

// observesRuntimeSafety narrows the approval and breaker events to the
// rejected decision and the trip.
func observesRuntimeSafety(e securityaudit.SecurityEvent) bool {
	switch e.Type {
	case securityaudit.TypeAgentApproval:
		return e.Action == ApprovalRejectedAction
	case securityaudit.TypeAgentBreaker:
		return e.Action == BreakerTrippedAction
	}
	return false
}

// DeriveRuntimeSafetySignals answers the signals of one appended approval
// or breaker event: none for any other event.
func DeriveRuntimeSafetySignals(e securityaudit.SecurityEvent) []Input {
	switch {
	case e.Type == securityaudit.TypeAgentApproval && e.Action == ApprovalRejectedAction:
		if in, ok := DeriveApprovalRejectedSignal(e); ok {
			return []Input{in}
		}
	case e.Type == securityaudit.TypeAgentBreaker && e.Action == BreakerTrippedAction:
		return DeriveBreakerSignals(e)
	}
	return nil
}

// reasonCode answers the value of the reason code with prefix.
func reasonCode(reasons []string, prefix string) string {
	for _, r := range reasons {
		if v, ok := strings.CutPrefix(r, prefix); ok {
			return v
		}
	}
	return ""
}

// auditUser answers the user id of a "user:<id>" principal, or the zero id.
func auditUser(principal string) objectids.UserID {
	raw, ok := strings.CutPrefix(principal, auditUserPrefix)
	if !ok {
		return objectids.UserID{}
	}
	id, err := objectids.ParseUserID(raw)
	if err != nil || !id.Valid() {
		return objectids.UserID{}
	}
	return id
}

// argumentDigest answers the ledger's argument digest when it has the
// ledger's shape (sha256:<64 hex>), else "".
func argumentDigest(d string) string {
	hex, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(hex) != 64 {
		return ""
	}
	for _, c := range hex {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return d
}

// DeriveApprovalRejectedSignal answers the tool.approval_rejected of one
// agent.approval.rejected event: the person who rejected (a surrogate at
// ingest), the approval path, the trigger origin, the guardrail type, the
// tool and toolkit names and the argument digest, the run. False for an
// event with no project or no person.
func DeriveApprovalRejectedSignal(e securityaudit.SecurityEvent) (Input, bool) {
	user := auditUser(e.PrincipalRef)
	if e.ID == "" || !e.Project().Valid() || user.IsZero() {
		return Input{}, false
	}
	path := reasonCode(e.Reasons, "path:")
	if path == ApprovalPathDesktop && !desktopAtSignalContract(e.Reasons) {
		return Input{}, false
	}
	labels := []string{
		LabelPath + path,
		LabelTriggerOrigin + reasonCode(e.Reasons, "origin:"),
		LabelGuardrail + reasonCode(e.Reasons, "guardrail:"),
		LabelTool + e.ToolName,
		LabelToolkit + e.ToolkitName,
	}
	in := Input{
		EventID:     runtimeSafetyEventID(TypeApprovalRejected, e.ID),
		Time:        eventTime(e.Time),
		ProjectID:   e.Project(),
		Actor:       InputActor{Type: "user", UserID: user, Role: "subject"},
		ExecutionID: e.ExecutionID,
		Type:        TypeApprovalRejected,
		Disposition: DispositionRejected,
		Labels:      grammarLabels(labels),
		Origin:      OriginServer,
	}
	if path == ApprovalPathDesktop {
		in.Origin = OriginClient
	}
	if d := argumentDigest(e.ArgumentsDigest); d != "" {
		in.Evidence = &InputEvidence{Digest: d}
	}
	return in, true
}

// desktopAtSignalContract reports a desktop approval event whose commit
// was at the signal contract (localturn.SignalContractOutcomeKinds or
// above).
func desktopAtSignalContract(reasons []string) bool {
	contract, err := strconv.ParseInt(reasonCode(reasons, ApprovalSignalContractReason), 10, 64)
	return err == nil && contract >= localturn.SignalContractOutcomeKinds
}

// breakerNumber is an observed value or a threshold as an integer, or with
// two decimals.
func breakerNumber(raw string) string {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return ""
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// DeriveBreakerSignals answers the signals of one agent.breaker.tripped
// event: resource.breaker_tripped with the rule, the unit, the observed
// value and the threshold, on the agent (its application id) in its
// project; and for the tool_failure_streak rule also tool.failure_streak
// with the tool name and the run.
func DeriveBreakerSignals(e securityaudit.SecurityEvent) []Input {
	rule := reasonCode(e.Reasons, "rule:")
	app, err := objectids.ParseApplicationID(e.ResourceID)
	if e.ID == "" || rule == "" || !e.Project().Valid() || err != nil || !app.Valid() {
		return nil
	}
	at := eventTime(e.Time)
	actor := InputActor{Type: "system", ID: "agent_breaker", Role: "subject"}
	target := &Target{Type: "application", ID: app.String()}
	labels := []string{
		LabelRule + rule,
		LabelUnit + reasonCode(e.Reasons, "unit:"),
		LabelObserved + breakerNumber(reasonCode(e.Reasons, "observed:")),
		LabelThreshold + breakerNumber(reasonCode(e.Reasons, "threshold:")),
	}
	out := []Input{{
		EventID:     runtimeSafetyEventID(TypeBreakerTripped, e.ID),
		Time:        at,
		ProjectID:   e.Project(),
		Actor:       actor,
		Target:      target,
		Type:        TypeBreakerTripped,
		Disposition: DispositionSuspended,
		Labels:      grammarLabels(labels),
	}}
	if rule == BreakerRuleToolStreak {
		streak := Input{
			EventID:     runtimeSafetyEventID(TypeFailureStreak, e.ID),
			Time:        at,
			ProjectID:   e.Project(),
			Actor:       actor,
			Target:      &Target{Type: target.Type, ID: target.ID},
			ExecutionID: e.ExecutionID,
			Type:        TypeFailureStreak,
			Disposition: DispositionSuspended,
			Labels: grammarLabels([]string{
				LabelRule + rule, LabelTool + e.ToolName,
				LabelObserved + breakerNumber(reasonCode(e.Reasons, "observed:")),
				LabelThreshold + breakerNumber(reasonCode(e.Reasons, "threshold:")),
			}),
		}
		out = append(out, streak)
	}
	return out
}

func eventTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now().UTC()
	}
	return at.UTC()
}

// DeriveCapReachedSignal answers the resource.cap_reached of one cap stop:
// the cap's name and where it was stopped, on the run (ingest resolves its
// project, agent, release and conversation). False for a stop with no run
// or a cap outside the closed set.
func DeriveCapReachedSignal(stop safety.CapStop) (Input, bool) {
	if stop.ExecutionID == "" || stop.Cap == "" {
		return Input{}, false
	}
	switch stop.Source {
	case safety.CapStopWorker, safety.CapStopWallCap, safety.CapStopSpendCap:
	default:
		return Input{}, false
	}
	return Input{
		EventID: runtimeSafetyEventID(TypeCapReached, stop.ExecutionID,
			strconv.FormatUint(stop.Generation, 10), stop.Cap),
		Time:        eventTime(stop.At),
		ProjectID:   stop.ProjectID,
		Actor:       InputActor{Type: "system", ID: SignalProducerID, Role: "subject"},
		ExecutionID: stop.ExecutionID,
		Type:        TypeCapReached,
		Disposition: DispositionBlocked,
		Labels:      grammarLabels([]string{LabelCap + stop.Cap, LabelStop + string(stop.Source)}),
	}, true
}

// syntheticSelfTest reports the self-test's own suspension: source
// self_test on the synthetic agent (agent scope, project 0, application 0).
// Only that row gets the self-test's info severity; a row that claims the
// source on any other target is rated as a manual one.
func syntheticSelfTest(s safety.Suspension) bool {
	return s.Source == safety.SourceSelfTest && s.Target.Scope == safety.ScopeAgent &&
		s.Target.ProjectID.IsZero() && s.Target.ApplicationID.IsZero()
}

// suspensionSourceValue is the severity attribute's value of a suspension.
func suspensionSourceValue(s safety.Suspension) string {
	if s.Source == safety.SourceSelfTest && !syntheticSelfTest(s) {
		return SuspensionSourceManual
	}
	// A source outside the closed set (a newer writer this registry does
	// not know) is rated as a manual start: it still pages, where the
	// ledger would refuse the value and drop the signal.
	if !slices.Contains(suspensionSources, string(s.Source)) {
		return SuspensionSourceManual
	}
	return string(s.Source)
}

// DeriveSuspensionSignal answers the resource.suspended of one suspension
// start or end: the phase, the scope, the source and who may resume it;
// the project of a project or agent scope (the platform partition for the
// others), the agent's application id for agent scope, and the person who
// started or resumed it (none for a system source).
func DeriveSuspensionSignal(c safety.SuspensionChange) (Input, bool) {
	s := c.Suspension
	if !s.ID.Valid() || !s.Target.Scope.Valid() {
		return Input{}, false
	}
	disposition := DispositionSuspended
	switch c.Phase {
	case safety.SuspensionStart:
	case safety.SuspensionEnd:
		disposition = DispositionObserved
	default:
		return Input{}, false
	}
	in := Input{
		EventID:        runtimeSafetyEventID(TypeSuspended, s.ID.String(), string(c.Phase)),
		Time:           eventTime(c.At),
		Actor:          InputActor{Type: "system", ID: SignalProducerID, Role: "subject"},
		Type:           TypeSuspended,
		Disposition:    disposition,
		AttributeValue: suspensionSourceValue(s),
		Labels: grammarLabels([]string{
			LabelPhase + string(c.Phase), LabelScope + string(s.Target.Scope),
			LabelSource + string(s.Source), LabelResumeRequires + string(s.ResumeRequires),
		}),
	}
	if c.ActorID.Valid() {
		in.Actor = InputActor{Type: "user", UserID: c.ActorID, Role: "subject"}
	}
	if s.Target.Scope.ProjectScoped() && s.Target.ProjectID.Valid() {
		in.ProjectID = s.Target.ProjectID
		if s.Target.Scope == safety.ScopeAgent && s.Target.ApplicationID.Valid() {
			in.Target = &Target{Type: "application", ID: s.Target.ApplicationID.String()}
		}
	}
	return in, true
}

// SafetySignals is the safety signal hook (safety.InstallSignalHook) that
// ingests resource.cap_reached and resource.suspended through ingester in
// the fact's transaction (the hook runner holds the savepoint).
func SafetySignals(ingester *Ingester) safety.SignalHook {
	if ingester == nil {
		return nil
	}
	return safetySignals{ingester: ingester}
}

type safetySignals struct{ ingester *Ingester }

func (h safetySignals) CapStopped(ctx context.Context, tx pgx.Tx, stop safety.CapStop) error {
	in, ok := DeriveCapReachedSignal(stop)
	if !ok {
		return nil
	}
	return h.ingest(ctx, tx, in, "cap_stop:"+string(stop.Source))
}

func (h safetySignals) SuspensionChanged(ctx context.Context, tx pgx.Tx, c safety.SuspensionChange) error {
	in, ok := DeriveSuspensionSignal(c)
	if !ok {
		return nil
	}
	return h.ingest(ctx, tx, in, "suspension:"+c.Suspension.ID.String())
}

func (h safetySignals) ingest(ctx context.Context, tx pgx.Tx, in Input, source string) error {
	if _, err := h.ingester.Ingest(ctx, tx, in); err != nil {
		h.ingester.countDerivedFailure(err)
		h.ingester.logDropped(ctx, in, source, err)
		return err
	}
	return nil
}

// SelfTestFailure is one failed kill switch self-test pass (cmd/elitea-main
// adapts safety.SelfTestResult).
type SelfTestFailure struct {
	// SuspensionID is the synthetic suspension of the pass; the zero id when none was
	// written.
	SuspensionID objectids.ObjectID
	// Reason is one of safety.SelfTestFailure* (a closed set).
	Reason string
	At     time.Time
}

// DeriveSelfTestFailedSignal answers the platform.kill_switch_selftest_failed
// of one failed pass, in the platform partition. False for a reason
// outside the closed set.
func DeriveSelfTestFailedSignal(f SelfTestFailure) (Input, bool) {
	if !safety.ValidSelfTestFailure(f.Reason) {
		return Input{}, false
	}
	at := eventTime(f.At)
	labels := []string{LabelReason + f.Reason}
	if f.SuspensionID.Valid() {
		labels = append(labels, "suspension:"+f.SuspensionID.String())
	}
	return Input{
		EventID:     runtimeSafetyEventID(TypeSelfTestFailed, f.Reason, f.SuspensionID.String(), at.Format(time.RFC3339Nano)),
		Time:        at,
		Actor:       InputActor{Type: "system", ID: SignalProducerID, Role: "subject"},
		Type:        TypeSelfTestFailed,
		Disposition: DispositionObserved,
		Labels:      grammarLabels(labels),
	}, true
}

// IngestSelfTestFailure stores the signal of one failed self-test pass in
// tx. The ingester has counted any error; it is logged and returned.
func (i *Ingester) IngestSelfTestFailure(ctx context.Context, tx pgx.Tx, f SelfTestFailure) error {
	in, ok := DeriveSelfTestFailedSignal(f)
	if !ok {
		return nil
	}
	if _, err := i.Ingest(ctx, tx, in); err != nil {
		i.countDerivedFailure(err)
		i.logDropped(ctx, in, "kill_switch_selftest", err)
		return err
	}
	return nil
}
