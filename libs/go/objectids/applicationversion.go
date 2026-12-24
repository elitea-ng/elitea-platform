package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// ApplicationVersionID is the id of a version of an agent or a pipeline. The zero value is no agent version. See the package comment
// for the rules every id type follows.
type ApplicationVersionID [16]byte

// ParseApplicationVersionID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseApplicationVersionID(s string) (ApplicationVersionID, error) {
	b, err := parse(s)
	return ApplicationVersionID(b), err
}

// ApplicationVersionIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func ApplicationVersionIDFromTestNumber(n uint64) ApplicationVersionID {
	return ApplicationVersionID(fromTestNumber(n))
}

// IsZero reports whether id is the zero value, no agent version.
func (id ApplicationVersionID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name a version of an agent or a pipeline: it is not the nil GUID.
func (id ApplicationVersionID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id ApplicationVersionID) Compare(other ApplicationVersionID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id ApplicationVersionID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id ApplicationVersionID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *ApplicationVersionID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = ApplicationVersionID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id ApplicationVersionID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *ApplicationVersionID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = ApplicationVersionID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id ApplicationVersionID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *ApplicationVersionID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = ApplicationVersionID(b)
	return nil
}
