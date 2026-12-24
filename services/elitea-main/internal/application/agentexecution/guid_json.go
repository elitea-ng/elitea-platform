package agentexecution

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// currentAgentJSONProjectID reads a project id out of decoded JSON (a map[string]any
// value): the canonical GUID text, or a typed id that a caller put there. A
// number, other text and the nil GUID are not a project.
func currentAgentJSONProjectID(value any) (objectids.ProjectID, bool) {
	switch typed := value.(type) {
	case string:
		return objectids.Param[objectids.ProjectID](typed)
	case objectids.ProjectID:
		return typed, typed.Valid()
	case *objectids.ProjectID:
		if typed == nil {
			return objectids.ProjectID{}, false
		}
		return *typed, typed.Valid()
	}
	return objectids.ProjectID{}, false
}

// guidKind is what every typed id offers: the kind constraint plus the text.
type guidKind interface {
	~[16]byte
	IsZero() bool
	String() string
}

// jsonAnyID reads an id out of decoded JSON: the canonical text, or a typed
// id that a caller put into the map.
func jsonAnyID[T guidKind](value any) (T, bool) {
	switch typed := value.(type) {
	case string:
		return objectids.Param[T](typed)
	case T:
		return typed, !typed.IsZero()
	}
	return T{}, false
}

// optionalIDText is the id as text for a field that is empty when no object
// is named.
func optionalIDText[T guidKind](id T) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

// validToolkitReference is canonical GUID text of a toolkit.
func validToolkitReference(text string) bool {
	_, ok := objectids.Param[objectids.ToolkitID](text)
	return ok
}
