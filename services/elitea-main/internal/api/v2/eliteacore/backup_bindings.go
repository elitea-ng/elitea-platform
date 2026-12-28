package eliteacore

import "context"

type keptBindingsKey struct{}

// withKeptBindings marks an import as one that keeps the references of toolkits
// to saved credentials and to secrets. Only a restore of a backup that carries
// passwords and keys sets it, after it has written them.
func withKeptBindings(ctx context.Context) context.Context {
	return context.WithValue(ctx, keptBindingsKey{}, true)
}

func bindingsKept(ctx context.Context) bool {
	kept, _ := ctx.Value(keptBindingsKey{}).(bool)
	return kept
}
