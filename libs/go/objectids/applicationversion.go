package objectids

import (
	"cmp"
	"strconv"
)

// ApplicationVersionID is the id of a version of an agent or a pipeline. The zero value is no agent version. See the package comment
// for the rules every id type follows.
type ApplicationVersionID int64

// ParseApplicationVersionID reads an agent version id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseApplicationVersionID(s string) (ApplicationVersionID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return ApplicationVersionID(n), err
}

// ParseApplicationVersionID32 is ParseApplicationVersionID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseApplicationVersionID.
func ParseApplicationVersionID32(s string) (ApplicationVersionID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return ApplicationVersionID(n), err
}

// ApplicationVersionIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func ApplicationVersionIDFromInt64(n int64) ApplicationVersionID { return ApplicationVersionID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id ApplicationVersionID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no agent version.
func (id ApplicationVersionID) IsZero() bool { return id == 0 }

// Valid reports whether id can name an agent version: it is positive.
func (id ApplicationVersionID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id ApplicationVersionID) Compare(other ApplicationVersionID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id ApplicationVersionID) String() string { return strconv.FormatInt(int64(id), 10) }
