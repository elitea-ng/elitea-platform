package repos

// typedPtr turns an optional stored number into an optional typed id.
func typedPtr[T ~int64](n *int64) *T {
	if n == nil {
		return nil
	}
	id := T(*n)
	return &id
}

// typedRef returns a pointer to the typed id for n.
func typedRef[T ~int64](n int64) *T {
	id := T(n)
	return &id
}
