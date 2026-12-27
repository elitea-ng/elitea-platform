// Package accesssignal carries the access refusals of Main's request path
// (ADR-0058 decision 3: the authorization decision, the role policy, and the
// authentication refusals of the sign-in planes, the attempt limiter and the
// authentication middleware) to the security signal ledger, without making
// the code that refuses import the ledger.
//
// The permission gate (internal/api/middleware) and the single refusal writer
// of the role policy (internal/adminaccess.Write) describe each refusal as a
// Refusal and hand it to the Sink that the request's context carries. The
// composition root (cmd/elitea-main) puts a sink on every request
// (Middleware) that offers the signal to the request-path buffer of
// internal/securitysignal; this package imports neither of them, so a package
// an internal listener reaches can refuse a request without importing
// internal/securitysignal (the internal listener surface gate).
//
// A sink never blocks and never fails: the refusal, its status, its body and
// its timing do not depend on it (ADR-0058 decision 4, "Every publish is
// asynchronous, also for a block"). A request with no sink sends nothing.
package accesssignal

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/trace"
)

// Kind is the signal type of a refusal.
type Kind string

const (
	// KindAuthzDenied is access.authz_denied: the caller lacks a permission
	// the permission gate requires (E2.6a, #2365).
	KindAuthzDenied Kind = "access.authz_denied"
	// KindEscalationRefused is access.escalation_refused: the role policy
	// refused a role or permission change (E2.9, #2570).
	KindEscalationRefused Kind = "access.escalation_refused"
	// KindCrossTenant is access.cross_tenant: a request reached into a
	// project outside the caller's reach (E2.6b, #2656). Its partition is
	// the project that was reached, decided by Check.
	KindCrossTenant Kind = "access.cross_tenant"
	// KindAuthnFailed is access.authn_failed: a sign-in failed (Form, OIDC,
	// SAML; E2.1, #2357) or the authentication middleware refused a
	// credential (session, token, device, principal, run token; E2.2,
	// #2358). The caller is not authenticated: the signal takes the
	// pre-authentication budget.
	KindAuthnFailed Kind = "access.authn_failed"
	// KindAuthnThrottled is access.authn_throttled: the sign-in attempt
	// limiter refused an attempt (E2.1, #2357). Pre-authentication budget.
	KindAuthnThrottled Kind = "access.authn_throttled"
	// KindAgentAdminRefused is access.agent_admin_refused: a call of the
	// administration MCP endpoint, or a token grant for it, was refused to a
	// person and a client that were both authenticated (ADR-0064 decision
	// 5). Reason is the severity attribute; EntityKind EntityMCPClient and
	// EntityID name the client. Authenticated budget.
	KindAgentAdminRefused Kind = "access.agent_admin_refused"
	// KindResourceRateLimited is resource.rate_limited: a limit refused a call
	// of an authenticated person (ADR-0058 decision 1). The administration
	// step runner raises it when the read limit of a person and client is
	// reached (ADR-0064 decision 5, "Rate limits"). EntityKind
	// EntityMCPClient and EntityID name the client, and Reason the limit.
	KindResourceRateLimited Kind = "resource.rate_limited"
	// KindAgentAdminClientAuthorized is access.agent_admin_client_authorized:
	// a person approved an administration MCP client. It is the one kind that
	// is not a refusal; it takes the same path, because the same request
	// raises it. Reason is the scope class, the severity attribute; Scopes are
	// the granted scopes; EntityID names the client.
	KindAgentAdminClientAuthorized Kind = "access.agent_admin_client_authorized"
	// KindAgentAdminConfirmationDeclined is
	// access.agent_admin_confirmation_declined: a person declined or cancelled
	// the confirmation of an agent's plan (ADR-0064 section 5, "Security
	// signals"). EntityID names the client that made the plan.
	KindAgentAdminConfirmationDeclined Kind = "access.agent_admin_confirmation_declined"
	// KindAgentAdminCriticalApplied is access.agent_admin_critical_applied: a
	// critical plan was applied from a client, on the approval of its person
	// (ADR-0064 section 5, "Rules for the critical apply from the client"). It
	// is raised for every such apply, is not coalesced and is a floor type.
	// EntityID names the client; Route is the tool of the plan.
	KindAgentAdminCriticalApplied Kind = "access.agent_admin_critical_applied"
)

