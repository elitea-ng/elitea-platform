package auth

import (
	"context"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
)

type ctxKeyInProcess struct{}

// ContextWithInProcessPrincipal marks a context as one that the process made
// itself for a read it runs for a person: the grouped read tools of the
// administration MCP endpoint (ADR-0064) call the real GET route of the
// console, through the router, in the same process.
//
// A context value cannot come from a network request, so only code of this
// process can set it. The Auth middleware serves a request that carries it as
// the person (after it has asked whether the person is active), instead of
// reading a credential, and the Audit middleware leaves the request out,
// because the step runner of the call writes the one audit row of it. Nothing
// else changes: every gate of the route runs as it does for the console.
func ContextWithInProcessPrincipal(ctx context.Context, user User) context.Context {
	return context.WithValue(ctx, ctxKeyInProcess{}, user)
}

// InProcessPrincipal answers the person an in-process read runs for.
func InProcessPrincipal(ctx context.Context) (User, bool) {
	user, ok := ctx.Value(ctxKeyInProcess{}).(User)
	return user, ok
}

type ctxKeyInProcessSignIn struct{}

// ContextWithInProcessSignIn records, on a context the process made itself, that
// the person behind an in-process principal signed in recently. The step runner
// of the administration plans sets it for a step it has already admitted with
// the recent sign-in check of the console request (adminaccess.Admit), so the
// critical route that the step calls does not ask a second time for something
// that an in-process call cannot carry: it has no browser session of its own.
//
// Like ContextWithInProcessPrincipal it cannot come from a network request. It
// proves nothing without that principal, and the check that reads it
// (apimw.RecentAuthentication) accepts it only for a console credential.
func ContextWithInProcessSignIn(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKeyInProcessSignIn{}, true)
}

// InProcessSignIn reports whether the process vouched for a recent sign-in on
// this context.
func InProcessSignIn(ctx context.Context) bool {
	vouched, _ := ctx.Value(ctxKeyInProcessSignIn{}).(bool)
	return vouched
}

type ctxKeyInProcessApproval struct{}

// InProcessApproval is the approval of a critical plan that this call consumed,
// as the route sees it: for ONE method and ONE route pattern, the step the apply
// admitted it for, and for the entries of the action table that step is. A route
// that carries many entries (the Configuration sections share one pattern) is
// opened for those entries only.
type InProcessApproval struct {
	Method, Pattern string
	// Actions are the names of the entries the step was admitted as.
	Actions []string
}

// ContextWithInProcessApproval records, on a context the process made itself,
// that the step about to call the console's route (method and pattern) was
// admitted with the approval of its plan, consumed in this very call
// (ADR-0064 section 5, "Rules for the critical apply from the client").
//
// Like ContextWithInProcessPrincipal it cannot come from a network request, and
// it is made only from a valid *approvals.Consumed: the proof that a consume took
// the approval in the lease transaction. A nil or zero proof leaves the context
// as it was. The route's gate honours it only together with an in-process
// principal of the admin MCP kind, only for this method and pattern, and never
// for an entry marked console only. It is not a recent sign-in: nothing that
// asks for one reads it.
func ContextWithInProcessApproval(ctx context.Context, consumed *approvals.Consumed, method, pattern string, actions ...string) context.Context {
	if !consumed.Valid() || method == "" || pattern == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxKeyInProcessApproval{}, InProcessApproval{Method: method, Pattern: pattern, Actions: slices.Clone(actions)})
}

// InProcessApprovalOf answers the approval the process vouched for on ctx.
func InProcessApprovalOf(ctx context.Context) (InProcessApproval, bool) {
	approval, ok := ctx.Value(ctxKeyInProcessApproval{}).(InProcessApproval)
	return approval, ok
}
