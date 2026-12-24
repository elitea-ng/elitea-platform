package conversations_test

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// testProject is project 1, the default project of the converted test
// database, as a route and a column take it. otherProject is project 2.
var (
	testProject  = dbtest.DefaultProject.String()
	otherProject = objectids.ProjectIDFromTestNumber(2).String()
)
