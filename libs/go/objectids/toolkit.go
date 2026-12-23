package objectids

import (
	"cmp"
	"strconv"
)

// ToolkitID is the id of a toolkit or an MCP toolkit. The zero value is no toolkit. See the package comment
// for the rules every id type follows.
type ToolkitID int64

// ParseToolkitID reads a toolkit id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseToolkitID(s string) (ToolkitID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return ToolkitID(n), err
}

// ParseToolkitID32 is ParseToolkitID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseToolkitID.
func ParseToolkitID32(s string) (ToolkitID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return ToolkitID(n), err
}

// ToolkitIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func ToolkitIDFromInt64(n int64) ToolkitID { return ToolkitID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id ToolkitID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no toolkit.
func (id ToolkitID) IsZero() bool { return id == 0 }

// Valid reports whether id can name a toolkit: it is positive.
func (id ToolkitID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id ToolkitID) Compare(other ToolkitID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id ToolkitID) String() string { return strconv.FormatInt(int64(id), 10) }
