package api_test

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// extProject is the project with test number n, named by its GUID.
func extProject(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }
