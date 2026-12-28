package repos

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
