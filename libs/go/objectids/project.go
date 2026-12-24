package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// ProjectID is the id of a project. The zero value is no project. See the package comment
// for the rules every id type follows.
type ProjectID [16]byte

// ParseProjectID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseProjectID(s string) (ProjectID, error) {
	b, err := parse(s)
	return ProjectID(b), err
}

// ProjectIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func ProjectIDFromTestNumber(n uint64) ProjectID { return ProjectID(fromTestNumber(n)) }

// IsZero reports whether id is the zero value, no project.
func (id ProjectID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name a project: it is not the nil GUID.
func (id ProjectID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id ProjectID) Compare(other ProjectID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id ProjectID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id ProjectID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *ProjectID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = ProjectID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id ProjectID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *ProjectID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = ProjectID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id ProjectID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *ProjectID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = ProjectID(b)
	return nil
}
