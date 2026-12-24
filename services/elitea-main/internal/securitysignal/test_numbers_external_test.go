package securitysignal_test

import (
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
)

// numberOfTestProject reads back the number a test gave to
// objectids.ProjectIDFromTestNumber, so that a table of numbers can be
// compared with the ids of a result.
func numberOfTestProject(id objectids.ProjectID) int64 {
	n, err := strconv.ParseInt(strings.ReplaceAll(id.String(), "-", ""), 10, 64)
	if err != nil {
		panic("not a test project id: " + id.String())
	}
	return n
}

// testTenant is the tenant of an envelope event for a test project; the zero id is
// the platform, which has no project.
func testTenant(project objectids.ProjectID) auditexport.Tenant { return auditexport.TenantOf(project) }
