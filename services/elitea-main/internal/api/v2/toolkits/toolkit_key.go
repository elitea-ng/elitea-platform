package toolkits

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// toolkitKey is the text a route's toolkit id is bound to a query with: the
// canonical GUID, or the nil GUID for any other text. The nil GUID is no row,
// so an id that names no toolkit (a number, upper case, a stray character)
// is answered like a toolkit this project does not have, not as a database
// error.
func toolkitKey(raw string) string {
	if id, ok := objectids.Param[objectids.ToolkitID](raw); ok {
		return id.String()
	}
	return objectids.ToolkitID{}.String()
}

// guidText reads an id a body carries as JSON: only a canonical GUID string
// counts, anything else is the nil GUID text, which names no object.
func guidText(value any) string {
	text, _ := value.(string)
	if id, ok := objectids.Param[objectids.ObjectID](text); ok {
		return id.String()
	}
	return objectids.ObjectID{}.String()
}
