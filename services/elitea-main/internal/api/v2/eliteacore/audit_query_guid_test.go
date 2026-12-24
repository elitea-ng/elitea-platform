package eliteacore

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The project filter of the audit pages takes a GUID after the switch; a number,
// an upper-case or a braced form names no project.
func TestOptionalProjectTakesOnlyTheCanonicalForm(t *testing.T) {
	const guid = "6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f"
	if got := optionalProject(guid); got == nil || got.String() != guid {
		t.Fatalf("the canonical GUID was not taken: %v", got)
	}
	for _, raw := range []string{"", "42", "6F1D4A52-2C3B-4E8A-9D57-0A1B2C3D4E5F", "{" + guid + "}", "urn:uuid:" + guid, "00000000-0000-0000-0000-000000000000"} {
		if optionalProject(raw) != nil {
			t.Fatalf("%q was taken as a project GUID", raw)
		}
	}
}

// The project filter reads a GUID as project_guid. The rows before the switch
// name their project by a number; they are in the platform-wide export and no
// project page selects them.
func TestAuditProjectFilterReadsOnlyTheGUID(t *testing.T) {
	const guid = "6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f"
	cases := map[string]bool{guid: true, "": false, "42": false, "0": false, "x": false}
	for raw, want := range cases {
		request := httptest.NewRequest(http.MethodGet, "/elitea_core/audit/administration", nil)
		query := request.URL.Query()
		query.Set("project_id", raw)
		request.URL.RawQuery = query.Encode()
		filters := parseAuditFilters(request)
		args := &argList{}
		conditions := strings.Join(filters.conditions("e", "e.user_email", args, false), " AND ")
		if got := strings.Contains(conditions, "e.project_guid ="); got != want {
			t.Errorf("project_id=%q: GUID condition %v, want %v (%s)", raw, got, want, conditions)
		}
		if strings.Contains(conditions, "e.project_id =") {
			t.Errorf("project_id=%q: the number column was read (%s)", raw, conditions)
		}
	}
}

// A project_id that is not a canonical GUID answers like a GUID no project
// holds (ADR-0068, guide 14): the page selects nothing. It is not ignored:
// ignored, it showed the rows of every project. The request is parsed before
// any read, so no store is needed here.
func TestAuditRoutesAnswerAProjectThatIsNotAGUIDLikeAnUnknownOne(t *testing.T) {
	for _, raw := range []string{"42", "6F1D4A52-2C3B-4E8A-9D57-0A1B2C3D4E5F", "abc", "{6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f}"} {
		request := httptest.NewRequest(http.MethodGet, "/elitea_core/audit/administration", nil)
		query := request.URL.Query()
		query.Set("project_id", raw)
		request.URL.RawQuery = query.Encode()
		recorder := httptest.NewRecorder()
		filters, ok := parseAuditRequest(recorder, request)
		if !ok || recorder.Code == http.StatusBadRequest {
			t.Errorf("project_id=%s: refused with %d, want it answered like an unknown project", raw, recorder.Code)
			continue
		}
		conditions := strings.Join(filters.conditions("e", "e.user_email", &argList{}, false), " AND ")
		if !filters.unknownProject || !strings.Contains(conditions, "FALSE") {
			t.Errorf("project_id=%s: the page does not select nothing (%s)", raw, conditions)
		}
	}
	// A GUID is a project filter, not an unknown project.
	request := httptest.NewRequest(http.MethodGet, "/elitea_core/audit/administration?project_id=6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f", nil)
	filters, ok := parseAuditRequest(httptest.NewRecorder(), request)
	if !ok || filters.unknownProject || filters.projectID == nil {
		t.Errorf("a project GUID was taken as unknown: %+v", filters)
	}
}
