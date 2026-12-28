package middleware_test

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// pid is the project with test number n: 00000000-0000-0000-0000-0000000000nn.
func pid(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }
