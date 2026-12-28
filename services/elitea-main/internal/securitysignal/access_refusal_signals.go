package securitysignal

// The request-path access refusals of Main (ADR-0058 decision 3): the
// permission gate's access.authz_denied (E2.6a, #2365) and the role policy's
// access.escalation_refused (E2.9, #2570).
//
// The code that refuses (internal/api/middleware, internal/adminaccess.Write)
// describes the refusal as an accesssignal.Refusal and hands it to the sink
// the request carries; AccessRefusalSignals is that sink. It turns the
// refusal into one Input and offers it to the request-path buffer's
// AUTHENTICATED budget (the caller was authenticated: both refusals run after
// the principal was resolved), so a pre-authentication flood cannot crowd it
// out. Offer never blocks: a full budget drops and counts.
//
// The event id is a fresh random uuid: a refused request has no source
// record, and each refusal is one event. The coalescing window (60 seconds
// per dedup key) bounds the rows of a client that repeats one refused call;
// the rule counters see every one.

import (
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// The access refusal types.
const (
	TypeAuthzDenied       = "access.authz_denied"
	TypeEscalationRefused = "access.escalation_refused"
	// TypeResourceRateLimited is the gateway's rate limit type, which the
	// administration step runner also raises for the read limit of an admin
	// MCP client (ADR-0064 decision 5).
	TypeResourceRateLimited = "resource.rate_limited"
)

// The labels of an access refusal.
const (
	// LabelMode is the permission mode of the gate.
	LabelMode = "mode:"
	// LabelPermission is one permission the refusal names, by its registry
	// name: a permission the gate requires, or one a refused role change
	// involves. Never the caller's own set.
	LabelPermission = "permission:"
	// LabelStage is the sign-in attempt limiter's stage.
	LabelStage = "stage:"
)

// AccessRefusalSignals offers each access refusal to Buffer's authenticated
// budget. A nil Buffer sends nothing.
type AccessRefusalSignals struct {
	Buffer *Buffer
}

var _ accesssignal.Sink = AccessRefusalSignals{}

// AccessRefused offers one refusal's signal. It never blocks.
func (s AccessRefusalSignals) AccessRefused(r accesssignal.Refusal) {
	if s.Buffer == nil {
		return
	}
	in, ok := DeriveAccessRefusalSignal(r)
	if !ok {
		return
	}
	s.Buffer.Offer(BudgetOfRefusal(r), in)
}

// BudgetOfRefusal is the buffer budget of a refusal: an authentication
// refusal (a failed sign-in, a refused credential, a limiter refusal) has no
// authenticated caller and takes the pre-authentication budget, where a
// flood is aggregated per reason and client key per second (preauth.go).
// Every other access refusal runs after the principal was resolved.
func BudgetOfRefusal(r accesssignal.Refusal) Budget {
	switch r.Kind {
	case accesssignal.KindAuthnFailed, accesssignal.KindAuthnThrottled:
		if r.Authenticated {
			// The credential and the principal were validated (a run
			// token outside its scope): an authenticated caller.
			return BudgetAuthenticated
		}
		return BudgetPreAuth
	}
	return BudgetAuthenticated
}

// DeriveAccessRefusalSignal answers the Input of one access refusal, and
// false for a kind this package does not know.
func DeriveAccessRefusalSignal(r accesssignal.Refusal) (Input, bool) {
	var in Input
	switch r.Kind {
	case accesssignal.KindAuthzDenied:
		in = Input{Type: TypeAuthzDenied}
		if r.Mode != "" {
			in.Labels = append(in.Labels, LabelMode+r.Mode)
		}
		if r.Code != "" {
			// Why the gate refused (middleware.AuthzReason*).
			in.Labels = append(in.Labels, LabelReason+r.Code)
		}
	case accesssignal.KindEscalationRefused:
		if r.Code == "" {
			return Input{}, false
		}
		// The registry keys the severity by the refusal code.
		in = Input{Type: TypeEscalationRefused, AttributeValue: r.Code}
		in.Labels = append(in.Labels, LabelCode+r.Code)
		if r.Role != "" {
			in.Labels = append(in.Labels, LabelRole+r.Role)
		}
	case accesssignal.KindAuthnFailed:
		if r.Reason == "" {
			return Input{}, false
		}
		in = Input{Type: string(accesssignal.KindAuthnFailed)}
		in.Labels = append(in.Labels, LabelReason+r.Reason)
		if r.Plane != "" {
			in.Labels = append(in.Labels, LabelPlane+r.Plane)
		}
		if !r.UserGUID.Valid() {
			// The configured email of the account a failed sign-in
			// matched: ingest resolves it to the person, or drops it.
			in.AccountIdentifier = r.AccountIdentifier
			in.AccountIsTarget = r.AccountIdentifier != ""
		}
	case accesssignal.KindAuthnThrottled:
		if r.Stage == "" {
			return Input{}, false
		}
		in = Input{Type: string(accesssignal.KindAuthnThrottled)}
		in.Labels = append(in.Labels, LabelStage+r.Stage)
		if r.Plane != "" {
			in.Labels = append(in.Labels, LabelPlane+r.Plane)
		}
	case accesssignal.KindAgentAdminRefused:
		if r.Reason == "" {
			return Input{}, false
		}
		in = Input{Type: TypeAgentAdminRefused, AttributeValue: r.Reason}
		in.Labels = append(in.Labels, LabelReason+r.Reason)
		if r.EntityKind == accesssignal.EntityMCPClient && r.EntityID != "" {
			// What the refusal burst rule groups by, with the person.
			in.Target = &Target{Type: TargetTypeMCPClient, ID: r.EntityID}
		}
	case accesssignal.KindAgentAdminConfirmationDeclined:
		if r.EntityKind != accesssignal.EntityMCPClient || r.EntityID == "" {
			return Input{}, false
		}
		in = Input{Type: TypeAgentAdminConfirmationDeclined, Target: &Target{Type: TargetTypeMCPClient, ID: r.EntityID}}
	case accesssignal.KindAgentAdminCriticalApplied:
		if r.EntityKind != accesssignal.EntityMCPClient || r.EntityID == "" {
			return Input{}, false
		}
		in = Input{Type: TypeAgentAdminCriticalApplied, Target: &Target{Type: TargetTypeMCPClient, ID: r.EntityID}}
	case accesssignal.KindResourceRateLimited:
		in = Input{Type: TypeResourceRateLimited}
		if r.Reason != "" {
			in.Labels = append(in.Labels, LabelReason+r.Reason)
		}
		if r.EntityKind == accesssignal.EntityMCPClient && r.EntityID != "" {
			in.Target = &Target{Type: TargetTypeMCPClient, ID: r.EntityID}
		}
	case accesssignal.KindAgentAdminClientAuthorized:
		if r.Reason == "" || r.EntityKind != accesssignal.EntityMCPClient || r.EntityID == "" {
			return Input{}, false
		}
		in = Input{Type: TypeAgentAdminClientAuthorized, AttributeValue: r.Reason,
			Target: &Target{Type: TargetTypeMCPClient, ID: r.EntityID}}
		for _, scope := range r.Scopes {
			in.Labels = append(in.Labels, LabelScope+scope)
		}
	case accesssignal.KindCrossTenant:
		var ok bool
		if in, ok = crossTenantInput(r); !ok {
			return Input{}, false
		}
	default:
		return Input{}, false
	}
	for _, p := range r.Permissions {
		if p != "" {
			in.Labels = append(in.Labels, LabelPermission+p)
		}
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return Input{}, false
	}
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	in.EventID = id.String()
	in.Time = at.UTC()
	in.ProjectID = r.ProjectID
	in.Actor = InputActor{Type: "unknown", Role: "subject"}
	if r.UserGUID.Valid() {
		in.Actor = InputActor{Type: "user", UserID: r.UserGUID, Role: "subject"}
	}
	in.TraceID = traceIDOf(r.TraceID)
	in.Disposition = DispositionRejected
	if r.Kind == accesssignal.KindAuthnThrottled || r.Kind == accesssignal.KindResourceRateLimited {
		// The registry admits only throttled for the limiter's refusal.
		in.Disposition = DispositionThrottled
	}
	switch r.Kind {
	case accesssignal.KindAgentAdminRefused, accesssignal.KindAgentAdminConfirmationDeclined:
		in.Disposition = DispositionBlocked
	case accesssignal.KindAgentAdminClientAuthorized, accesssignal.KindAgentAdminCriticalApplied:
		in.Disposition = DispositionObserved
	}
	// The matched route template; ingest keeps it only when the router's
	// table holds it (Ingester.SetRoutes).
	in.API = r.Route
	// The client key: kept in clear in the side column (an access.* type)
	// until erasure, retention, or the E7.4 truncation; chained as a keyed
	// digest.
	in.ClientKey = r.ClientKey
	return in, true
}
