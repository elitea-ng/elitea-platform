package indexing

import (
	"errors"
	"slices"
)

// ErrIndexDataToolNotSelected refuses an index build of a toolkit whose saved
// tool selection leaves out index_data (issue 3474). Every build runs the
// toolkit's index_data tool, and admission resets the index row to an
// in-progress run before the worker would find the tool missing; refusing here,
// before admission, leaves the existing index row and its data untouched.
var ErrIndexDataToolNotSelected = errors.New("the toolkit's index_data tool is not selected")

// selectedToolsKey is the toolkit settings key that lists the selected tools.
const selectedToolsKey = "selected_tools"

// IndexDataToolSelected reports whether a toolkit's saved settings let it run
// index_data. An absent, null or empty selected_tools is the unrestricted
// state, not "no tools": every toolkit exposes all its tools when the list is
// empty (the rule the Rust index toolset applies too). A malformed value is
// read as unrestricted here: the settings validator owns its shape, and this
// gate only refuses a list that names other tools and not index_data.
func IndexDataToolSelected(settings map[string]any) bool {
	var names []string
	switch selected := settings[selectedToolsKey].(type) {
	case []string:
		names = selected
	case []any:
		names = make([]string, 0, len(selected))
		for _, tool := range selected {
			if name, isString := tool.(string); isString {
				names = append(names, name)
			}
		}
	default:
		return true
	}
	if len(names) == 0 {
		// An empty list, or one that names no tool by a string, is the
		// unrestricted state the toolkits share: the build is not refused.
		return true
	}
	return slices.Contains(names, IndexDataToolName)
}
