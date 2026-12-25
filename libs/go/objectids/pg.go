package objectids

import "github.com/jackc/pgx/v5/pgtype"

// The generated query code (sqlc) types a parameter or a result column as an
// objectids type only when the query reads it from a table column. Where a query
// casts (sqlc.arg(project_id)::uuid), compares with a JSON value or builds a row in
// a CTE, sqlc has no column to look at and uses pgtype.UUID. These functions are the
// one way across.

// PG is the id as a pgtype.UUID that is not NULL. The zero id is the nil GUID.
func PG[T ~[16]byte](id T) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }

// PGOpt is the id as a pgtype.UUID, NULL for a nil pointer.
func PGOpt[T ~[16]byte](id *T) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

// PGs is a list of ids as a list of pgtype.UUID that are not NULL. A nil list stays nil.
func PGs[T ~[16]byte](ids []T) []pgtype.UUID {
	if ids == nil {
		return nil
	}
	out := make([]pgtype.UUID, len(ids))
	for i, id := range ids {
		out[i] = PG(id)
	}
	return out
}

// FromPG reads a pgtype.UUID. ok is false for NULL; the nil GUID is read as the
// zero id (ok true), which is how a column that cannot be NULL says "no object".
func FromPG[T ~[16]byte](v pgtype.UUID) (id T, ok bool) {
	if !v.Valid {
		return id, false
	}
	return T(v.Bytes), true
}

// FromPGOpt reads a pgtype.UUID that may be NULL: nil for NULL and for the nil GUID.
func FromPGOpt[T ~[16]byte](v pgtype.UUID) *T {
	id, ok := FromPG[T](v)
	if !ok || isNil(id) {
		return nil
	}
	return &id
}

// FromPGs reads a list of pgtype.UUID. ok is false when an element is NULL.
func FromPGs[T ~[16]byte](values []pgtype.UUID) (ids []T, ok bool) {
	ids = make([]T, 0, len(values))
	for _, v := range values {
		id, good := FromPG[T](v)
		if !good {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}
