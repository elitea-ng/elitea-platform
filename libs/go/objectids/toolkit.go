package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// ToolkitID is the id of a toolkit or an MCP toolkit. The zero value is no toolkit. See the package comment
// for the rules every id type follows.
type ToolkitID [16]byte

// ParseToolkitID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseToolkitID(s string) (ToolkitID, error) {
	b, err := parse(s)
	return ToolkitID(b), err
}

// ToolkitIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func ToolkitIDFromTestNumber(n uint64) ToolkitID { return ToolkitID(fromTestNumber(n)) }

// IsZero reports whether id is the zero value, no toolkit.
func (id ToolkitID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name a toolkit or an MCP toolkit: it is not the nil GUID.
func (id ToolkitID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id ToolkitID) Compare(other ToolkitID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id ToolkitID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id ToolkitID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *ToolkitID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = ToolkitID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id ToolkitID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *ToolkitID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = ToolkitID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id ToolkitID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *ToolkitID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = ToolkitID(b)
	return nil
}
