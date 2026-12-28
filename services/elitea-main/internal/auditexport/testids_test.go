package auditexport

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// testProject is the project that a test names by a small number: a version 4
// GUID (the audit chains refuse any other), and the platform (the nil GUID)
// for 0.
func testProject(n int64) objectids.ProjectID {
	if n == 0 {
		return objectids.ProjectID{}
	}
	return objectids.V4FromTestNumber[objectids.ProjectID](uint64(n))
}

// testPartition is the chain partition of a test project, as the ledgers name it.
func testPartition(n int64) string { return testProject(n).String() }
