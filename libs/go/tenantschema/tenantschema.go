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
	"strconv"
	"strings"
)

const (
	prefix = "p_"

	// maxDigits bounds a project id above any real BIGSERIAL value and refuses
	// pathological input outright.
	maxDigits = 19

	// InvalidQuoted is a quoted identifier that no tenant schema can have. A
	// caller without an error path uses it for an id that names no project: the
	// statement fails with "does not exist" and reads no tenant.
	InvalidQuoted = `"p_!invalid"`
)

// ErrInvalidProjectID is the refusal of an id that names no project.
var ErrInvalidProjectID = errors.New("invalid project id")

// Valid reports whether projectID is a project id: ASCII digits that start
// with a non-zero one. "0" identifies no project, and a leading zero would
// give two spellings of one schema name.
func Valid(projectID string) bool {
	if projectID == "" || len(projectID) > maxDigits {
		return false
	}
	if projectID[0] < '1' || projectID[0] > '9' {
		return false
	}
	for i := 1; i < len(projectID); i++ {
		if projectID[i] < '0' || projectID[i] > '9' {
			return false
		}
	}
	return true
}

// Name returns the UNQUOTED schema name, to compare with a catalogue column.
// Bind it as a parameter; do not interpolate it.
func Name(projectID string) (string, error) {
	if !Valid(projectID) {
		return "", ErrInvalidProjectID
	}
	return prefix + projectID, nil
}

// ErrInvalidGUID is the refusal of a GUID that is not 36 characters of
// hexadecimal digits and hyphens in the usual places.
var ErrInvalidGUID = errors.New("invalid project GUID")

// GUIDName returns the UNQUOTED schema name a project has after the switch to
// GUIDs (ADR-0068, decision 4): "p_" and the 32 hexadecimal digits of the
// GUID, in lower case. The name follows from the GUID, so no table maps one to
// the other. It is only for the command that renames the schemas; no other
// code builds this name.
func GUIDName(guid string) (string, error) {
	if len(guid) != 36 {
		return "", ErrInvalidGUID
	}
	digits := make([]byte, 0, 32)
	for i := 0; i < len(guid); i++ {
		c := guid[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return "", ErrInvalidGUID
			}
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
			digits = append(digits, c)
		case c >= 'A' && c <= 'F':
			digits = append(digits, c+'a'-'A')
		default:
			return "", ErrInvalidGUID
		}
	}
	return prefix + string(digits), nil
}

// NameOfKey returns the UNQUOTED schema name of a project that is named by its
// key as text: the decimal number before the switch to GUIDs, the GUID after
// it. It is for the migrate command, which reads centry.project.id as text and
// so serves a database of either form. A key of neither form is refused.
func NameOfKey(key string) (string, error) {
	if Valid(key) {
		return Name(key)
	}
	if name, err := GUIDName(key); err == nil {
		return name, nil
	}
	return "", ErrInvalidProjectID
}

// NameInt is Name for a project id that is already an integer.
func NameInt(projectID int64) (string, error) {
	return Name(strconv.FormatInt(projectID, 10))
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

// QuoteInt is Quote for a project id that is already an integer.
func QuoteInt(projectID int64) (string, error) {
	return Quote(strconv.FormatInt(projectID, 10))
}

// QuoteIntOrInvalid is QuoteInt for a caller without an error path. An id that
// names no project gives InvalidQuoted.
func QuoteIntOrInvalid(projectID int64) string {
	quoted, err := QuoteInt(projectID)
	if err != nil {
		return InvalidQuoted
	}
	return quoted
}

// ProjectID reads the project id back from a schema name, quoted or not. It is
// false for every text that Name and Quote do not return.
func ProjectID(schema string) (int64, bool) {
	if len(schema) >= 2 && schema[0] == '"' && schema[len(schema)-1] == '"' {
		schema = schema[1 : len(schema)-1]
	}
	id, ok := strings.CutPrefix(schema, prefix)
	if !ok || !Valid(id) {
		return 0, false
	}
	projectID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, false
	}
	return projectID, true
}

// SQLIsSchema is the SQL predicate "column holds a tenant schema name", for a
// scan of the catalogue. Never write LIKE 'p_%': its underscore is a wildcard
// and matches pg_catalog. column is program text, never input.
func SQLIsSchema(column string) string {
	return column + ` ~ '^p_[0-9]+$'`
}

// SQLIsAnySchema is SQLIsSchema for both forms of the name: the number of the
// project and, after the switch to GUIDs, the 32 hexadecimal digits of its GUID.
// The command that converts the database reads a catalogue that holds either.
func SQLIsAnySchema(column string) string {
	return column + ` ~ '^p_([0-9]+|[0-9a-f]{32})$'`
}

// SQLProjectID is the SQL expression for the project id in column, which must
// hold a name that SQLIsSchema accepts. column is program text, never input.
func SQLProjectID(column string) string {
	return `substring(` + column + ` FROM 3)::bigint`
}

// SQLName is the SQL expression for the schema name of the project id in
// column. column is program text, never input.
func SQLName(column string) string {
	return `('p_' || ` + column + `::text)`
}
