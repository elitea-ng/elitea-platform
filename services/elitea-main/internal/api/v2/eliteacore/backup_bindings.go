package eliteacore

import (
	"context"
	"strings"
)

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

// restoreSecretReferences puts back into kept the fields of original whose value
// is a reference to a secret ({{secret.<name>}}) and that the removal of secret
// fields took out. A reference holds no value; a restore that carries passwords
// and keys has written the secret it names. Nested maps are followed.
func restoreSecretReferences(original, kept map[string]any) {
	for key, value := range original {
		switch typed := value.(type) {
		case string:
			if strings.HasPrefix(typed, "{{secret.") && strings.HasSuffix(typed, "}}") {
				if _, there := kept[key]; !there {
					kept[key] = typed
				}
			}
		case map[string]any:
			if child, ok := kept[key].(map[string]any); ok {
				restoreSecretReferences(typed, child)
			}
		}
	}
}
