package drafts_test

// The project resources a pipeline draft may name: the bounded list shown to
// the model, the exact lookup of a name beyond it, and what a failed read does.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	v2drafts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/drafts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// pagedToolkits answers pages like the database reader does.
type pagedToolkits struct {
	rows    []map[string]any
	failAt  int // the call number (1-based) that fails; 0 never
	calls   int
	failure error
}

func (p *pagedToolkits) ListToolkits(_ context.Context, _ string, page, size int) ([]map[string]any, int, error) {
	p.calls++
	if p.failAt != 0 && p.calls >= p.failAt {
		return nil, 0, p.failure
	}
	from := (page - 1) * size
	if from > len(p.rows) {
		from = len(p.rows)
	}
	to := from + size
	if to > len(p.rows) {
		to = len(p.rows)
	}
	return p.rows[from:to], len(p.rows), nil
}

type pagedApps struct {
	rows    []applications.Application
	failAt  int
	calls   int
	failure error
}

func (p *pagedApps) List(_ context.Context, req applications.ListRequest) (applications.ListResponse, error) {
	p.calls++
	if p.failAt != 0 && p.calls >= p.failAt {
		return applications.ListResponse{}, p.failure
	}
	var match []applications.Application
	for _, app := range p.rows {
		if (req.AgentsType == "pipeline") != (app.AgentType == "pipeline") {
			continue
		}
		if req.Search != "" && !strings.Contains(app.Name, req.Search) {
			continue
		}
		match = append(match, app)
	}
	page, size := req.Page, req.PageSize
	if page < 1 {
		page = 1
	}
	from := (page - 1) * size
	if from > len(match) {
		from = len(match)
	}
	to := from + size
	if to > len(match) {
		to = len(match)
	}
	return applications.ListResponse{Rows: match[from:to], Total: len(match)}, nil
}

func manyToolkits(n int) []map[string]any {
	rows := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, map[string]any{"id": fmt.Sprint(i), "name": fmt.Sprintf("tk%03d", i), "toolkit_name": fmt.Sprintf("tk%03d", i), "type": "custom"})
	}
	return rows
}

func manyApps(n int) []applications.Application {
	rows := make([]applications.Application, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, applications.Application{ID: fmt.Sprint(i), Name: fmt.Sprintf("ag%03d", i)})
	}
	return rows
}

func withResources(completer *scripted, perms listPermissionsResolver, toolkits v2drafts.ToolkitsReader, apps v2drafts.AppsReader) *v2drafts.Handler {
	return v2drafts.NewHandler(completer, v2drafts.WithPermissions(perms), v2drafts.WithToolkitsRepo(toolkits), v2drafts.WithAppsRepo(apps))
}

type listPermissionsResolver = auth.PermissionResolver

func toolkitAnswer(name string) string {
	return fmt.Sprintf(`{"state":{"out":{"type":"str"}},"entry_point":"look","nodes":[{"id":"look","type":"toolkit","toolkit_name":%q,"tool":"search","input":[],"output":["out"],"transition":"END"}]}`, name)
}

func agentAnswer(name string) string {
	return fmt.Sprintf(`{"state":{"out":{"type":"str"},"text":{"type":"str","value":"x"}},"entry_point":"ask","nodes":[{"id":"ask","type":"agent","tool":%q,"input":["text"],"input_mapping":{"task":{"type":"variable","value":"text"}},"output":["out"],"transition":"END"}]}`, name)
}

