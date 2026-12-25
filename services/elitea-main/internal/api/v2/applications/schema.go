package applications

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// defaultVersionName is the well-known "unnamed default" version name shared
// with the UI (apps/elitea-web/src/entities/version/model/selectors.ts's
// LATEST_VERSION_NAME) and with the repository's own CreateVersion default.
const defaultVersionName = "base"

// defaultVersionMetaKey is the applications.meta key recording which version is
// the application's default. application_versions has no is_default column —
// the fact lives on the owning applications row, and both this package's Get
// and repos/applications.go's scanVersion derive the per-version flag from it.
// Kept in step with repos.defaultVersionMetaKey, which writes it.
const defaultVersionMetaKey = "default_version_id"

// tenantSchema returns the project's tenant schema as a fully quoted
// PostgreSQL identifier (e.g. `"p_6f1d4a522c3b4e8a9d570a1b2c3d4e5f"`), ready to interpolate with %s, and
// false when projectID — a raw chi.URLParam — is not a project GUID.
//
// The handlers previously built the schema with fmt.Sprintf("p_%s", projectID)
// and interpolated it with %q. %q is a Go string quoter, not a PostgreSQL
// identifier quoter: it writes an embedded quote as \" where PostgreSQL wants
// it doubled, and PostgreSQL treats the backslash as an ordinary character and
// ENDS the identifier at that quote, so the rest of the caller's text became
// SQL. The validation and the quoting both live in one place now; see
// internal/infra/db/tenantschema and issue #543.
func tenantSchema(projectID string) (string, bool) {
	quoted, err := tenantschema.Quote(projectID)
	if err != nil {
		return "", false
	}
	return quoted, true
}

// refuseMalformedIDs answers 404 and returns true when a path id is not a GUID.
// An id that is not a GUID names no object, so the answer is the one a GUID
// nobody has gets (ADR-0068): never a separate 400, and no SQL error from a
// number reaching a uuid column. An empty id is not checked.
func refuseMalformedIDs(w http.ResponseWriter, applicationID, versionID string) bool {
	if applicationID != "" {
		if _, ok := objectids.Param[objectids.ApplicationID](applicationID); !ok {
			apierr.Write(w, apierr.NotFound("application not found"))
			return true
		}
	}
	if versionID != "" {
		if _, ok := objectids.Param[objectids.ApplicationVersionID](versionID); !ok {
			apierr.Write(w, apierr.NotFound("version not found"))
			return true
		}
	}
	return false
}
