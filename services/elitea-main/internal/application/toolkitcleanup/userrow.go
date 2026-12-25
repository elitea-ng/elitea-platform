package toolkitcleanup

import (
	"encoding/binary"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A memory_user row has no toolkit, but the journal key is (project, toolkit,
// app) and the toolkit column holds a GUID. The user's number goes in the last
// eight bytes of that GUID, the rest is zero. The app column says which of the
// two a row is, so the value can never be read as a toolkit; a real toolkit
// id is a random v4 GUID and never has these bytes.

// userRowID is the toolkit column value of one user's memory_user row.
func userRowID(userID objectids.UserID) objectids.ToolkitID {
	var id objectids.ToolkitID
	binary.BigEndian.PutUint64(id[8:], uint64(userID))
	return id
}

// userOfRowID is the user number a memory_user row holds.
func userOfRowID(id objectids.ToolkitID) objectids.UserID {
	return int64(binary.BigEndian.Uint64(id[8:]))
}
