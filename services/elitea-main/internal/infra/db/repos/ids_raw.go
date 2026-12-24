package repos

// rawIDs turns a list of typed ids into the plain numbers that a generated
// query parameter still takes. It keeps nil as nil: a nil list is NULL.
func rawIDs[T ~int64](ids []T) []int64 {
	if ids == nil {
		return nil
	}
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out
}

// typedIDs is the inverse of rawIDs: plain numbers read from a query become a
// list of one id type.
func typedIDs[T ~int64](ids []int64) []T {
	if ids == nil {
		return nil
	}
	out := make([]T, len(ids))
	for i, id := range ids {
		out[i] = T(id)
	}
	return out
}
