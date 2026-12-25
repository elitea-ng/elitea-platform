package eliteacore_test

// The User activity summary read (ADR-0058 E10.4b, issue 2707): its example
// validates against its schema, and a request the read cannot answer is
// refused with its registered code before any database work.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"

	specfiles "github.com/elitea-ng/elitea-platform/services/elitea-main/api/openapi"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

const userActivitySummaryPath = "/elitea_core/user_activity_summary/administration"

func loadUserActivitySummaryContract(t *testing.T) auditReadContract {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData(specfiles.SpecYAML)
	if err != nil {
		t.Fatal(err)
	}
	item := doc.Paths.Value(userActivitySummaryPath)
	if item == nil || item.Get == nil || item.Get.OperationID != "getUserActivitySummary" {
		t.Fatalf("v2.yaml has no GET %s with operationId getUserActivitySummary", userActivitySummaryPath)
	}
	media := item.Get.Responses.Value("200").Value.Content.Get("application/json")
	examples := map[string]any{}
	for name, example := range media.Examples {
		examples[name] = example.Value.Value
	}
	if len(examples) == 0 {
		t.Fatal("getUserActivitySummary has no 200 example")
	}
	return auditReadContract{schema: media.Schema.Value, examples: examples}
}

func TestUserActivitySummaryExampleValidatesAgainstItsSchema(t *testing.T) {
	contract := loadUserActivitySummaryContract(t)
	for name, example := range contract.examples {
		if err := contract.schema.VisitJSON(example); err != nil {
			t.Errorf("example %s does not match its schema: %v", name, err)
		}
	}
}

func userActivitySummaryRouter(handler *eliteacore.Handler) chi.Router {
	router := chi.NewRouter()
	router.Get(userActivitySummaryPath, handler.UserActivitySummary)
	return router
}

func TestUserActivitySummaryRefusesWhatItCannotAnswer(t *testing.T) {
	router := userActivitySummaryRouter(eliteacore.NewHandler(nil))
	const window = "&date_from=2026-12-01T00:00:00Z&date_to=2026-12-08T00:00:00Z"
	cases := map[string]struct {
		query string
		code  string
	}{
		"no user":           {"?" + window[1:], "audit.activity_user_invalid"},
		"user zero":         {"?user_id=0" + window, "audit.activity_user_invalid"},
		"user not a number": {"?user_id=ana" + window, "audit.activity_user_invalid"},
		"no window":         {"?user_id=00000000-0000-0000-0000-000000000012", "audit.activity_window_invalid"},
		"no end":            {"?user_id=00000000-0000-0000-0000-000000000012&date_from=2026-12-01T00:00:00Z", "audit.activity_window_invalid"},
		"reversed":          {"?user_id=00000000-0000-0000-0000-000000000012&date_from=2026-12-08T00:00:00Z&date_to=2026-12-01T00:00:00Z", "audit.activity_window_invalid"},
		"91 days":           {"?user_id=00000000-0000-0000-0000-000000000012&date_from=2026-09-01T00:00:00Z&date_to=2026-12-01T00:00:00Z", "audit.activity_window_invalid"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, userActivitySummaryPath+tc.query, nil))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", recorder.Code)
			}
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Code != tc.code {
				t.Fatalf("code %q, want %q", body.Code, tc.code)
			}
		})
	}
}

func TestUserActivitySummaryAcceptsExactlyNinetyDays(t *testing.T) {
	router := userActivitySummaryRouter(eliteacore.NewHandler(nil))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		userActivitySummaryPath+"?user_id=00000000-0000-0000-0000-000000000012&date_from=2026-09-02T00:00:00Z&date_to=2026-12-01T00:00:00Z", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
}
