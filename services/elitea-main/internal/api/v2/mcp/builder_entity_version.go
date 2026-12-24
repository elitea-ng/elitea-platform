package mcp

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// entityVersionID is the version of the object a builder edit names by its
// entity_type: an agent or pipeline version for "agent" and "pipeline", a
// skill version for "skill". One field holds all of them, as the entity id
// beside it does, so it is no objectids type (each of those names one kind).
// It is a number on the wire and in the table, as before.
type entityVersionID int64

func entityVersionIDFromInt64(n int64) entityVersionID { return entityVersionID(n) }

// Int64 is the number the tools and the table take.
func (id entityVersionID) Int64() int64 { return int64(id) }

// String is the decimal text of the id.
func (id entityVersionID) String() string { return strconv.FormatInt(int64(id), 10) }

// applicationVersionPtr is the version of a snapshot of an agent or a pipeline.
func applicationVersionPtr(p *entityVersionID) *objectids.ApplicationVersionID {
	if p == nil {
		return nil
	}
	v := objectids.ApplicationVersionIDFromInt64(p.Int64())
	return &v
}

// entityVersionPtr is the version of an agent or a pipeline as the builder
// snapshot and changeset hold it.
func entityVersionPtr(p *objectids.ApplicationVersionID) *entityVersionID {
	if p == nil {
		return nil
	}
	v := entityVersionIDFromInt64(p.Int64())
	return &v
}
