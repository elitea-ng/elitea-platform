package securitysignal

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
)

// numberOfTestProject reads back the number a test gave to
// objectids.ProjectIDFromTestNumber, so that a table of numbers can be
// compared with the ids of a result.
func numberOfTestProject(id objectids.ProjectID) int64 {
	n, err := strconv.ParseInt(id.String()[24:], 10, 64)
	if err != nil {
		panic("not a test project id: " + id.String())
	}
	return n
}

// numberOfTestGUID reads back the number of a project GUID text made by
// objectids.ProjectIDFromTestNumber; the nil GUID of the platform is 0.
func numberOfTestGUID(guid string) int64 {
	n, err := strconv.ParseInt(guid[24:], 10, 64)
	if err != nil {
		panic("not a test project guid: " + guid)
	}
	return n
}

// testProjectGUID is the GUID of the project a test names by number.
func testProjectGUID(n uint64) uuid.UUID { return uuid.UUID(objectids.ProjectIDFromTestNumber(n)) }

// testProjectOf is the project a test names by a number, for a statement that
// binds it as a uuid.
func testProjectOf[N ~int | ~int64](n N) objectids.ProjectID {
	return objectids.ProjectIDFromTestNumber(uint64(n))
}

// part is the ledger partition a test names by a small number: the GUID text
// of that test project (objectids.ProjectIDFromTestNumber), and the platform
// partition for "0". Anything else is a partition already.
func part(partition string) string {
	if partition == "0" {
		return PlatformPartition
	}
	n, err := strconv.ParseUint(partition, 10, 64)
	if err != nil {
		return partition
	}
	return objectids.ProjectIDFromTestNumber(n).String()
}
