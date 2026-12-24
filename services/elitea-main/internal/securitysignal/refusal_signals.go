package securitysignal

// Existing refusals become signals (ADR-0058 E2.7, issue #2366).
//
// Three refusals are decided and recorded elsewhere; each gives one signal,
// derived from the record, never from a second decision:
//
//   - a denied governed credential decision: the decision event
//     (action credential.use) or the agent.session event that the credential
//     broker appends with effect deny gives one access.credential_denied, in
//     the transaction that appended the event (the append observer,
//     InstallAuditSignals). Deny decisions of other actions (agent
//     lifecycle, memory, workforce, approvals, definition digests, mandates)
//     stay audit rows;
//   - a refused delegation the worker reports: each refused notice that
//     projectDelegationNotice accepts gives one access.delegation_refused,
//     in the transaction that accepts the frame (DelegationRefusedSignals,
//     installed through delegationnotice.InstallRefusalHook). A narrowed
//     notice gives none;
//   - a refused inbound remote agent assertion: each of the three refusals
//     of the MCP endpoint gives one access.delegation_refused, through the
//     request-path buffer (RemoteAgentRefusalSignals), because the refusal is
//     answered on a request. They all take the pre-authentication budget: a
//     refused assertion is unverified whoever presented it, so a signed-in
//     caller sending refused assertions cannot crowd the authenticated
//     budget that other detections about signed-in callers rely on.
//
// Idempotency: each signal's event id is derived from its source (the audit
// event id, or the notice id and the execution id), so a retried
// transaction or a replayed frame yields one row.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationnotice"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The two signal types of the derived refusals.
const (
	TypeCredentialDenied  = "access.credential_denied"
	TypeDelegationRefused = "access.delegation_refused"
)

// CredentialUseAction is the decision event action of a governed credential
// decision (credentialbroker). An agent.session event is a credential
// decision whatever its action (agent_session.open, agent_session.credential).
const CredentialUseAction = "credential.use"

// Labels of the derived refusals.
const (
	// LabelDecision names the decision id of a credential decision.
	LabelDecision = "decision:"
	// LabelReason is one reason code of the refusal.
	LabelReason = "reason:"
	// LabelEdge is the composition edge kind of a refused delegation.
	LabelEdge = "edge:"
	// LabelCode is the refusal code of a remote agent assertion.
	LabelCode = "code:"
)

// refusalSignalNamespace makes a derived refusal's event id from its source
// (UUIDv5): a redelivered source gives the same signal id. The signal never
// reuses the source's own id.
var refusalSignalNamespace = uuid.MustParse("3a5d8f21-6c4b-5e9a-8d17-4f0b2c6e9a31")

func refusalEventID(source, signalType string) string {
	return uuid.NewSHA1(refusalSignalNamespace, []byte(source+"\x00"+signalType)).String()
}

// isCredentialDenial reports a deny of a governed credential decision.
func isCredentialDenial(e securityaudit.SecurityEvent) bool {
	if e.Effect != securityaudit.EffectDeny {
		return false
	}
	switch e.Type {
	case securityaudit.TypeDecision:
		return e.Action == CredentialUseAction
	case securityaudit.TypeAgentSession:
		return true
	}
	return false
}

// DeriveCredentialDeniedSignal answers the access.credential_denied of one
// appended decision or agent.session event with effect deny, and false for
// any other event. The signal names the event (label audit_event, and the
// decision id as label decision when the event has one) and carries as many
// reason codes as the 16-label bound of ingest leaves (14 with a decision
// id, 15 without); the named event holds them all. The actor is the person
// only when the principal is a user; the partition is the decision's
// project (0: the platform).
//
// src_endpoint names the elitea-worker only for a credential.use decision:
// the broker decides one only for a redemption that the content server
// serves to a verified worker's claimed run. An agent.session event is
// appended by the in-process agent identity broker and does not record who
// asked, so it carries no src_endpoint (a Detection Finding in OCSF).
func DeriveCredentialDeniedSignal(e securityaudit.SecurityEvent) (Input, bool) {
	if !isCredentialDenial(e) {
		return Input{}, false
	}
	labels := []string{LabelAuditEvent + e.ID}
	if e.DecisionID != "" {
		labels = append(labels, LabelDecision+e.DecisionID)
	}
	for _, reason := range e.Reasons {
		if len(labels) == maxLabels {
			break
		}
		labels = append(labels, LabelReason+reason)
	}
	in := Input{
		EventID:     refusalEventID("audit_event:"+e.ID, TypeCredentialDenied),
		Time:        e.Time,
		ProjectID:   max(e.TenantProjectID, 0),
		Actor:       userActorOf(e.PrincipalRef),
		ExecutionID: e.ExecutionID,
		TraceID:     traceIDOf(e.CorrelationID),
		Type:        TypeCredentialDenied,
		Disposition: DispositionRejected,
		Labels:      labels,
		API:         e.Action,
	}
	if e.Type == securityaudit.TypeDecision {
		in.SourceService = "elitea-worker"
	}
	return in, true
}

// traceIDOf is the correlation id when it is a W3C trace id, else empty: a
// correlation id of another form is not a grammar drop on every signal.
func traceIDOf(correlation string) string {
	if id, ok := TraceID(correlation); ok {
		return id
	}
	return ""
}

