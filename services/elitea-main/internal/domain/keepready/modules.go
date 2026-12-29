package keepready

import (
	_ "embed"
	"encoding/json"
	"sort"
)

// moduleDefinitions is the size of the tool definitions of each built-in
// module, as the worker sends them. The definitions live in the worker (and,
// for the builder, in this service's catalogue), so the sizes are a checked-in
// file: a worker test reads it and fails, with the right number in its
// message, when a definition changes. The Go side only turns bytes into tokens,
// with the one formula of this package.
//
//go:embed module_definitions.json
var moduleDefinitions []byte

type moduleFile struct {
	Modules map[string]struct {
		Bytes int `json:"bytes"`
	} `json:"modules"`
}

// ModuleBytes returns the size in bytes of the definitions of each module that
// has a measured size. A module without one is absent: the agent page then
// shows no estimate for it.
func ModuleBytes() map[string]int {
	var file moduleFile
	if err := json.Unmarshal(moduleDefinitions, &file); err != nil {
		return map[string]int{}
	}
	sizes := make(map[string]int, len(file.Modules))
	for name, module := range file.Modules {
		sizes[name] = module.Bytes
	}
	return sizes
}

// ModuleTokens is ModuleBytes in tokens.
func ModuleTokens() map[string]int {
	tokens := map[string]int{}
	for name, bytes := range ModuleBytes() {
		if bytes > 0 {
			tokens[name] = TokensOfBytes(bytes)
		}
	}
	return tokens
}

// ModuleNames lists the modules that have a measured size, sorted.
func ModuleNames() []string {
	names := make([]string, 0)
	for name := range ModuleBytes() {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
