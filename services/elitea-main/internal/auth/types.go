package auth

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrPrincipalInactive means the principal store ANSWERED, and the answer is
// that this principal may not act: the row is gone, suspended, or does not
// match the identity the credential claimed. It is a 401.
var ErrPrincipalInactive = errors.New("authenticated principal is inactive")

// ErrPrincipalUnavailable means the principal store DID NOT ANSWER: a
// connection-pool timeout, a cancelled context, or any other dependency fault.
// It is a 5xx, and it is never a 401 (#537).
//
// THE TWO MUST NOT BE COLLAPSED. They carried the same status and the same
// body, so a load spike read as a session problem: the caller was told its
// principal is inactive when nothing about the principal had been read. The
// answer was wrong, no log line named the cause, and a real suspension could
// not be told apart from an outage after the fact.
//
// A refusal that is not ErrPrincipalInactive is treated as this one, and not
// the other way round. Fail-safe runs in that direction only: a fault reported
// as a suspension hides an outage, while a suspension reported as a fault is a
// caller who retries and is refused again.
var ErrPrincipalUnavailable = errors.New("authenticated principal could not be validated")

type ctxKey string

const ctxKeyUser ctxKey = "auth.user"
const ctxKeyAuthenticationSource ctxKey = "auth.source"

type AuthenticationSource uint8

const (
	AuthenticationSourceUnknown AuthenticationSource = iota
	AuthenticationSourceAPIKey
	AuthenticationSourceToken
	AuthenticationSourceSession
	AuthenticationSourceDevelopment
)

