package toolkits

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// testProject is the project of the converted test catalog, as the text a
// route or a repository call takes.
var testProject = dbtest.DefaultProject.String()
var missingToolkit = objectids.ToolkitIDFromTestNumber(999999).String()
