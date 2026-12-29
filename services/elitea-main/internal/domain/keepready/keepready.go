// Package keepready holds the agent version setting "Keep ready" of a built-in
// module (ADR-0073, issue 4812), and the one formula that estimates what a
// tool definition costs.
//
// The worker sends the model a short index of an agent's tools and reads a
// definition on request. An author who knows that a toolkit or a module is
// used in nearly every answer keeps it ready: its definitions are always sent.
//
// A toolkit's setting is on the link between the version and the toolkit
// (entity_tool_mapping.keep_ready). A module has no link, so its setting is the
// version meta key keep_ready_modules, beside internal_tools: the list of the
// modules that are kept ready. A version without the key keeps none ready.
package keepready

import (
	"errors"
	"unicode/utf8"
)

// MetaKey is the version meta key that lists the modules kept ready.
const MetaKey = "keep_ready_modules"

const (
	maxModules    = 32
	maxModuleName = 64
)

// ErrInvalid refuses a meta.keep_ready_modules that is not a list of module
// names.
var ErrInvalid = errors.New("meta.keep_ready_modules must be a list of module names")

// Check refuses a meta whose keep_ready_modules is present and is not a list of
// at most 32 names of 1 to 64 characters. A meta without the key is fine.
func Check(meta map[string]any) error {
	raw, present := meta[MetaKey]
	if !present || raw == nil {
		return nil
	}
	_, ok := read(raw)
	if !ok {
		return ErrInvalid
	}
	return nil
}

// Modules reads the modules a version meta keeps ready, in the order stored,
// without duplicates. A missing or malformed key keeps none.
func Modules(meta map[string]any) []string {
	names, _ := read(meta[MetaKey])
	return names
}

func read(raw any) ([]string, bool) {
	var list []any
	switch typed := raw.(type) {
	case []any:
		list = typed
	case []string:
		list = make([]any, len(typed))
		for i, name := range typed {
			list[i] = name
		}
	default:
		return nil, false
	}
	if len(list) > maxModules {
		return nil, false
	}
	names := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, entry := range list {
		name, ok := entry.(string)
		if !ok || name == "" || utf8.RuneCountInString(name) > maxModuleName {
			return nil, false
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names, true
}

// TokensOfBytes is the estimate of what a definition costs the model, from its
// size in bytes: bytes times 3/8. It is the only place the formula lives; the
// web app shows the number the server returns and has no formula of its own.
func TokensOfBytes(bytes int) int {
	if bytes <= 0 {
		return 0
	}
	return (bytes*3 + 7) / 8
}

// Drop removes a keep_ready_modules that Check would refuse, for the paths
// that take a version meta from a file (an import, a fork, an agent file) and
// have no one to answer 400 to: the version is made without the setting, which
// is its default. It reports whether it removed the key.
func Drop(meta map[string]any) bool {
	if Check(meta) == nil {
		return false
	}
	delete(meta, MetaKey)
	return true
}