type User struct {
	ID          string   `json:"id"`                 // Compatibility owning-user ID after validation; use UserID/TokenID at security boundaries.
	UserID      string   `json:"user_id,omitempty"`  // Owning auth_core__user ID when resolved.
	TokenID     string   `json:"token_id,omitempty"` // auth_core__token ID when the source principal is a token.
	Email       string   `json:"email"`
	Name        string   `json:"name,omitempty"`
	Roles       []string `json:"roles"`
	Permissions []string `json:"permissions"`
	ProjectID   string   `json:"project_id,omitempty"`
	AuthType    string   `json:"auth_type,omitempty"`
	// TokenProjectID is the project this access token is bound to, or nil when
	// the token is unbound. Unbound is the default and stays the default: no
	// existing token carries a binding (ADR-0018, spec-llm-project-scope §3.2).
	//
	// Only a credential validator that READ THE BINDING FROM STORAGE may set
	// this field. It MUST NOT be derived from any request header, from the
	// token `name`, or from the principal `name`. The token name is
	// caller-supplied free text of up to 768 bytes, so a field derived from it
	// would be self-service authorization over another project's budget and
	// provider credentials (spec §7 invariant 2).
	TokenProjectID *objectids.ProjectID `json:"token_project_id,omitempty"`
	// TokenProjectActive reports whether the bound project is still active. It
	// is a tri-state on purpose:
	//
	//   nil   — the validator did not determine the state. Treat the binding
	//           as usable, which is the behaviour of every validator that
	//           reads no storage.
	//   true  — the bound project exists, is created, and is not suspended.
	//   false — the bound project is suspended, not created, or gone. The
	//           edge MUST refuse the request.
	//
	// A binding must not outlive membership (spec-llm-project-scope §7
	// invariant 3). Suspension revokes no binding, so the state is re-checked
	// here at resolution time. Only a credential validator that read the
	// project row from storage may set this field.
	TokenProjectActive *bool `json:"token_project_active,omitempty"`
	// NativeClientID is the registered native client (ADR-0025) whose access
	// token authenticated this request, "" for every other credential. Only
	// the native access-token validator (internal/nativeauth) sets it, from the
	// device session row it read; it is what makes a caller subject to the
	// minimum client version (`426`, coordinator decision 13) — a PAT or a
	// cookie caller is exempt. Never serialised: no forwarded or cached
	// principal can claim it.
	NativeClientID string `json:"-"`
	// NativePlatform is the platform of the native device session that
	// authenticated this request (elitea_auth.native_sessions.platform: ios,
	// android, macos, windows, linux, other), "" for every other credential.
	// Only the native access-token validator sets it, from the session row;
	// the client telemetry policy follows it (ADR-0058 §12,
	// application/clienttelemetry). Never serialised.
	NativePlatform string `json:"-"`
	// BrowserSessionRef is the NON-SECRET reference (browser_sessions.ref,
	// shared 0200) of the server-side browser session that authenticated
	// this request, 0 for every other credential. Only the browser session
	// reader sets it, from the row it read. Admission records it on the run
	// (execution_jobs.browser_session_ref) so a run joins the session's
	// audit events. Never serialised.
	BrowserSessionRef int64 `json:"-"`
	// BrowserSessionAuthenticatedAt is when the person behind that browser
	// session last authenticated (browser_sessions.authenticated_at, shared
	// 0262), zero for every other credential. Set only by the browser session
	// reader, beside BrowserSessionRef; it is what the recent-authentication
	// helper (apimw.RecentAuthentication, ADR-0059 R1.10) reads. Never
	// serialised: no forwarded or cached principal can claim a fresh sign-in.
	BrowserSessionAuthenticatedAt time.Time `json:"-"`
	// BrowserSessionProvider is the plane that created that session
	// (browsersession.ProviderOIDC, ProviderSAML, ProviderForm), "" for every
	// other credential. Set and serialised like BrowserSessionAuthenticatedAt.
	BrowserSessionProvider string `json:"-"`
	// BrowserSessionAuthenticationProven is TRUE when
	// BrowserSessionAuthenticatedAt is proof of an authentication, not the
	// moment of a sign-in that may have been silent (shared 0264, ADR-0059
	// R1.10b): an OIDC auth_time, a SAML AuthnInstant under ForceAuthn, or a
	// Form password entry. Set and serialised like
	// BrowserSessionAuthenticatedAt.
	BrowserSessionAuthenticationProven bool `json:"-"`
	// CredentialKind is the kind of credential that authenticated this
	// request (ADR-0059 decision 7; see CredentialKind). Only the code that
	// authenticated the credential sets it. The zero value resolves the empty
	// administration set. Never serialised.
	CredentialKind CredentialKind `json:"-"`
	// CredentialScopes are the scopes granted to an `mcp` session at consent
	// (ADR-0064 decision 4). Only the code that authenticated the session
	// sets them, from the session row; empty for every other credential.
	// Never serialised.
	CredentialScopes []string `json:"-"`
	// AssistantGrantID is the execution grant (ADR-0064 section 4) a run
	// principal acts under when the admin assistant's executor built it: the
	// id of the grant row, empty for every other principal. Only that
	// executor sets it, after it resolved the grant credential; it is never
	// serialised and never read from a request. With it, a `run` principal
	// holds its person's LIVE standing set for reads; without it a run token
	// holds no administration set.
	AssistantGrantID string `json:"-"`
	// AssistantTurnID is the turn of that grant (the assistant's conversation
	// turn), which the audit row of each of its calls names. Empty for every
	// other principal. Never serialised.
	AssistantTurnID string `json:"-"`
	// DefaultProjectID is the project an `mcp` session for the model endpoint
	// bills when a call names none (ADR-0064 A2.8), read from the session row.
	// It is a claim made at consent, not an entitlement: the /llm edge checks
	// the person's membership and the project's state again on every call.
	// Zero for every other credential. Never serialised.
	DefaultProjectID objectids.ProjectID `json:"-"`
	// CredentialFormat is the format of the personal access token that
	// authenticated this request: `v2` (elitea_pat_, a stored hash) or
	// `legacy` (the signed JWT), "" for every other credential (issue 2960).
	// Only the personal access token validator sets it. Never serialised.
	CredentialFormat string `json:"-"`
	// LegacyFormatWarned is true when a legacy-format personal access token
	// authenticated this request under ELITEA_PAT_LEGACY_FORMAT=warn (issue
	// 2961). The admin audit row of the request records it as
	// credential_format = legacy. Only the personal access token validator
	// sets it. Never serialised.
	LegacyFormatWarned bool `json:"-"`
}

