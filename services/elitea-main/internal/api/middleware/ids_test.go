package middleware

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// pid is the project with test number n: 00000000-0000-0000-0000-0000000000nn.
func pid(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }

// systemProjectUserName is the name of a system project-user token of project p.
func systemProjectUserName(p objectids.ProjectID) string {
	return ":system:project:" + p.String() + ":"
}
