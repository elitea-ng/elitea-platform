package repos

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// Ids of a test number for the tests of the toolkit, index, configuration and
// code files. A number is only a name for a fixture: the GUID it makes is
// 00000000-0000-0000-0000-0000000000NN.

func g7Project(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }
func g7Toolkit(n uint64) objectids.ToolkitID { return objectids.ToolkitIDFromTestNumber(n) }
func g7App(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }
func g7Version(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}