// userActorOf is the person a principal reference names ("user:<id>"), or
// an unknown actor: a workload or an agent principal is never passed as a
// person.
func userActorOf(principal string) InputActor {
	if id, ok := strings.CutPrefix(principal, "user:"); ok {
		if userID, err := strconv.ParseInt(id, 10, 64); err == nil && userID > 0 {
			return InputActor{Type: "user", UserID: userID, Role: "subject"}
		}
	}
	return InputActor{Type: "unknown", Role: "subject"}
}

// DeriveDelegationRefusedSignal answers the access.delegation_refused of one
// accepted delegation notice, and false for a notice that is not a refusal.
// The calling agent is the actor, the notice reason and the edge kind are
// labels, and the execution attributes it to its run.
func DeriveDelegationRefusedSignal(r delegationnotice.Refusal) (Input, bool) {
	n := r.Notice
	if n.Kind != "refused" || n.ID == "" || r.ExecutionID == "" {
		return Input{}, false
	}
	actor := InputActor{Type: "agent", Role: "subject"}
	if n.Edge.CallerID > 0 {
		actor.ID = strconv.FormatInt(n.Edge.CallerID, 10)
	} else {
		actor.Type = "unknown"
	}
	labels := []string{LabelReason + n.Reason, LabelEdge + n.Edge.Kind}
	if n.Code != "" {
		labels = append(labels, LabelCode+n.Code)
	}
	at := r.At
	if at.IsZero() {
		at = time.Now()
	}
	return Input{
		EventID:     refusalEventID("delegation_notice:"+r.ExecutionID+"\x00"+n.ID, TypeDelegationRefused),
		Time:        at,
		ProjectID:   max(r.ProjectID, 0),
		Actor:       actor,
		ExecutionID: r.ExecutionID,
		Type:        TypeDelegationRefused,
		Disposition: DispositionRejected,
		Labels:      labels,
		// The worker refused the delegation across this edge.
		API:           "delegation." + n.Edge.Kind,
		SourceService: "elitea-worker",
	}, true
}

// DelegationRefusedSignals is the delegation notice hook that ingests the
// signal of a refused notice in the transaction that accepts its frame. The
// hook runner holds a savepoint; an error is counted here and returned, so
// the runner rolls the savepoint back and the frame is still accepted.
func DelegationRefusedSignals(ingester *Ingester) delegationnotice.RefusalHook {
	return func(ctx context.Context, tx pgx.Tx, r delegationnotice.Refusal) error {
		in, ok := DeriveDelegationRefusedSignal(r)
		if !ok {
			return nil
		}
		if _, err := ingester.Ingest(ctx, tx, in); err != nil {
			ingester.countDerivedFailure(err)
			ingester.logDropped(ctx, in, "delegation_notice", err)
			return err
		}
		return nil
	}
}

// RemoteAgentRefusal is one refused inbound remote agent assertion, as the
// MCP endpoint answered it (cmd/elitea-main adapts the endpoint's own type).
type RemoteAgentRefusal struct {
	// AuditEventID is the id of the refusal's security audit event, empty
	// when that event could not be written.
	AuditEventID string
	// RefusalID makes the signal's event id: the audit event id, or a fresh
	// id when there is none.
	RefusalID string
	Time      time.Time
	ProjectID objectids.ProjectID
	// UserID is the authenticated person (0: none).
	UserID int64
	// Code is the refusal code (remoteagent.Code*).
	Code string
	// Operation is the operation the refused call named (mcp.endpoint,
	// mcp.tools_call).
	Operation string
	TraceID   string
}

// DeriveRemoteAgentRefusalSignal answers the access.delegation_refused of
// one inbound refusal. A call from outside has no src_endpoint until the
// exported form of a client address is defined (#2365).
func DeriveRemoteAgentRefusalSignal(r RemoteAgentRefusal) (Input, bool) {
	if r.RefusalID == "" || r.Code == "" {
		return Input{}, false
	}
	actor := InputActor{Type: "unknown", Role: "subject"}
	if r.UserID > 0 {
		actor = InputActor{Type: "user", UserID: r.UserID, Role: "subject"}
	}
	labels := []string{LabelCode + r.Code}
	if r.AuditEventID != "" {
		labels = append(labels, LabelAuditEvent+r.AuditEventID)
	}
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	return Input{
		EventID:     refusalEventID("remote_agent:"+r.RefusalID, TypeDelegationRefused),
		Time:        at,
		ProjectID:   max(r.ProjectID, 0),
		Actor:       actor,
		TraceID:     traceIDOf(r.TraceID),
		Type:        TypeDelegationRefused,
		Disposition: DispositionRejected,
		Labels:      labels,
		API:         r.Operation,
	}, true
}

// RemoteAgentRefusalSignals offers the signal of each inbound refusal to
// the request-path buffer's pre-authentication budget, whether or not the
// request has a person (see the package comment). It never blocks the
// request; a full budget drops and counts.
type RemoteAgentRefusalSignals struct {
	Buffer *Buffer
}

// RemoteAgentRefused offers one refusal's signal.
func (s RemoteAgentRefusalSignals) RemoteAgentRefused(r RemoteAgentRefusal) {
	if s.Buffer == nil {
		return
	}
	in, ok := DeriveRemoteAgentRefusalSignal(r)
	if !ok {
		return
	}
	s.Buffer.Offer(BudgetPreAuth, in)
}