// Check is what the signal's consumer must establish, off the request path,
// before a KindCrossTenant refusal becomes a signal. The code that refuses
// adds no database read: the consumer reads.
type Check uint8

const (
	// CheckNone: the refusing code already knows ProjectID exists and the
	// caller is not a member of it.
	CheckNone Check = iota
	// CheckProjectExists: ProjectID names the project that was asked for;
	// the signal is kept only when that project exists.
	CheckProjectExists
	// CheckProjectNonMember: as CheckProjectExists, and the caller is not a
	// member of it.
	CheckProjectNonMember
	// CheckEntityOwner: ProjectID is the project of the path, which does not
	// hold the entity. The signal is kept only when the entity exists in
	// exactly one other project and the caller is not a member of it; that
	// project becomes the partition.
	CheckEntityOwner
)

// EntityConversation is the entity kind of a CheckEntityOwner refusal: a
// conversation uuid (a chat attachment route names its conversation, so it
// is checked as the conversation).
const EntityConversation = "conversation"

// EntityMCPClient is the entity kind of a KindAgentAdminRefused refusal: the
// registered client id.
const EntityMCPClient = "mcp_client"

// Refusal is one refused request, as the code that refused it saw it. It
// holds ids, enumerations and registry names only: never the caller's own
// permission set, never a URL with ids, never text the caller typed.
type Refusal struct {
	Kind Kind
	// ProjectID is the partition: the project of a project route or of a
	// project-plane role change; 0 for the platform partition (the central
	// administration gate, the administration plane).
	ProjectID objectids.ProjectID
	// UserGUID is the authenticated caller (the zero id when the request has none).
	UserGUID objectids.UserID
	// Route is the matched route template (chi's RoutePattern), never the
	// path with its ids.
	Route string
	// Mode is the permission mode of the gate (administration, developer,
	// default).
	Mode string
	// Permissions are registry names only: the names the gate requires
	// (never more than the required set), or the permissions a refused role
	// change involves.
	Permissions []string
	// Code is the role policy's refusal code (KindEscalationRefused).
	Code string
	// Role is the role a refused role change is about (KindEscalationRefused).
	Role string
	// TraceID is the request's W3C trace id, empty without a span.
	TraceID string
	// Time is when the refusal was decided; zero means now.
	Time time.Time
	// Reason is why a KindCrossTenant, KindAuthnFailed or
	// KindAgentAdminRefused refusal was made
	// (the refusing code's closed enumeration, never caller text).
	Reason string
	// Check is what the consumer must establish for KindCrossTenant.
	Check Check
	// EntityKind and EntityID name the foreign entity of a CheckEntityOwner
	// refusal: an enumeration and a uuid, never a name. EntityID is carried
	// in the signal.
	EntityKind string
	EntityID   string
	// Scopes are the granted scopes of a KindAgentAdminClientAuthorized
	// (registered names only).
	Scopes []string
	// Plane names where an authentication refusal was decided
	// (KindAuthnFailed, KindAuthnThrottled): a sign-in plane (form, oidc,
	// saml) or the credential source of the middleware (session_cookie,
	// bearer_token, ...). An enumeration of the refusing code.
	Plane string
	// Stage is the limiter stage of a KindAuthnThrottled refusal
	// (browserauth.BrowserAttemptStage).
	Stage string
	// AccountIdentifier is the configured email of the account a failed
	// sign-in matched (a Form user whose login matched), never text the
	// caller typed. The consumer resolves it to the person off the request
	// path; it is never stored. Empty when no account matched.
	AccountIdentifier string
	// Authenticated marks an authentication refusal of a caller whose
	// credential and principal were both validated (a run token used
	// outside its project or execution): it takes the authenticated
	// budget. Every other authentication refusal is pre-authentication.
	Authenticated bool
	// ClientKey is the request's client key (Emit fills it from the
	// context): the trusted-proxy-resolved client address for IPv4, its /64
	// for IPv6; empty when the resolver could not interpret the request.
	// It is personal data: never logged.
	ClientKey string
}

