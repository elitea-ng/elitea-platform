package secrethosts

import (
	"context"
	"errors"
	"strings"
)

type storedKey struct{}

// ForExpandedSettings is ForSettings for settings whose references are already
// expanded. stored is the same document before the expansion: a refusal names a
// host only when stored holds it as plain text.
func ForExpandedSettings(ctx context.Context, typ string, stored, expanded map[string]any) context.Context {
	return context.WithValue(ForSettings(ctx, typ, expanded), storedKey{}, stored)
}

// NamePlainHostOnly returns err without the host of a refusal when that host is
// not plain text in what was stored. An address can come from a secret, and then
// its host is a part of the value of that secret, which no message and no log
// line may show. doc is the document as it was stored, before the expansion.
func NamePlainHostOnly(ctx context.Context, doc map[string]any, err error) error {
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Host == "" {
		return err
	}
	if _, plain := plainHosts(ctx, doc)[hostKey(refusal.Host)]; plain {
		return err
	}
	unnamed := *refusal
	unnamed.Host = ""
	return &unnamed
}

// plainHosts are the hosts that may be named: those of the stored document
// without its references, and those the caller gave in ctx.
func plainHosts(ctx context.Context, doc map[string]any) map[string]struct{} {
	scope, _ := ScopeFrom(ctx)
	destinations := append([]string{}, DestinationsFrom(ctx)...)
	for _, list := range FieldDestinationsFrom(ctx) {
		destinations = append(destinations, list...)
	}
	if stored, expanded := ctx.Value(storedKey{}).(map[string]any); expanded {
		// What the scope inherited was read from the expanded settings.
		doc = stored
	} else {
		destinations = append(destinations, scope.Inherited...)
	}
	plain, _ := withoutReferences(doc, 0).(map[string]any)
	declared, _ := Declare(scope.Type, plain)
	destinations = append(append(destinations, declared...), DestinationsIn(plain)...)

	hosts := make(map[string]struct{}, len(destinations))
	for _, destination := range destinations {
		host := destination
		if !strings.HasPrefix(destination, "*.") {
			host = HostOf(destination)
		}
		if host != "" {
			hosts[hostKey(host)] = struct{}{}
		}
	}
	return hosts
}

func hostKey(host string) string { return strings.ToLower(host) }

// withoutReferences copies a document without the strings that hold a
// {{secret.NAME}} reference.
func withoutReferences(value any, depth int) any {
	if depth > 32 {
		return nil
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = withoutReferences(item, depth+1)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, withoutReferences(item, depth+1))
		}
		return out
	case string:
		if strings.Contains(typed, "{{secret.") {
			return nil
		}
	}
	return value
}
