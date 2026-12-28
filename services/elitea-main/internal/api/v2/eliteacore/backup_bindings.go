package eliteacore

import (
	"context"
	"strings"
)

// keptBindings are the references that a restore of passwords and keys may keep
// in the toolkits it writes: the saved credentials (by their title now) and the
// secrets (by their name now) that this very restore wrote.
type keptBindings struct {
	titles  map[string]bool
	secrets map[string]bool
}

type keptBindingsKey struct{}

// withKeptBindings marks an import as one that keeps the references that the
// restore itself wrote, and no other. Every other reference is dropped and
// listed for the person to enter or choose again.
func withKeptBindings(ctx context.Context, titles, secrets []string) context.Context {
	kept := keptBindings{titles: map[string]bool{}, secrets: map[string]bool{}}
	for _, title := range titles {
		kept.titles[title] = true
	}
	for _, name := range secrets {
		kept.secrets[name] = true
	}
	return context.WithValue(ctx, keptBindingsKey{}, kept)
}

func keptBindingsOf(ctx context.Context) (keptBindings, bool) {
	kept, ok := ctx.Value(keptBindingsKey{}).(keptBindings)
	return kept, ok
}

// boundToolkitSettings is unboundToolkitSettings, except that a reference to a
// secret that this restore wrote and a binding to a credential that this restore
// wrote keep their place. Everything else is dropped and named.
func boundToolkitSettings(settings map[string]any, kept keptBindings) (map[string]any, []string) {
	out, dropped := unboundToolkitSettings(settings)
	back := map[string]bool{}
	rebind(settings, out, kept, "", back)
	names := make([]string, 0, len(dropped))
	for _, name := range dropped {
		if !back[name] {
			names = append(names, name)
		}
	}
	return out, names
}

// rebind puts back into out the entries of original that unboundToolkitSettings
// took out and that this restore wrote. Paths follow stripCredentials.
func rebind(original, out map[string]any, kept keptBindings, prefix string, back map[string]bool) {
	for key, value := range original {
		path := prefix + key
		there, present := out[key]
		switch typed := value.(type) {
		case string:
			if present {
				continue
			}
			if name, ok := wholeSecretReference(typed); ok && kept.secrets[name] {
				out[key] = typed
				back[path] = true
			}
		case map[string]any:
			if present {
				if child, ok := there.(map[string]any); ok {
					rebind(typed, child, kept, path+".", back)
				}
				continue
			}
			if isConfigurationReference(typed) {
				if title, ok := typed["elitea_title"].(string); ok && kept.titles[title] {
					out[key] = typed
					back[path] = true
				}
			}
		}
	}
}

// wholeSecretReference reads the name of a value that is exactly one reference.
func wholeSecretReference(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "{{secret.") || !strings.HasSuffix(value, "}}") {
		return "", false
	}
	name := strings.TrimSuffix(strings.TrimPrefix(value, "{{secret."), "}}")
	if name == "" || strings.Contains(name, "{") || strings.Contains(name, "}") || name == "withheld_on_export" {
		return "", false
	}
	return name, true
}
