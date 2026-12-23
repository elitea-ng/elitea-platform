package objectids

import (
	"cmp"
	"strconv"
)

// SkillVersionID is the id of a version of a skill. The zero value is no skill version. See the package comment
// for the rules every id type follows.
type SkillVersionID int64

// ParseSkillVersionID reads a skill version id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseSkillVersionID(s string) (SkillVersionID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return SkillVersionID(n), err
}

// ParseSkillVersionID32 is ParseSkillVersionID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseSkillVersionID.
func ParseSkillVersionID32(s string) (SkillVersionID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return SkillVersionID(n), err
}

// SkillVersionIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func SkillVersionIDFromInt64(n int64) SkillVersionID { return SkillVersionID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id SkillVersionID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no skill version.
func (id SkillVersionID) IsZero() bool { return id == 0 }

// Valid reports whether id can name a skill version: it is positive.
func (id SkillVersionID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id SkillVersionID) Compare(other SkillVersionID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id SkillVersionID) String() string { return strconv.FormatInt(int64(id), 10) }
