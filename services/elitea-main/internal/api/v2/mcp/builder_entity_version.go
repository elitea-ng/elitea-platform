package mcp

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// entityVersionID is the version of the object a builder edit names by its
// entity_type: an agent or pipeline version for "agent" and "pipeline", a
// skill version for "skill". One field holds all of them, as the entity id
// beside it does, so it is an ObjectID (the id of an object of one kind that
// the entity_type names).
type entityVersionID = objectids.ObjectID

// applicationVersionPtr is the version of a snapshot of an agent or a pipeline.
func applicationVersionPtr(p *entityVersionID) *objectids.ApplicationVersionID {
	if p == nil {
		return nil
	}
	v := objectids.ApplicationVersionID(*p)
	return &v
}

// entityVersionPtr is the version of an agent or a pipeline as the builder
// snapshot and changeset hold it.
func entityVersionPtr(p *objectids.ApplicationVersionID) *entityVersionID {
	if p == nil {
		return nil
	}
	v := entityVersionID(*p)
	return &v
}
