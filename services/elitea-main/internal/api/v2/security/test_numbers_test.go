package security

import (
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

// numberOfTestProjectOrNull is the number of a project on the wire, where null
// (nil) is the platform partition, number 0.
func numberOfTestProjectOrNull(id *objectids.ProjectID) int64 {
	if id == nil {
		return 0
	}
	return numberOfTestProject(*id)
}