// Sink receives each refusal. AccessRefused must not block.
type Sink interface {
	AccessRefused(Refusal)
}

// ClientKeyFunc answers a request's client key, and false when it cannot
// interpret the request. It must trust only what the deployment's trusted
// proxy list admits (browserauth.TrustedProxyResolver), never a header a
// client chose.
type ClientKeyFunc func(*http.Request) (string, bool)

type sinkKey struct{}

type clientKeyKey struct{}

// WithSink returns ctx carrying sink. A nil sink leaves ctx as it is.
func WithSink(ctx context.Context, sink Sink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, sinkKey{}, sink)
}

// SinkFrom returns the sink ctx carries, or nil.
func SinkFrom(ctx context.Context) Sink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(sinkKey{}).(Sink)
	return sink
}

// ClientKey answers the client key of the request ctx belongs to, resolved
// on first use (a request that refuses nothing resolves nothing), and ""
// when there is no resolver or it could not interpret the request.
func ClientKey(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	lazy, _ := ctx.Value(clientKeyKey{}).(func() string)
	if lazy == nil {
		return ""
	}
	return lazy()
}

// Middleware puts sink, and the request's lazily resolved client key, on
// every request. A nil sink is a pass-through; a nil clientKey records no
// address.
func Middleware(sink Sink, clientKey ClientKeyFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if sink == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := WithSink(r.Context(), sink)
			if clientKey != nil {
				ctx = context.WithValue(ctx, clientKeyKey{}, sync.OnceValue(func() string {
					key, ok := clientKey(r)
					if !ok {
						return ""
					}
					return key
				}))
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// Emit hands r to the sink ctx carries, if any. It fills Time when it is
// zero and ClientKey from the request. It never blocks beyond what the sink
// does, and the sink must not.
func Emit(ctx context.Context, r Refusal) {
	sink := SinkFrom(ctx)
	if sink == nil {
		return
	}
	if r.Time.IsZero() {
		r.Time = time.Now().UTC()
	}
	if r.ClientKey == "" {
		r.ClientKey = ClientKey(ctx)
	}
	sink.AccessRefused(r)
}

// RouteOf is the route template of the request, or "" when the router
// matches none (an unmatched request is never a template; ingest would
// drop it). A gate attached with Use on a mounted sub-router runs before
// chi has matched the endpoint, so the pattern so far ends in "/*": the
// template is then found from the root router, without changing the
// request's routing context.
func RouteOf(r *http.Request) string {
	rc := chi.RouteContext(r.Context())
	if rc == nil {
		return ""
	}
	pattern := rc.RoutePattern()
	if (pattern == "" || strings.HasSuffix(pattern, "*")) && rc.Routes != nil {
		path := r.URL.RawPath
		if path == "" {
			path = r.URL.Path
		}
		if found := rc.Routes.Find(chi.NewRouteContext(), r.Method, path); found != "" {
			pattern = found
		}
	}
	return pattern
}

// Request fills the request-derived fields of r: the route template (when
// empty) and the trace id. The caller sets the user.
func Request(req *http.Request, r Refusal) Refusal {
	if req == nil {
		return r
	}
	if r.Route == "" {
		r.Route = RouteOf(req)
	}
	if span := trace.SpanContextFromContext(req.Context()); span.HasTraceID() && r.TraceID == "" {
		r.TraceID = span.TraceID().String()
	}
	return r
}