// BoundProjectRefused reports a binding whose project is no longer usable.
// The caller must refuse the request rather than fall back to another project:
// a fallback moves the spend the suspension was meant to stop.
func (u User) BoundProjectRefused() bool {
	return u.TokenProjectID != nil && u.TokenProjectActive != nil && !*u.TokenProjectActive
}

// OwningUserID returns the database user that owns the authenticated identity.
// Token IDs are never accepted as author IDs. A fully validated token
// principal carries the token row in TokenID and its owner in both UserID and
// the compatibility ID used by legacy handlers. The ids are canonical GUID text
// (ADR-0068); a number, upper case, the nil GUID and any other text name no user.
func (u User) OwningUserID() (objectids.UserID, bool) {
	if u.UserID != "" {
		return validUserID(u.UserID)
	}
	if u.TokenID != "" || strings.EqualFold(u.AuthType, "token") {
		return objectids.UserID{}, false
	}
	return validUserID(u.ID)
}

func validUserID(value string) (objectids.UserID, bool) {
	return objectids.Param[objectids.UserID](value)
}

func UserFromContext(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(ctxKeyUser).(User)
	return u, ok
}

func ContextWithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, ctxKeyUser, u)
}

// ContextWithAuthenticatedUser records server-derived authentication
// provenance using an unexported context key. Public request headers cannot
// forge this marker. ContextWithUser intentionally does not add provenance so
// legacy call sites remain compatible while sensitive runtime routes fail
// closed unless they passed through the authentication middleware.
func ContextWithAuthenticatedUser(ctx context.Context, user User, source AuthenticationSource) context.Context {
	ctx = ContextWithUser(ctx, user)
	return context.WithValue(ctx, ctxKeyAuthenticationSource, source)
}

const ctxKeyRunExecution ctxKey = "auth.run_execution"

// ContextWithRunExecution records the execution that a verified run token is
// for. Only the middleware that verified the token sets it.
func ContextWithRunExecution(ctx context.Context, executionID string) context.Context {
	return context.WithValue(ctx, ctxKeyRunExecution, executionID)
}

// RunExecutionFromContext is the execution of the run token that
// authenticated the request, or "".
func RunExecutionFromContext(ctx context.Context) string {
	executionID, _ := ctx.Value(ctxKeyRunExecution).(string)
	return executionID
}

const ctxKeyCallingApplication ctxKey = "auth.calling_application"

// ContextWithCallingApplication records the client application a verified
// credential names, for example the OAuth client of an inbound MCP token
// (#1123). Only an authenticating middleware that verified the credential
// sets it; the governed security context records it as the caller's
// calling application. It is never an identity.
func ContextWithCallingApplication(ctx context.Context, application string) context.Context {
	return context.WithValue(ctx, ctxKeyCallingApplication, application)
}

// CallingApplicationFromContext answers the recorded calling application.
func CallingApplicationFromContext(ctx context.Context) (string, bool) {
	application, ok := ctx.Value(ctxKeyCallingApplication).(string)
	return application, ok && application != ""
}

func AuthenticationSourceFromContext(ctx context.Context) (AuthenticationSource, bool) {
	source, ok := ctx.Value(ctxKeyAuthenticationSource).(AuthenticationSource)
	return source, ok && source != AuthenticationSourceUnknown
}

func RuntimePrincipalFromContext(ctx context.Context) (User, bool) {
	user, ok := UserFromContext(ctx)
	if !ok || user.ID == "" {
		return User{}, false
	}
	source, ok := AuthenticationSourceFromContext(ctx)
	if !ok {
		return User{}, false
	}
	switch source {
	case AuthenticationSourceAPIKey, AuthenticationSourceToken, AuthenticationSourceSession:
		return user, true
	default:
		return User{}, false
	}
}
