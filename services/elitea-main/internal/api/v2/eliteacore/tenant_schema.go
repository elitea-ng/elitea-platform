package eliteacore

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// This file holds the only place in the package that turns a project id into a
// schema identifier.
//
// A query cannot bind a schema name as a parameter, so the name is
// interpolated into the statement text. The handlers used to build it with
// fmt.Sprintf("p_%s", projectID) straight from chi.URLParam and interpolate it
// with %q. %q applies Go string-literal rules and writes an embedded double
// quote as \" . PostgreSQL treats a backslash inside a quoted identifier as an
// ordinary character and ENDS the identifier at that quote, so the rest of the
// caller's text left the identifier and became SQL. See
// internal/infra/db/tenantschema for the measurement.
//
// Every schema identifier below is quoted with SQL rules and interpolated with
// %s. Do not interpolate one with %q: the value is already quoted.

// tenantSchema returns the project's tenant schema as a quoted PostgreSQL
// identifier, for example `"p_6f1d4a522c3b4e8a9d570a1b2c3d4e5f"`, ready to interpolate with %s.
//
// It answers 404 and returns false when projectID is not a project GUID: a
// malformed id answers like a GUID nobody has (ADR-0068). The request stops there, so caller text never reaches a
// statement. The answer names no table and carries no SQL error.
func tenantSchema(w http.ResponseWriter, projectID string) (string, bool) {
	quoted, err := tenantschema.Quote(projectID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "project not found"})
		return "", false
	}
	return quoted, true
}

// publicProjectIDOrDefault returns the id of the PUBLIC project, the project
// whose schema holds the published catalogue.
//
// The id is set by the operator, not by a caller, but it still reaches an
// identifier. internal/publicproject resolves it from ELITEA_AI_PROJECT_ID and
// its deprecated aliases and only ever answers a project GUID or nothing. The
// validity check below is kept because this value ends up inside a schema name,
// and a guard on that path must not depend on a promise made in another
// package. With no public project set the answer is empty.
func publicProjectIDOrDefault() string {
	id := publicproject.IDString()
	if !tenantschema.Valid(id) {
		return ""
	}
	return id
}

// publicTenantSchema returns the PUBLIC project's schema as a quoted
// PostgreSQL identifier. With no public project set it gives the invalid
// identifier, so a statement fails and reads no tenant.
func publicTenantSchema() string {
	return tenantschema.QuoteOrInvalid(publicproject.IDString())
}
