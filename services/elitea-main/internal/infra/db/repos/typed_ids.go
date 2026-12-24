package repos

// typedRef returns a pointer to the typed id for n.
func typedRef[T ~int64](n int64) *T {
	id := T(n)
	return &id
}
