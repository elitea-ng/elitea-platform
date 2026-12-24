package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// ApplicationID is the id of an agent or a pipeline. The zero value is no agent or pipeline. See the package comment
// for the rules every id type follows.
type ApplicationID [16]byte

// ParseApplicationID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseApplicationID(s string) (ApplicationID, error) {
	b, err := parse(s)
	return ApplicationID(b), err
}

// ApplicationIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func ApplicationIDFromTestNumber(n uint64) ApplicationID { return ApplicationID(fromTestNumber(n)) }

// IsZero reports whether id is the zero value, no agent or pipeline.
func (id ApplicationID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name an agent or a pipeline: it is not the nil GUID.
func (id ApplicationID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id ApplicationID) Compare(other ApplicationID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id ApplicationID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id ApplicationID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *ApplicationID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = ApplicationID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id ApplicationID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *ApplicationID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = ApplicationID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id ApplicationID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *ApplicationID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = ApplicationID(b)
	return nil
}
