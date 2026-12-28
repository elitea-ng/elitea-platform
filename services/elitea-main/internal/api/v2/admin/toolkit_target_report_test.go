package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkittargetreport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type reportSource struct{ toolkits []toolkittargetreport.Toolkit }

func (s reportSource) Toolkits(context.Context) (toolkittargetreport.ToolkitList, error) {
	return toolkittargetreport.ToolkitList{Toolkits: s.toolkits}, nil
}

func (reportSource) Calls(context.Context, time.Time, []toolkittargetreport.Key) (map[toolkittargetreport.Key]toolkittargetreport.Calls, error) {
	return nil, nil
}

func (reportSource) IndexTargets(context.Context, time.Time, []toolkittargetreport.Key) (map[toolkittargetreport.Key][]toolkittargetreport.Target, error) {
	return nil, nil
}

type reportGrants struct{}

func (reportGrants) ApprovedConnectors(context.Context, objectids.ProjectID) ([]connectorapproval.ApprovedConnector, error) {
	return nil, nil
}

func reportGate(t *testing.T, scope platformconfig.ToolkitTargetScope, governed bool) *connectorapproval.Gate {
	t.Helper()
	gate, err := connectorapproval.NewGate(func(context.Context) (platformconfig.CatalogueSettings, error) {
		return platformconfig.CatalogueSettings{ToolkitTargetScope: scope}, nil
	}, reportGrants{}, governed)
	if err != nil {
		t.Fatal(err)
	}
	return gate
}

func getReport(h *Handler) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	h.ToolkitTargetReport(recorder, httptest.NewRequest(http.MethodGet, "/console/toolkit_target_report", nil))
	return recorder
}

// A deployment that did not wire the report answers 503, never an empty
// report that would read as "no toolkit is affected".
func TestToolkitTargetReportIsUnavailableUnwired(t *testing.T) {
	if got := getReport(&Handler{}).Code; got != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", got)
	}
	h := &Handler{}
	WithToolkitTargetReport(nil, reportSource{})(h)
	if got := getReport(h).Code; got != http.StatusServiceUnavailable {
		t.Fatalf("no gate: status %d, want 503", got)
	}
}

func TestToolkitTargetReportListsTheToolkitsWithNoListAndTheScopeInForce(t *testing.T) {
	source := reportSource{toolkits: []toolkittargetreport.Toolkit{
		{ProjectID: "00000000-0000-4000-8000-000000000001", ID: "00000000-0000-4000-8000-0000000000a1",
			Name: "repo tools", Type: "github", Settings: map[string]any{}},
		{ProjectID: "00000000-0000-4000-8000-000000000001", ID: "00000000-0000-4000-8000-0000000000a2",
			Name: "scoped", Type: "github", Settings: map[string]any{"allowed_targets": []any{"acme/widgets"}}},
	}}
	h := &Handler{}
	WithToolkitTargetReport(reportGate(t, platformconfig.ToolkitTargetScopeOpen, true), source)(h)
	recorder := getReport(h)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d %s", recorder.Code, recorder.Body)
	}
	var body struct {
		Stored    string `json:"stored_scope"`
		Effective string `json:"effective_scope"`
		Governed  bool   `json:"governed_profile"`
		Toolkits  []struct {
			Name string `json:"name"`
		} `json:"toolkits"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Stored != "open" || body.Effective != "required" || !body.Governed {
		t.Fatalf("scopes = %+v: the governed profile forces required over a stored open", body)
	}
	if len(body.Toolkits) != 1 || body.Toolkits[0].Name != "repo tools" {
		t.Fatalf("toolkits = %+v, want only the one with no list", body.Toolkits)
	}
}
