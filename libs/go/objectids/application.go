package objectids

import (
	"cmp"
	"strconv"
)

// ApplicationID is the id of an agent or a pipeline. The zero value is no agent or pipeline. See the package comment
// for the rules every id type follows.
type ApplicationID int64

// ParseApplicationID reads an agent or pipeline id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseApplicationID(s string) (ApplicationID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return ApplicationID(n), err
}

// ParseApplicationID32 is ParseApplicationID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseApplicationID.
func ParseApplicationID32(s string) (ApplicationID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return ApplicationID(n), err
}

// ApplicationIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func ApplicationIDFromInt64(n int64) ApplicationID { return ApplicationID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id ApplicationID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no agent or pipeline.
func (id ApplicationID) IsZero() bool { return id == 0 }

// Valid reports whether id can name an agent or pipeline: it is positive.
func (id ApplicationID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id ApplicationID) Compare(other ApplicationID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id ApplicationID) String() string { return strconv.FormatInt(int64(id), 10) }
