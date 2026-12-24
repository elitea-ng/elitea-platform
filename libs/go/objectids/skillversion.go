package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// SkillVersionID is the id of a version of a skill. The zero value is no skill version. See the package comment
// for the rules every id type follows.
type SkillVersionID [16]byte

// ParseSkillVersionID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseSkillVersionID(s string) (SkillVersionID, error) {
	b, err := parse(s)
	return SkillVersionID(b), err
}

// SkillVersionIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func SkillVersionIDFromTestNumber(n uint64) SkillVersionID { return SkillVersionID(fromTestNumber(n)) }

// IsZero reports whether id is the zero value, no skill version.
func (id SkillVersionID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name a version of a skill: it is not the nil GUID.
func (id SkillVersionID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id SkillVersionID) Compare(other SkillVersionID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id SkillVersionID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id SkillVersionID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *SkillVersionID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = SkillVersionID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id SkillVersionID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *SkillVersionID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = SkillVersionID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id SkillVersionID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *SkillVersionID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = SkillVersionID(b)
	return nil
}
