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
