package repos

import (
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// schema returns the project's tenant schema as a QUOTED PostgreSQL
// identifier, for example `"p_<32 hex digits>"`, ready to interpolate with %s.
//
// It returns a fail-closed sentinel rather than an error, for the older
// callers that have no error path. New code should use tenantSchema, which
// returns an error instead.
//
// The callers used to interpolate an UNQUOTED name with %q. %q is a Go string
// quoter, not a PostgreSQL identifier quoter: it writes an embedded quote as
// \" where PostgreSQL wants it doubled, and PostgreSQL ends the identifier at
// that quote, so caller text left the identifier and became SQL (issue #543).
func schema(projectID string) string {
	quoted, err := tenantschema.Quote(projectID)
	if err != nil {
		return tenantschema.InvalidQuoted
	}
	return quoted
}

// tenantSchema returns the project's tenant schema as a fully quoted
// PostgreSQL identifier (e.g. `"p_<32 hex digits>"`), ready to interpolate with %s,
// or a 400 when projectID is not a canonical project GUID.
func tenantSchema(projectID string) (string, error) {
	return tenantschema.Quote(projectID)
}

// isNumericRowID reports whether an id path parameter is a canonical object
// GUID. The name is older than the switch; the callers that read a row of an
// object table (agent, version) still use it.
func isNumericRowID(id string) bool { return tenantschema.Valid(id) }

// isDecimalRowID reports whether id is the text of a number: the id of a row
// that keeps its number (a message, a folder). It is not isNumericRowID, which
// since the switch asks for a GUID.
func isDecimalRowID(id string) bool {
	return id != "" && strings.Trim(id, "0123456789") == ""
}

// isTagRowID reports whether a tag id path parameter is a plain positive
// number. Tags are the one row kind of this package that keeps number ids
// (project.tags). Row ids reach SQL as bind parameters, so another text is no
// injection risk: it is an id that cannot exist, and PostgreSQL would answer
// it with "invalid input syntax for type integer" (a 500) instead of a 404.
func isTagRowID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 32)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}
