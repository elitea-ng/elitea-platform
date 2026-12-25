package inventory

import (
	"context"
	"errors"

	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

type guardToolkits map[objectids.ToolkitID]repos.CurrentToolkit

func (g guardToolkits) Get(_ context.Context, _ objectids.ProjectID, id objectids.ToolkitID) (repos.CurrentToolkit, error) {
	if row, ok := g[id]; ok {
		return row, nil
	}
	return repos.CurrentToolkit{}, errors.New("not found")
}

func callGuard(t *testing.T, toolkits guardToolkits, family, body string) (int, string, bool) {
	t.Helper()
	sources := &Sources{SourceRewriter: material.SourceRewriter{Expander: material.Expander{Toolkits: toolkits}}}
	reached := false
	handler := sources.searchGuard().Wrap(func(w http.ResponseWriter, r *http.Request) { reached = true })
	router := chi.NewRouter()
	router.Post("/{project_id}/{toolkit_name}/{tool_name}", handler)
	request := httptest.NewRequest(http.MethodPost, "/"+objectids.ProjectIDFromTestNumber(7).String()+"/"+family+"/get_index_status", strings.NewReader(body))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String(), reached
}

// Review point 12: a direct call on an inventory_search toolkit with no
// Inventory toolkit is refused with the registered code, and a toolkit that is
// gone and one of another type are one answer.
func TestADirectCallOnAnUnconfiguredSearchToolkitIsRefused(t *testing.T) {
	search := func(settings map[string]any) repos.CurrentToolkit {
		return repos.CurrentToolkit{Type: "inventory_search", Settings: settings}
	}
	toolkits := guardToolkits{
		objectids.ToolkitIDFromTestNumber(10): search(map[string]any{}),
		objectids.ToolkitIDFromTestNumber(11): search(map[string]any{"inventory_toolkit": ""}),
		objectids.ToolkitIDFromTestNumber(12): search(map[string]any{"inventory_toolkit": objectids.ToolkitIDFromTestNumber(99).String()}),
		objectids.ToolkitIDFromTestNumber(13): search(map[string]any{"inventory_toolkit": objectids.ToolkitIDFromTestNumber(20).String()}),
		objectids.ToolkitIDFromTestNumber(14): search(map[string]any{"inventory_toolkit": objectids.ToolkitIDFromTestNumber(21).String()}),
		objectids.ToolkitIDFromTestNumber(20): {Type: "inventory", Settings: map[string]any{}},
		objectids.ToolkitIDFromTestNumber(21): {Type: "github", Settings: map[string]any{}},
	}
	body := func(id string) string {
		n, _ := strconv.ParseUint(id, 10, 64)
		return `{"configuration":{"application_id":"` + objectids.ToolkitIDFromTestNumber(n).String() + `"}}`
	}
	notConfigured := faults.InventorySourceNotConfigured.String()
	unavailable := faults.InventorySourceUnavailable.String()
	cases := map[string]struct {
		family, body string
		want         string
		forwarded    bool
	}{
		"unset":                   {"inventory_search", body("10"), notConfigured, false},
		"empty":                   {"inventory_search", body("11"), notConfigured, false},
		"gone":                    {"inventory_search", body("12"), unavailable, false},
		"another type":            {"inventory_search", body("14"), unavailable, false},
		"configured":              {"inventory_search", body("13"), "", true},
		"the Inventory toolkit":   {"inventory_search", body("20"), "", true},
		"not the search family":   {"inventory", body("10"), "", true},
		"a body that is not JSON": {"inventory_search", "not json", "", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			status, answer, reached := callGuard(t, toolkits, tc.family, tc.body)
			if reached != tc.forwarded {
				t.Fatalf("forwarded = %v, want %v (status %d: %s)", reached, tc.forwarded, status, answer)
			}
			if tc.want != "" && (status != http.StatusConflict || !strings.Contains(answer, tc.want)) {
				t.Fatalf("answer %d %s, want %s", status, answer, tc.want)
			}
		})
	}
	_, gone, _ := callGuard(t, toolkits, "inventory_search", body("12"))
	_, other, _ := callGuard(t, toolkits, "inventory_search", body("14"))
	if gone != other {
		t.Fatalf("a toolkit that is gone and one of another type must be one answer:\n%s\n%s", gone, other)
	}
}
