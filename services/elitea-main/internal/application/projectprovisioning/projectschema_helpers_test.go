package projectprovisioning_test

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// projectSchemaName is the unquoted tenant schema of a project: "p_" and the
// 32 hexadecimal digits of its GUID.
func projectSchemaName(projectID objectids.ProjectID) string {
	return "p_" + strings.ReplaceAll(projectID.String(), "-", "")
}
