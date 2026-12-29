package keepready

import (
	_ "embed"
	"encoding/json"
)

// toolkitDefinitions is the size, in bytes, of each tool definition of a
// toolkit type as the worker sends it: name, description and parameters inside
// the `{"type":"function",...}` wrapper. The definitions live in the worker, so
// the sizes are a checked-in file that the conformance test of every toolkit
// family (sdk_conformance.rs) reads and fails on, with the right numbers in its
// message, when a definition changes. The Go side only turns bytes into tokens.
//
// A type that is not in the file, and a tool that a type does not list, have no
// size: a remote server or a tool that is found when the agent runs. The agent
// page then says "size unknown" and does not count them as nothing.
//
//go:embed toolkit_definitions.json
var toolkitDefinitions []byte

type toolkitFile struct {
	Types map[string]map[string]int `json:"types"`
}

// ToolkitToolBytes returns, for a toolkit type, the size in bytes of each tool
// definition the worker sends. A type without a measured size is absent.
func ToolkitToolBytes(toolkitType string) map[string]int {
	var file toolkitFile
	if err := json.Unmarshal(toolkitDefinitions, &file); err != nil {
		return nil
	}
	sizes := file.Types[toolkitType]
	if len(sizes) == 0 {
		return nil
	}
	copied := make(map[string]int, len(sizes))
	for name, bytes := range sizes {
		copied[name] = bytes
	}
	return copied
}

// ToolkitTypeNames lists the toolkit types that have measured sizes.
func ToolkitTypeNames() []string {
	var file toolkitFile
	if err := json.Unmarshal(toolkitDefinitions, &file); err != nil {
		return nil
	}
	names := make([]string, 0, len(file.Types))
	for name := range file.Types {
		names = append(names, name)
	}
	return names
}
