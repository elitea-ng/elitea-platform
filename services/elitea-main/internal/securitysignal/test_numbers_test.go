package securitysignal

import (
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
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

// numberOfTestGUID reads back the number of a project GUID text made by
// objectids.ProjectIDFromTestNumber; the nil GUID of the platform is 0.
func numberOfTestGUID(guid string) int64 {
	n, err := strconv.ParseInt(strings.ReplaceAll(guid, "-", ""), 10, 64)
	if err != nil {
		panic("not a test project guid: " + guid)
	}
	return n
}

// testProjectGUID is the GUID of the project a test names by number.
func testProjectGUID(n uint64) uuid.UUID { return uuid.UUID(objectids.ProjectIDFromTestNumber(n)) }
