// Package tenantschema is the one place that knows how a project's tenant
// schema is named: it builds the name from a project id, reads the id back
// from a name, and writes the two SQL expressions that do the same inside a
// statement. No other code formats or parses the name (issue #4463), so the
// form of the name can change here alone. scripts/ci/check-numeric-ids.mjs
// fails a pull request that builds one elsewhere.
//
// It has no dependencies: elitea-main, elitea-scheduler and elitea-llm-gateway
// all import it. elitea-main imports it through
// internal/infra/db/tenantschema, whose refusal is an API error.
//
// A name reaches a statement as text, because PostgreSQL binds values and not
// identifiers. Interpolate the result of Quote with %s, never with %q: %q
// quotes with Go rules, and the value is quoted already.
package tenantschema

import (
	"errors"
	"strings"
)

const (
	prefix = "p_"

	// guidLength is the length of the canonical text of a project GUID.
	guidLength = 36

	// InvalidQuoted is a quoted identifier that no tenant schema can have. A
	// caller without an error path uses it for an id that names no project: the
	// statement fails with "does not exist" and reads no tenant.
	InvalidQuoted = `"p_!invalid"`
)

// ErrInvalidProjectID is the refusal of an id that names no project.
var ErrInvalidProjectID = errors.New("invalid project id")

// Valid reports whether projectID is a project id: the canonical text of a
// GUID (36 characters, lower case, dashes in place) that is not the nil GUID.
// Upper case, no dashes and an old number name no project, so the schema of a
// project has one spelling only.
func Valid(projectID string) bool {
	if len(projectID) != guidLength {
		return false
	}
	nonZero := false
	for i := 0; i < guidLength; i++ {
		c := projectID[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case c >= '1' && c <= '9', c >= 'a' && c <= 'f':
			nonZero = true
		case c == '0':
		default:
			return false
		}
	}
	return nonZero
}

// Name returns the UNQUOTED schema name, to compare with a catalogue column:
// "p_" and the 32 hexadecimal digits of the GUID. Bind it as a parameter; do
// not interpolate it.
func Name(projectID string) (string, error) {
	if !Valid(projectID) {
		return "", ErrInvalidProjectID
	}
	return prefix + strings.ReplaceAll(projectID, "-", ""), nil
}

// Quote returns the schema as a quoted PostgreSQL identifier. A valid id holds
// no character that needs escaping.
func Quote(projectID string) (string, error) {
	name, err := Name(projectID)
	if err != nil {
		return "", err
	}
	return `"` + name + `"`, nil
}

// QuoteOrInvalid is Quote for a caller without an error path. An id that
// names no project gives InvalidQuoted.
func QuoteOrInvalid(projectID string) string {
	quoted, err := Quote(projectID)
	if err != nil {
		return InvalidQuoted
	}
	return quoted
}

// ProjectID reads the project GUID back from a schema name, quoted or not, as
// canonical text. It is false for every text that Name and Quote do not return.
func ProjectID(schema string) (string, bool) {
	if len(schema) >= 2 && schema[0] == '"' && schema[len(schema)-1] == '"' {
		schema = schema[1 : len(schema)-1]
	}
	digits, ok := strings.CutPrefix(schema, prefix)
	if !ok || len(digits) != 32 {
		return "", false
	}
	id := digits[0:8] + "-" + digits[8:12] + "-" + digits[12:16] + "-" + digits[16:20] + "-" + digits[20:32]
	if !Valid(id) {
		return "", false
	}
	return id, true
}

// SQLIsSchema is the SQL predicate "column holds a tenant schema name", for a
// scan of the catalogue. Never write LIKE 'p_%': its underscore is a wildcard
// and matches pg_catalog. column is program text, never input.
func SQLIsSchema(column string) string {
	return column + ` ~ '^p_[0-9a-f]{32}$'`
}

// SQLProjectID is the SQL expression for the project GUID (type uuid) in
// column, which must hold a name that SQLIsSchema accepts. column is program
// text, never input.
func SQLProjectID(column string) string {
	return `(substring(` + column + ` FROM 3 FOR 32))::uuid`
}

// SQLName is the SQL expression for the schema name of the project GUID (type
// uuid) in column. column is program text, never input.
func SQLName(column string) string {
	return `('p_' || replace(` + column + `::text, '-', ''))`
}
