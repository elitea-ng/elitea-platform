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

// ErrInvalidGUID is the refusal of a GUID that is not 36 characters of
// hexadecimal digits and hyphens in the usual places.
var ErrInvalidGUID = errors.New("invalid project GUID")

// GUIDName returns the UNQUOTED schema name a project has after the switch to
// GUIDs (ADR-0068, decision 4): "p_" and the 32 hexadecimal digits of the
// GUID, in lower case. The name follows from the GUID, so no table maps one to
// the other. Unlike Name it also reads upper case digits, because the command
// that renames the schemas takes the GUID from a database column. Everything
// else that needs the name of a schema calls Name.
func GUIDName(guid string) (string, error) {
	if len(guid) != guidLength {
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

// maxLegacyDigits bounds an old project number above any real BIGSERIAL value.
const maxLegacyDigits = 19

// validLegacyNumber reports whether text is an old project number: ASCII digits
// that start with a non-zero one.
func validLegacyNumber(text string) bool {
	if text == "" || len(text) > maxLegacyDigits {
		return false
	}
	if text[0] < '1' || text[0] > '9' {
		return false
	}
	for i := 1; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

// LegacyNameInt returns the UNQUOTED schema name a project had before the
// switch to GUIDs: "p_" and its number. It is only for the command that
// converts a database and the migrate command that reads one that has not been
// converted yet. No other code builds this name, and no server code reads the
// old form.
func LegacyNameInt(projectID int64) (string, error) {
	text := strconv.FormatInt(projectID, 10)
	if !validLegacyNumber(text) {
		return "", ErrInvalidProjectID
	}
	return prefix + text, nil
}

// LegacyQuoteInt is LegacyNameInt as a quoted PostgreSQL identifier, for the
// statement that renames the schema.
func LegacyQuoteInt(projectID int64) (string, error) {
	name, err := LegacyNameInt(projectID)
	if err != nil {
		return "", err
	}
	return `"` + name + `"`, nil
}

// NameOfKey returns the UNQUOTED schema name of a project that is named by its
// key as text: the decimal number before the switch to GUIDs, the GUID after
// it. It is for the migrate command, which reads centry.project.id as text and
// so serves a database of either form. A key of neither form is refused.
func NameOfKey(key string) (string, error) {
	if validLegacyNumber(key) {
		return prefix + key, nil
	}
	if name, err := GUIDName(key); err == nil {
		return name, nil
	}
	return "", ErrInvalidProjectID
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

// SQLIsAnySchema is SQLIsSchema for both forms of the name: the number of the
// project and, after the switch to GUIDs, the 32 hexadecimal digits of its GUID.
// The command that converts the database reads a catalogue that holds either.
func SQLIsAnySchema(column string) string {
	return column + ` ~ '^p_([0-9]+|[0-9a-f]{32})$'`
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

// SQLLegacyName is the SQL expression for the schema name a project had before
// the switch to GUIDs: "p_" and its number, for the column of a database that
// has not been converted yet. column is program text, never input.
func SQLLegacyName(column string) string {
	return `('p_' || ` + column + `::text)`
}
