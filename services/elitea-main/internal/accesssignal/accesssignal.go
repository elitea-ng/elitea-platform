// Package accesssignal carries the access refusals of Main's request path
// (ADR-0058 decision 3: the authorization decision and the role policy) to
// the security signal ledger, without making the code that refuses import
// the ledger.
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
	"sync"
	"time"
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
)

// Refusal is one refused request, as the code that refused it saw it. It
// holds ids, enumerations and registry names only: never the caller's own
// permission set, never a URL with ids, never text the caller typed.
type Refusal struct {
	Kind Kind
	// ProjectID is the partition: the project of a project route or of a
	// project-plane role change; 0 for the platform partition (the central
	// administration gate, the administration plane).
	ProjectID int64
	// UserID is the authenticated caller (0 when the request has none).
	UserID int64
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
