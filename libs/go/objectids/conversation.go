package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// ConversationID is the id of a chat. The zero value is no chat. See the package comment
// for the rules every id type follows.
type ConversationID [16]byte

// ParseConversationID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseConversationID(s string) (ConversationID, error) {
	b, err := parse(s)
	return ConversationID(b), err
}

// ConversationIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func ConversationIDFromTestNumber(n uint64) ConversationID { return ConversationID(fromTestNumber(n)) }

// IsZero reports whether id is the zero value, no chat.
func (id ConversationID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name a chat: it is not the nil GUID.
func (id ConversationID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id ConversationID) Compare(other ConversationID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id ConversationID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id ConversationID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *ConversationID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = ConversationID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id ConversationID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *ConversationID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = ConversationID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id ConversationID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *ConversationID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = ConversationID(b)
	return nil
}
