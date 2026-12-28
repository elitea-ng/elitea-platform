package repos

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Ids of a test number for the tests of the toolkit, index, configuration and
// code files. A number is only a name for a fixture: the GUID it makes is
// 00000000-0000-0000-0000-0000000000NN.

func g7Project(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }
func g7Toolkit(n uint64) objectids.ToolkitID { return objectids.ToolkitIDFromTestNumber(n) }
func g7App(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }
func g7Version(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

// g7Schema is the name of the tenant schema of test project n: "p_" and the 32
// digits of its GUID (tenantschema.Name), never "p_<n>".
func g7Schema(n uint64) string {
	name, err := tenantschema.Name(g7Project(n).String())
	if err != nil {
		panic(err)
	}
	return name
}
