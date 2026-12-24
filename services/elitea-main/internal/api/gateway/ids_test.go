package gateway

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// Ids the governance tests name by their GUID text.
var (
	govProject1 = objectids.ProjectIDFromTestNumber(1)
	govProject2 = objectids.ProjectIDFromTestNumber(2)
	govProject7 = objectids.ProjectIDFromTestNumber(7)
	govAgent3   = objectids.ApplicationIDFromTestNumber(3)
)

// govSchema is the tenant schema name of govProject7.
func govSchema7() string {
	name, err := tenantschema.Name(govProject7.String())
	if err != nil {
		panic(err)
	}
	return name
}
