package objectids

import (
	"cmp"
	"strconv"
)

// ConversationID is the id of a chat. The zero value is no chat. See the package comment
// for the rules every id type follows.
type ConversationID int64

// ParseConversationID reads a chat id from text, exactly as strconv.ParseInt(s, 10, 64)
// does, with the same error and the same number beside it. A caller that needs a
// positive number asks Valid.
func ParseConversationID(s string) (ConversationID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return ConversationID(n), err
}

// ParseConversationID32 is ParseConversationID with the range of an int32, for a handler that refuses a
// larger number today. New code uses ParseConversationID.
func ParseConversationID32(s string) (ConversationID, error) {
	n, err := strconv.ParseInt(s, 10, 32)
	return ConversationID(n), err
}

// ConversationIDFromInt64 is the seam to code that still holds the id as a number. It does
// not check n.
func ConversationIDFromInt64(n int64) ConversationID { return ConversationID(n) }

// Int64 is the seam to code that still takes the id as a number.
func (id ConversationID) Int64() int64 { return int64(id) }

// IsZero reports whether id is the zero value, no chat.
func (id ConversationID) IsZero() bool { return id == 0 }

// Valid reports whether id can name a chat: it is positive.
func (id ConversationID) Valid() bool { return id > 0 }

// Compare orders ids for sorting: -1, 0 or 1.
func (id ConversationID) Compare(other ConversationID) int { return cmp.Compare(id, other) }

// String is the decimal text of the id.
func (id ConversationID) String() string { return strconv.FormatInt(int64(id), 10) }
