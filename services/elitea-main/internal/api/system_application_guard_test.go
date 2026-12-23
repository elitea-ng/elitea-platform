package api

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
)

// TestEveryIDRouteIsClassifiedForTheSystemApplicationGuard (issue 4128) walks
// the router and fails when a route has an id parameter the system-application
// guard has not been told about. The guard (middleware.RefuseSystemApplications)
// decides on parameter names, so a NEW route that names an application or a
// version by a new name would reach the platform's scorer application unless
// somebody classified the name: either the guard learns it (SystemIDKind), or
// it is listed here as an id of something else, with the reason.
func TestEveryIDRouteIsClassifiedForTheSystemApplicationGuard(t *testing.T) {
	// Names whose id is NOT an application or an application version. A name
	// containing "application", "agent", "pipeline" or "version" that is not
	// guarded must be here, because that is where a mistake would hide.
	notApplications := map[string]string{
		"conversationID": "a chat conversation",
		"skillID":        "a skill (its own table)",
		"toolkitID":      "a toolkit",
		"toolID":         "a toolkit tool",
		"datasetID":      "an evaluation dataset",
		"runID":          "a run",
		"executionID":    "an execution",
		"listingID":      "a marketplace listing",
		"grantID":        "a grant",
		"messageID":      "a message",
		"folderID":       "a folder",
		"canvasID":       "a canvas",
		"suiteID":        "an evaluation suite",
		"dimensionID":    "an evaluation dimension",
		"caseID":         "an evaluation case",
		"teamID":         "a team",
		"memoryID":       "a memory",
		"participantID":  "a participant",
		"pinID":          "a pin",
		"stepID":         "a run step",
		"versionName":    "a version NAME on the public catalogue route, which has no project and never serves a private application",
		"entityID":       "icon upload and moderation read no application by it; export/import and pins are classified by pattern",
		"entityType":     "the kind a pin names",
		"id":             "an administration or credential record, not an application",
		"toolkitType":    "a toolkit type",
	}

	router := NewRouter(withEveryReviewedRoute(t, reviewedRouteFields(t)))
	param := regexp.MustCompile(`\{([A-Za-z_]+)\}`)
	seen := map[string]bool{}
	var unclassified []string
	if err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		for _, match := range param.FindAllStringSubmatch(route, -1) {
			key := match[1]
			seen[key] = true
			if middleware.SystemIDKind(route, key, map[string]string{"entityType": "application"}) != middleware.IDNone {
				// The guard needs the project to look in.
				if !strings.Contains(route, "{projectID}") && !strings.Contains(route, "/public_application/") {
					unclassified = append(unclassified, method+" "+route+" names an application without {projectID}")
				}
				continue
			}
			if _, ok := notApplications[key]; ok {
				continue
			}
			// A version id on a skill route is a skill version (its own table).
			if strings.Contains(route, "skill") && (key == "versionID" || key == "versionId") {
				continue
			}
			lower := strings.ToLower(key)
			if strings.Contains(lower, "app") || strings.Contains(lower, "agent") || strings.Contains(lower, "pipeline") || strings.Contains(lower, "version") {
				unclassified = append(unclassified, method+" "+route+" has {"+key+"}, which the guard does not classify")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(unclassified)
	for _, line := range unclassified {
		t.Error(line)
	}
	// The walk must have seen the routes the guard exists for, or it proves nothing.
	for _, key := range []string{"applicationID", "versionID", "appID"} {
		if !seen[key] {
			t.Errorf("the walk saw no route with {%s}: the test is not reaching the application routes", key)
		}
	}
}

func TestSystemIDKindClassifiesTheApplicationAndVersionNames(t *testing.T) {
	for _, test := range []struct {
		pattern, key string
		params       map[string]string
		want         middleware.IDKind
	}{
		{"/api/v2/elitea_core/application/prompt_lib/{projectID}/{applicationID}", "applicationID", nil, middleware.IDApplication},
		{"/api/v2/elitea_core/application_relation/prompt_lib/{projectID}/{appID}/{versionID}", "appID", nil, middleware.IDApplication},
		{"/api/v2/elitea_core/publish/prompt_lib/{projectID}/{versionID}", "versionID", nil, middleware.IDVersion},
		{"/api/v2/elitea_core/upload_icon/prompt_lib/{projectID}/{versionId}", "versionId", nil, middleware.IDVersion},
		{"/api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}/{versionID}", "versionID", nil, middleware.IDNone},
		{"/api/v2/elitea_core/upload_skill_icon/prompt_lib/{projectID}/{versionId}", "versionId", nil, middleware.IDNone},
		{"/api/v2/elitea_core/export_import/prompt_lib/{projectID}/{entityID}", "entityID", nil, middleware.IDApplication},
		{"/api/v2/elitea_core/pin/prompt_lib/{projectID}/{entityType}/{entityID}", "entityID", map[string]string{"entityType": "agent"}, middleware.IDApplication},
		{"/api/v2/elitea_core/pin/prompt_lib/{projectID}/{entityType}/{entityID}", "entityID", map[string]string{"entityType": "toolkit"}, middleware.IDNone},
		{"/api/v2/elitea_core/upload_icon/prompt_lib/{projectID}/{entityID}", "entityID", nil, middleware.IDNone},
	} {
		if got := middleware.SystemIDKind(test.pattern, test.key, test.params); got != test.want {
			t.Errorf("%s {%s} %v = %v, want %v", test.pattern, test.key, test.params, got, test.want)
		}
	}
}
