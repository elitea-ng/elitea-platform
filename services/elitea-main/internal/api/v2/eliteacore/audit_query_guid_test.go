package eliteacore

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// The project filter of the audit pages takes a GUID after the switch; a number,
// an upper-case or a braced form names no project.
func TestOptionalGUIDTakesOnlyTheCanonicalForm(t *testing.T) {
	const guid = "6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f"
	if got := optionalGUID(guid); got == nil || got.String() != guid {
		t.Fatalf("the canonical GUID was not taken: %v", got)
	}
	for _, raw := range []string{"", "42", "6F1D4A52-2C3B-4E8A-9D57-0A1B2C3D4E5F", "{" + guid + "}", "urn:uuid:" + guid} {
		if optionalGUID(raw) != nil {
			t.Fatalf("%q was taken as a GUID", raw)
		}
	}
}

// The project filter reads a number as project_id and a GUID as project_guid,
// and the two never meet in one condition.
func TestAuditProjectFilterSplitsNumberAndGUID(t *testing.T) {
	const guid = "6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f"
	cases := map[string]struct{ wantNumber, wantGUID bool }{
		"42":  {wantNumber: true},
		guid:  {wantGUID: true},
		"":    {},
		"0":   {wantNumber: true},
		"-1":  {wantNumber: true},
		"x":   {},
		"4.2": {},
	}
	for raw, want := range cases {
		request := httptest.NewRequest(http.MethodGet, "/elitea_core/audit/administration", nil)
		query := request.URL.Query()
		query.Set("project_id", raw)
		request.URL.RawQuery = query.Encode()
		filters := parseAuditFilters(request)
		args := &argList{}
		conditions := strings.Join(filters.conditions("e", "e.user_email", args, false), " AND ")
		if got := strings.Contains(conditions, "e.project_id ="); got != want.wantNumber {
			t.Errorf("project_id=%q: number condition %v, want %v (%s)", raw, got, want.wantNumber, conditions)
		}
		if got := strings.Contains(conditions, "e.project_guid ="); got != want.wantGUID {
			t.Errorf("project_id=%q: GUID condition %v, want %v (%s)", raw, got, want.wantGUID, conditions)
		}
	}
}

// A project_id that is neither form is answered 400 on every audit read, not
// ignored: ignored, it showed the rows of every project. With no store here,
// the answer is given before any read.
func TestAuditRoutesRefuseAProjectThatIsNeitherANumberNorAGUID(t *testing.T) {
	handler := NewHandler(nil)
	router := chi.NewRouter()
	router.Get("/elitea_core/audit/{mode}", handler.AuditTrail)
	router.Get("/elitea_core/audit_heatmap/{mode}", handler.AuditHeatmap)
	for _, raw := range []string{"6F1D4A52-2C3B-4E8A-9D57-0A1B2C3D4E5F", "abc", "%7B6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f%7D"} {
		for _, path := range []string{"/elitea_core/audit/administration", "/elitea_core/audit_heatmap/administration"} {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path+"?project_id="+raw, nil))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("%s project_id=%s: status %d, want 400", path, raw, recorder.Code)
			}
		}
	}
	// The two forms that name a project get past the check; with no store the
	// answer is then 503, never 400.
	for _, raw := range []string{"42", "6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/elitea_core/audit/administration?project_id="+raw, nil))
		if recorder.Code == http.StatusBadRequest {
			t.Errorf("project_id=%s was refused: %s", raw, recorder.Body.String())
		}
	}
}
