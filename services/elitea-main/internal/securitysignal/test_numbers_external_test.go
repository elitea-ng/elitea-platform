package securitysignal_test

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// numberOfTestProject reads back the number a test gave to
// objectids.ProjectIDFromTestNumber, so that a table of numbers can be
// compared with the ids of a result.
func numberOfTestProject(id objectids.ProjectID) int64 {
	n, err := strconv.ParseInt(id.String()[24:], 10, 64)
	if err != nil {
		panic("not a test project id: " + id.String())
	}
	return n
}

// testTenant is the tenant of an envelope event for a test project; the zero id is
// the platform, which has no project.
func testTenant(project objectids.ProjectID) auditexport.Tenant { return auditexport.TenantOf(project) }

// testProjectOf is the project a test names by a number, for a statement that
// binds it as a uuid.
func testProjectOf[N ~int | ~int64](n N) objectids.ProjectID {
	return objectids.ProjectIDFromTestNumber(uint64(n))
}

// numberOfTestGUID reads back the number of a project GUID text made by
// objectids.ProjectIDFromTestNumber; the nil GUID of the platform is 0.
func numberOfTestGUID(guid string) int64 {
	n, err := strconv.ParseInt(guid[24:], 10, 64)
	if err != nil {
		panic("not a test project guid: " + guid)
	}
	return n
}

// part is the ledger partition a test names by a small number (see the
// internal test package).
func part(partition string) string {
	if partition == "0" {
		return securitysignal.PlatformPartition
	}
	n, err := strconv.ParseUint(partition, 10, 64)
	if err != nil {
		return partition
	}
	return objectids.ProjectIDFromTestNumber(n).String()
}
