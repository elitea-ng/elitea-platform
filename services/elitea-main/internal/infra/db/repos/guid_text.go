package repos

import (
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// guidText reads the canonical GUID text that the legacy-shaped repositories
// still carry as a string (their domain types hold ids as text). Text that is
// not a canonical, non-nil GUID is no id: callers answer it as an object that
// does not exist, the same answer as for a GUID that names nothing.
func guidText[T ~[16]byte](text string) (T, bool) {
	return objectids.Param[T](text)
}

// mustGUIDText is guidText for text that a caller has already checked. A text
// that fails gives the zero id, which names no object.
func mustGUIDText[T ~[16]byte](text string) T {
	id, _ := objectids.Param[T](text)
	return id
}

// pgID reads an id that a query returns as a pgtype.UUID (a cast, a JSON value
// or a column of a CTE gives sqlc no column to type it by). NULL is the zero
// id, which names no object.
func pgID[T ~[16]byte](value pgtype.UUID) T {
	id, _ := objectids.FromPG[T](value)
	return id
}
