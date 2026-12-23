package objectids

import (
	"cmp"
	"strconv"
)

// AgentTeamID is the id of an agent team. The zero value is no agent team. See the package comment
// for the rules every id type follows.
type AgentTeamID int64

// ParseAgentTeamID reads an agent team id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseAgentTeamID(s string) (AgentTeamID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return AgentTeamID(n), err
}

// ParseAgentTeamID32 is ParseAgentTeamID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseAgentTeamID.
func ParseAgentTeamID32(s string) (AgentTeamID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return AgentTeamID(n), err
}

// AgentTeamIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func AgentTeamIDFromInt64(n int64) AgentTeamID { return AgentTeamID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id AgentTeamID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no agent team.
func (id AgentTeamID) IsZero() bool { return id == 0 }

// Valid reports whether id can name an agent team: it is positive.
func (id AgentTeamID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id AgentTeamID) Compare(other AgentTeamID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id AgentTeamID) String() string { return strconv.FormatInt(int64(id), 10) }
