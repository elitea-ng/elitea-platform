package objectids

import (
	"cmp"
	"strconv"
)

// ProjectID is the id of a project. The zero value is no project. See the package comment
// for the rules every id type follows.
type ProjectID int64

// ParseProjectID reads a project id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseProjectID(s string) (ProjectID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return ProjectID(n), err
}

// ParseProjectID32 is ParseProjectID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseProjectID.
func ParseProjectID32(s string) (ProjectID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return ProjectID(n), err
}

// ProjectIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func ProjectIDFromInt64(n int64) ProjectID { return ProjectID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id ProjectID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no project.
func (id ProjectID) IsZero() bool { return id == 0 }

// Valid reports whether id can name a project: it is positive.
func (id ProjectID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id ProjectID) Compare(other ProjectID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id ProjectID) String() string { return strconv.FormatInt(int64(id), 10) }
