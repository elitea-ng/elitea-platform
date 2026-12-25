package repos

import "math"

// guidKind is the type set of the id types of libs/go/objectids.
type guidKind interface {
	~[16]byte
	Valid() bool
}

// currentAgentDatabaseID answers the id and whether it names an object: the nil
// GUID and the zero id name none.
func currentAgentDatabaseID[T guidKind](value T) (T, bool) {
	return value, value.Valid()
}

// currentParticipantNumber answers the number of a participant, which stays an
// integer: the schema holds it in an int4 column.
func currentParticipantNumber(value int64) (int32, bool) {
	if value <= 0 || value > math.MaxInt32 {
		return 0, false
	}
	return int32(value), true
}
