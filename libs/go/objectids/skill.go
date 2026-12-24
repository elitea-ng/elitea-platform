package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// SkillID is the id of a skill. The zero value is no skill. See the package comment
// for the rules every id type follows.
type SkillID [16]byte

// ParseSkillID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseSkillID(s string) (SkillID, error) {
	b, err := parse(s)
	return SkillID(b), err
}

// SkillIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func SkillIDFromTestNumber(n uint64) SkillID { return SkillID(fromTestNumber(n)) }

// IsZero reports whether id is the zero value, no skill.
func (id SkillID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name a skill: it is not the nil GUID.
func (id SkillID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id SkillID) Compare(other SkillID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id SkillID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id SkillID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *SkillID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = SkillID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id SkillID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *SkillID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = SkillID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id SkillID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *SkillID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = SkillID(b)
	return nil
}
