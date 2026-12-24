package objectids

import (
	"database/sql/driver"
	"encoding/json"
)

// AgentTeamID is the id of an agent team. The zero value is no agent team. See the package comment
// for the rules every id type follows.
type AgentTeamID [16]byte

// ParseAgentTeamID reads a canonical GUID. Anything else is an error, and so is the
// text of an old number. The nil GUID parses: the caller asks Valid.
func ParseAgentTeamID(s string) (AgentTeamID, error) {
	b, err := parse(s)
	return AgentTeamID(b), err
}

// AgentTeamIDFromTestNumber builds a fixed id for tests: 42 is
// 00000000-0000-0000-0000-000000000042. Production code never calls it.
func AgentTeamIDFromTestNumber(n uint64) AgentTeamID { return AgentTeamID(fromTestNumber(n)) }

// IsZero reports whether id is the zero value, no agent team.
func (id AgentTeamID) IsZero() bool { return isNil(id) }

// Valid reports whether id can name an agent team: it is not the nil GUID.
func (id AgentTeamID) Valid() bool { return !isNil(id) }

// Compare orders ids by the bytes of the GUID: -1, 0 or 1. It is not the order of creation.
func (id AgentTeamID) Compare(other AgentTeamID) int { return compare(id, other) }

// String is the canonical text of the id.
func (id AgentTeamID) String() string { return format(id) }

// MarshalText writes the canonical text.
func (id AgentTeamID) MarshalText() ([]byte, error) { return []byte(format(id)), nil }

// UnmarshalText reads the canonical text and refuses the nil GUID.
func (id *AgentTeamID) UnmarshalText(text []byte) error {
	b, err := parseText(text)
	if err != nil {
		return err
	}
	*id = AgentTeamID(b)
	return nil
}

// MarshalJSON writes a quoted canonical string.
func (id AgentTeamID) MarshalJSON() ([]byte, error) { return json.Marshal(format(id)) }

// UnmarshalJSON reads a quoted canonical string. A number, other text and the
// nil GUID are errors. null changes nothing.
func (id *AgentTeamID) UnmarshalJSON(data []byte) error {
	b, ok, err := parseJSON(data)
	if err != nil {
		return err
	}
	if ok {
		*id = AgentTeamID(b)
	}
	return nil
}

// Value gives the canonical text, which a uuid column takes.
func (id AgentTeamID) Value() (driver.Value, error) { return format(id), nil }

// Scan reads a uuid column.
func (id *AgentTeamID) Scan(src any) error {
	b, err := scan(src)
	if err != nil {
		return err
	}
	*id = AgentTeamID(b)
	return nil
}
