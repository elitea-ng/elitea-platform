package eliteacore_test

// Issue 3721, against the real schema: the version validator answers
// toolkit_errors for an attached toolkit whose credential fails, and nothing
// for a sub-agent or a toolkit whose credential passes. Before the fix the
// route answered {"valid": true} only, so the agent page's toolkit card had
// nothing to warn from.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// titleVerdicts answers each credential reference by its title.
type titleVerdicts map[string]configurations.ToolkitCredentialVerdict

func (v titleVerdicts) CheckToolkitCredentialReference(_ context.Context, _ objectids.ProjectID, _ *objectids.UserID, _ string, reference map[string]any) configurations.ToolkitCredentialVerdict {
	title, _ := reference["elitea_title"].(string)
	return v[title]
}

func TestVersionValidatorReportsTheToolkitWhoseCredentialFails(t *testing.T) {
	pool := newPublishCopyPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var appID objectids.ApplicationID
	var versionID objectids.ApplicationVersionID
	{
		agent := dbtest.On(pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{
			Name: "validator agent", Description: "seeded", VersionName: "latest", Status: "draft", Type: "agent", Instructions: "help"})
		appID, versionID = agent.ID, agent.VersionID
	}
	attach := func(name, toolType, settings string) objectids.ToolkitID {
		t.Helper()
		var toolID objectids.ToolkitID
		if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
VALUES ($1, $2, $3::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', 'seeded', '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`, name, toolType, settings).Scan(&toolID); err != nil {
			t.Fatalf("seed toolkit %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at)
VALUES ($1, $2, 'agent', $3, '[]'::jsonb, now() AT TIME ZONE 'UTC')`, versionID, appID, toolID); err != nil {
			t.Fatalf("attach toolkit %s: %v", name, err)
		}
		return toolID
	}
	broken := attach("broken", "github", `{"github_configuration": {"elitea_title": "cred-bad", "private": false}}`)
	attach("healthy", "github", `{"github_configuration": {"elitea_title": "cred-good", "private": false}}`)
	attach("sub-agent", "application", `{"application_id":"00000000-0000-0000-0000-000000000001", "application_version_id":"00000000-0000-0000-0000-000000000001"}`)

	handler := eliteacore.NewHandler(pool, eliteacore.WithToolkitCredentialChecker(titleVerdicts{
		"cred-bad": {Failed: true, Reason: "auth_failed", Message: "Authentication failed. The provider rejected this credential."},
	}))
	router := chi.NewRouter()
	router.Get("/version_validator/prompt_lib/{projectID}/{applicationID}/{versionID}", handler.VersionValidator)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/version_validator/prompt_lib/00000000-0000-0000-0000-000000000001/%s/%s", appID, versionID), nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Valid         bool `json:"valid"`
		ToolkitErrors []struct {
			Type   string `json:"type"`
			Loc    []any  `json:"loc"`
			Msg    string `json:"msg"`
			Reason string `json:"reason"`
		} `json:"toolkit_errors"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	if !body.Valid {
		t.Fatalf("valid = false for an existing version")
	}
	if len(body.ToolkitErrors) != 1 {
		t.Fatalf("toolkit_errors = %+v, want exactly the broken toolkit", body.ToolkitErrors)
	}
	entry := body.ToolkitErrors[0]
	if entry.Type != "connection_error" || entry.Reason != "auth_failed" || entry.Msg == "" {
		t.Fatalf("entry = %+v, want a connection_error with auth_failed and a message", entry)
	}
	if len(entry.Loc) != 3 || entry.Loc[0] != "tools" || entry.Loc[1] != broken.String() {
		t.Fatalf("loc = %v, want [tools %s __root__]", entry.Loc, broken)
	}

	// An unknown version answers valid=false and checks nothing.
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/version_validator/prompt_lib/00000000-0000-0000-0000-000000000001/%s/%s", appID, objectids.ApplicationVersionIDFromTestNumber(1000)), nil))
	var unknown map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &unknown); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("unknown version answered %d %s", recorder.Code, recorder.Body.String())
	}
	if errs, ok := unknown["toolkit_errors"].([]any); unknown["valid"] != false || !ok || len(errs) != 0 {
		t.Fatalf("unknown version answered %v, want valid=false and an empty toolkit_errors", unknown)
	}
}
