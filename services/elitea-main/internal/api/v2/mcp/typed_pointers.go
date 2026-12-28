package mcp

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// applicationIDPtr gives the application id of a builder snapshot its type. The
// snapshot's EntityID names an application, a toolkit or a skill by its kind, so
// it is an ObjectID.
func applicationIDPtr(id *objectids.ObjectID) *objectids.ApplicationID {
	if id == nil {
		return nil
	}
	typed := objectids.ApplicationID(*id)
	return &typed
}

// entityIDPtr is the other direction of applicationIDPtr.
func entityIDPtr(id *objectids.ApplicationID) *objectids.ObjectID {
	if id == nil {
		return nil
	}
	plain := objectids.ObjectID(*id)
	return &plain
}

// idArg reads an id from a decoded JSON value or a tool argument. Only a GUID
// text is an id: a number, an empty text and any other text are not.
func idArg(value any) (objectids.ObjectID, bool) {
	text, ok := value.(string)
	if !ok {
		return objectids.ObjectID{}, false
	}
	return objectids.Param[objectids.ObjectID](strings.TrimSpace(text))
}
