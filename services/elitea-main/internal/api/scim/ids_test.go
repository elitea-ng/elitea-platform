package scim

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// Ids the tests name by their GUID: a project and an agent. A user keeps a number.
var (
	testProject  = objectids.ProjectIDFromTestNumber(7)
	testAgent    = objectids.ApplicationIDFromTestNumber(12)
	otherProject = objectids.ProjectIDFromTestNumber(12)
)
