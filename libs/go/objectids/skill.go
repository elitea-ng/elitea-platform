package objectids

import (
	"cmp"
	"strconv"
)

// SkillID is the id of a skill. The zero value is no skill. See the package comment
// for the rules every id type follows.
type SkillID int64

// ParseSkillID reads a skill id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseSkillID(s string) (SkillID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return SkillID(n), err
}

// ParseSkillID32 is ParseSkillID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseSkillID.
func ParseSkillID32(s string) (SkillID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return SkillID(n), err
}

// SkillIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func SkillIDFromInt64(n int64) SkillID { return SkillID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id SkillID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no skill.
func (id SkillID) IsZero() bool { return id == 0 }

// Valid reports whether id can name a skill: it is positive.
func (id SkillID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id SkillID) Compare(other SkillID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id SkillID) String() string { return strconv.FormatInt(int64(id), 10) }
