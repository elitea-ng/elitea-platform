// Package tenantschema builds the PostgreSQL identifier of a project's tenant
// schema.
//
// Every project keeps its rows in a schema named p_{project_id}, where
// project_id is centry.project.id. A query against such a schema cannot bind
// the schema name as a parameter, because PostgreSQL binds values and not
// identifiers. The name must therefore be interpolated into the statement
// text, and it must be quoted with SQL rules.
//
// # Why fmt %q is not an identifier quoter
//
// Callers used to interpolate the schema with %q. %q applies Go string-literal
// rules: it escapes an embedded double quote as \" . PostgreSQL applies
// different rules: inside a quoted identifier a backslash is an ordinary
// character and a double quote closes the identifier, so a doubled "" is the
// only way to keep one inside. The two rules disagree, and the disagreement
// lets caller text leave the identifier:
//
//	project id  1".configuration, centry.project x --
//	%q          FROM "p_1\".configuration, centry.project x --".configuration
//	Sanitize    FROM "p_1"".configuration, centry.project x --".configuration
//
// The %q line is one statement that PostgreSQL parses: the identifier stops at
// the quote after the backslash, and the rest of the caller's text becomes SQL.
// It fails today only because the backslash makes the relation name unknown.
// That is a property of %q, not a decision, and it disappears if the name is
// built differently. The Sanitize line keeps the whole payload inside one
// identifier, where it is inert.
//
// # How to use this package
//
// The name itself is built by libs/go/tenantschema, which the scheduler and the
// LLM gateway import too. This package adds the API error, so that a handler
// can return the refusal as it is, and OwnerID.
//
// Call Quote and interpolate the result with %s. Do not interpolate the result
// with %q: the value is already quoted, and %q would quote it a second time.
// Quote refuses a project id that is not a canonical GUID, so hostile
// text stops at the handler and never reaches the statement at all.
package tenantschema

import (
	shared "github.com/elitea-ng/elitea-platform/libs/go/tenantschema"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// InvalidQuoted is a quoted identifier that no tenant schema can have. See
// QuoteOrInvalid.
const InvalidQuoted = shared.InvalidQuoted

// ErrInvalidProjectID is the answer to a project id that names no project. It
// is an *apierr.APIError, so apierr.Write answers 400 and discloses nothing
// about the database.
var ErrInvalidProjectID = apierr.BadRequest("invalid project id")

// Valid reports whether projectID is a project id. Nothing else identifies a
// schema, so anything else must stop the request.
func Valid(projectID string) bool { return shared.Valid(projectID) }

// Name returns the UNQUOTED schema name, for a caller that must compare the
// name against a catalogue column such as information_schema.schemata
// .schema_name. Bind the result as a parameter. Do not interpolate it.
func Name(projectID string) (string, error) { return refuse(shared.Name(projectID)) }

// NameOfKey is the shared NameOfKey: the number of a project, or its GUID after
// the switch.
func NameOfKey(projectKey string) (string, error) { return refuse(shared.NameOfKey(projectKey)) }

// Quote returns the schema as a quoted PostgreSQL identifier, for example
// `"p_6f1d4a522c3b4e8a9d570a1b2c3d4e5f"`. Interpolate the result with %s.
func Quote(projectID string) (string, error) { return refuse(shared.Quote(projectID)) }

// QuoteOrInvalid is Quote for a caller without an error path. An id that names
// no project gives InvalidQuoted, so the statement fails with "does not exist"
// and reads no tenant.
func QuoteOrInvalid(projectID string) string { return shared.QuoteOrInvalid(projectID) }

// LegacyQuoteInt is the quoted schema a project had before the switch to GUIDs,
// from its number. It is only for the code that runs on a database that has
// not been converted yet (the upgrade's passes); the server never calls it.
func LegacyQuoteInt(projectID int64) (string, error) {
	return refuse(shared.LegacyQuoteInt(projectID))
}

// ProjectID reads the project GUID back from a schema name, quoted or not. It
// is false for every text that Name and Quote do not return.
func ProjectID(schema string) (string, bool) { return shared.ProjectID(schema) }

// SQLIsSchema is the SQL predicate "column holds a tenant schema name".
// column is program text, never input.
func SQLIsSchema(column string) string { return shared.SQLIsSchema(column) }

// SQLIsAnySchema is the shared predicate for both forms of the name: the number
// of the project and, after the switch to GUIDs, the 32 hexadecimal digits of
// its GUID.
func SQLIsAnySchema(column string) string { return shared.SQLIsAnySchema(column) }

// SQLProjectID is the SQL expression for the project GUID in column, which must
// hold a name that SQLIsSchema accepts. column is program text, never input.
func SQLProjectID(column string) string { return shared.SQLProjectID(column) }

// SQLName is the SQL expression for the schema name of the project GUID in
// column. column is program text, never input.
func SQLName(column string) string { return shared.SQLName(column) }

func refuse(name string, err error) (string, error) {
	if err != nil {
		return "", ErrInvalidProjectID
	}
	return name, nil
}
