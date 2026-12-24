package api

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// Ids the tests of this package name by their GUID, never by a number.
var (
	testProject1  = objectids.ProjectIDFromTestNumber(1)
	testProject7  = objectids.ProjectIDFromTestNumber(7)
	testProject17 = objectids.ProjectIDFromTestNumber(17)
	testProject42 = objectids.ProjectIDFromTestNumber(42)
	testToolkit42 = objectids.ToolkitIDFromTestNumber(42)
	testToolkit70 = objectids.ToolkitIDFromTestNumber(70)
)