func TestAToolkitBeyondTheBoundedListIsFoundByAnExactLookup(t *testing.T) {
	toolkits := &pagedToolkits{rows: manyToolkits(450)}
	completer := &scripted{answers: []string{toolkitAnswer("tk433")}}
	recorder := serveAs(t, buildRoute, withResources(completer, allListPermissions, toolkits, &pagedApps{}), buildRoute.body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if len(completer.requests) != 1 {
		t.Fatalf("completions = %d: an existing toolkit sent the model into a repair", len(completer.requests))
	}
	if strings.Contains(completer.requests[0].Messages[1].Content, "tk433") {
		t.Error("the prompt list is not bounded")
	}
}

func TestAnAgentBeyondTheBoundedListIsFoundByAnExactLookup(t *testing.T) {
	apps := &pagedApps{rows: manyApps(450)}
	completer := &scripted{answers: []string{agentAnswer("ag433")}}
	recorder := serveAs(t, buildRoute, withResources(completer, allListPermissions, &pagedToolkits{}, apps), buildRoute.body)
	if recorder.Code != http.StatusOK || len(completer.requests) != 1 {
		t.Fatalf("status = %d completions = %d body=%s", recorder.Code, len(completer.requests), recorder.Body.String())
	}
}

func TestANameThatDoesNotExistIsStillNotFoundAmongManyRows(t *testing.T) {
	completer := &scripted{answers: []string{toolkitAnswer("ghost"), toolkitAnswer("ghost")}}
	recorder := serveAs(t, buildRoute, withResources(completer, allListPermissions, &pagedToolkits{rows: manyToolkits(450)}, &pagedApps{}), buildRoute.body)
	got := decode[issuesBody](t, recorder)
	if recorder.Code != http.StatusUnprocessableEntity || len(got.Issues) == 0 || got.Issues[0].Code != "R_TOOLKIT_NOT_FOUND" {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAnExistingNameBeyondTheListStaysNotFoundForACallerWithoutThePermission(t *testing.T) {
	completer := &scripted{answers: []string{toolkitAnswer("tk433"), toolkitAnswer("tk433")}}
	blind := listPermissions{held: []string{"models.applications.applications.list"}}
	toolkits := &pagedToolkits{rows: manyToolkits(450)}
	recorder := serveAs(t, buildRoute, withResources(completer, blind, toolkits, &pagedApps{}), buildRoute.body)
	if recorder.Code != http.StatusUnprocessableEntity || decode[issuesBody](t, recorder).Issues[0].Code != "R_TOOLKIT_NOT_FOUND" {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if toolkits.calls != 0 {
		t.Errorf("the toolkits were read %d times for a caller who may not list them", toolkits.calls)
	}
}

type failingPermissions struct{ err error }

func (f failingPermissions) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{}, f.err
}

func TestAFailedReadEndsTheClickAsAnErrorAndSpendsNoCompletion(t *testing.T) {
	boom := errors.New("connection reset")
	cases := map[string]*v2drafts.Handler{}
	completers := map[string]*scripted{}
	add := func(name string, perms auth.PermissionResolver, toolkits v2drafts.ToolkitsReader, apps v2drafts.AppsReader) {
		c := &scripted{answers: []string{toolkitAnswer("tk001")}}
		completers[name] = c
		cases[name] = withResources(c, perms, toolkits, apps)
	}
	add("toolkit list", allListPermissions, &pagedToolkits{rows: manyToolkits(3), failAt: 1, failure: boom}, &pagedApps{})
	add("agent list", allListPermissions, &pagedToolkits{rows: manyToolkits(3)}, &pagedApps{failAt: 1, failure: boom})
	add("permission lookup", failingPermissions{err: boom}, &pagedToolkits{rows: manyToolkits(3)}, &pagedApps{})
	for name, handler := range cases {
		for _, route := range []pipelineRoute{buildRoute, buildStream} {
			recorder := serveAs(t, route, handler, route.body)
			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("%s %s: status = %d body=%s", name, route.name, recorder.Code, recorder.Body.String())
			}
			if strings.Contains(recorder.Body.String(), "not found") || strings.Contains(recorder.Body.String(), "connection reset") {
				t.Errorf("%s: the body reads as a missing resource or leaks the cause: %s", name, recorder.Body.String())
			}
		}
		if len(completers[name].requests) != 0 {
			t.Errorf("%s: %d completions were spent", name, len(completers[name].requests))
		}
	}
}

func TestADeniedPermissionLookupIsNotAnError(t *testing.T) {
	completer := &scripted{answers: []string{toolkitAnswer("tk001"), toolkitAnswer("tk001")}}
	recorder := serveAs(t, buildRoute, withResources(completer, failingPermissions{err: auth.ErrPermissionDenied}, &pagedToolkits{rows: manyToolkits(3)}, &pagedApps{}), buildRoute.body)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAFailedExactLookupEndsTheClickAsAnErrorWithoutARepair(t *testing.T) {
	// The bounded list reads (call 1); the lookup of a name beyond it fails.
	toolkits := &pagedToolkits{rows: manyToolkits(450), failAt: 2, failure: errors.New("connection reset")}
	completer := &scripted{answers: []string{toolkitAnswer("tk433"), toolkitAnswer("tk433")}}
	for _, route := range []pipelineRoute{buildRoute, buildStream} {
		toolkits.calls = 0
		completer.requests = nil
		recorder := serveAs(t, route, withResources(completer, allListPermissions, toolkits, &pagedApps{}), route.body)
		if route.name == "build" {
			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
			}
		} else if ev := frames(recorder.Body.String()); len(ev) == 0 || ev[len(ev)-1] != v2drafts.EventDraftError || strings.Contains(recorder.Body.String(), "not found") {
			t.Fatalf("events = %v body=%s", ev, recorder.Body.String())
		}
		if len(completer.requests) != 1 {
			t.Errorf("%s: completions = %d, want the one that was spent and no repair", route.name, len(completer.requests))
		}
	}
}

func TestTwoToolkitsWithOneNameGiveAWarning(t *testing.T) {
	rows := []map[string]any{
		{"id": "1", "name": "jira", "toolkit_name": "jira", "type": "custom"},
		{"id": "2", "name": "jira", "toolkit_name": "jira", "type": "custom"},
	}
	completer := &scripted{answers: []string{toolkitAnswer("jira")}}
	recorder := serveAs(t, buildRoute, withResources(completer, allListPermissions, &pagedToolkits{rows: rows}, &pagedApps{}), buildRoute.body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	draft := strictDraft(t, recorder)
	if len(draft.Warnings) != 1 || draft.Warnings[0].Code != "R_NAME_AMBIGUOUS" {
		t.Fatalf("warnings = %+v", draft.Warnings)
	}
}

func TestTwoAgentsWithOneNameBeyondTheListGiveAWarning(t *testing.T) {
	apps := manyApps(450)
	apps = append(apps, applications.Application{ID: "dup", Name: "ag433"})
	completer := &scripted{answers: []string{agentAnswer("ag433")}}
	recorder := serveAs(t, buildRoute, withResources(completer, allListPermissions, &pagedToolkits{}, &pagedApps{rows: apps}), buildRoute.body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if draft := strictDraft(t, recorder); len(draft.Warnings) != 1 || draft.Warnings[0].Code != "R_NAME_AMBIGUOUS" {
		t.Fatalf("warnings = %+v", draft.Warnings)
	}
}
