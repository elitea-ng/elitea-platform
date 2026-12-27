package auth

import "context"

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
