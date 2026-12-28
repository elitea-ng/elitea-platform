package tenantschema

import (
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// A PROJECT-kind owner_id has one correct value per tenant schema: the project
// the schema is named after. OwnerID answers with that number, and it answers
// anything else with a refusal rather than with a substitute value.
func TestOwnerIDIsTheSchemasOwnProject(t *testing.T) {
	t.Parallel()

	for _, projectID := range []string{"6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f", "00000000-0000-0000-0000-000000000007", "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b"} {
		owner, err := OwnerID(projectID)
		if err != nil {
			t.Fatalf("OwnerID(%q): %v", projectID, err)
		}
		quoted, quoteErr := Quote(projectID)
		if quoteErr != nil {
			t.Fatalf("Quote(%q): %v", projectID, quoteErr)
		}
		// The owner and the schema must name the SAME project. A row whose
		// owner_id names a project other than the schema it lives in is the
		// defect #533 records.
		if want := `"` + Prefix + strings.ReplaceAll(projectID, "-", "") + `"`; quoted != want {
			t.Fatalf("Quote(%q) = %s, want %s", projectID, quoted, want)
		}
		if owner.String() != projectID {
			t.Errorf("OwnerID(%q) = %s, want the same project", projectID, owner)
		}
	}
}

// Everything that is not a project id gets an error. A tenant schema is
// p_<project id>, so a value that cannot name a schema cannot own a row in one
// either.
func TestOwnerIDRefusesWhatIsNotAProjectID(t *testing.T) {
	t.Parallel()

	for _, projectID := range []string{
		"",
		"0",
		"42",
		"-3",
		"prompt_lib",
		"00000000-0000-0000-0000-000000000000",
		"6F1D4A52-2C3B-4E8A-9D57-0A1B2C3D4E5F",
		"1; DROP SCHEMA p_1",
		`1".configuration, centry.project x --`,
	} {
		owner, err := OwnerID(projectID)
		if err == nil {
			t.Errorf("OwnerID(%q) = %s, want a refusal", projectID, owner)
			continue
		}
		if owner != (ownership.ProjectID{}) {
			t.Errorf("OwnerID(%q) refused and still returned %s; a refusal must carry no value", projectID, owner)
		}
		// The refusal has to reach the client as a 400 and disclose nothing
		// about the database.
		var apiErr *apierr.APIError
		if !errors.As(err, &apiErr) {
			t.Errorf("OwnerID(%q) returned %T, want an *apierr.APIError so the caller answers 400", projectID, err)
		}
	}
}
