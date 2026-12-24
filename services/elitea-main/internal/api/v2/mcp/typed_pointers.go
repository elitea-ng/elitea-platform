package mcp

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// applicationIDPtr gives the application id of a builder snapshot its type. The
// snapshot's EntityID names an application, a toolkit or a skill by its kind and
// stays a plain number until the repositories are typed (#4466).
func applicationIDPtr(id *int64) *objectids.ApplicationID {
	if id == nil {
		return nil
	}
	typed := objectids.ApplicationIDFromInt64(*id)
	return &typed
}

// entityIDPtr is the other direction of applicationIDPtr.
func entityIDPtr(id *objectids.ApplicationID) *int64 {
	if id == nil {
		return nil
	}
	plain := id.Int64()
	return &plain
}
