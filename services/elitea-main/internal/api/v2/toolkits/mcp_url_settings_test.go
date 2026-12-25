package toolkits_test

// #3950: a Remote MCP saved with a name and no URL was stored, and its page
// opened on a tool list that could never load. The served `mcp` schema has
// always said `required: ["url"]`; Create and Update now enforce it with the
// form's field error, through the real handlers and the real pinned catalogue.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestARemoteMCPIsNotSavedWithoutAURL(t *testing.T) {
	t.Parallel()

	for _, settings := range []string{
		`{}`,
		`{"url": ""}`,
		`{"url": "   "}`,
		`{"url": null}`,
		`{"url": 42}`,
		`{"url": "", "timeout": 300, "headers": {}}`,
	} {
		repo := &defaultsRecordingRepo{storedType: "mcp"}
		router := newDefaultsRouter(t, repo)

		created := postToolkit(t, router, `{"name": "QA5-J1-nourl", "type": "mcp", "settings": `+settings+`}`)
		assertMissingMCPURL(t, created, "create "+settings)

		// An update restating no type is judged by the stored row's type.
		request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011",
			bytes.NewBufferString(`{"settings": `+settings+`}`))
		request.Header.Set("Content-Type", "application/json")
		updated := httptest.NewRecorder()
		router.ServeHTTP(updated, request)
		assertMissingMCPURL(t, updated, "update "+settings)

		if len(repo.creates)+len(repo.updates) != 0 {
			t.Fatalf("%s: a refused save was written", settings)
		}
	}
}

func TestARemoteMCPCreatedWithoutSettingsIsRefused(t *testing.T) {
	t.Parallel()

	repo := &defaultsRecordingRepo{storedType: "mcp"}
	router := newDefaultsRouter(t, repo)
	for _, payload := range []string{
		`{"name": "kit", "type": "mcp"}`,
		`{"name": "kit", "type": "mcp", "settings": null}`,
	} {
		assertMissingMCPURL(t, postToolkit(t, router, payload), "create "+payload)
	}
	if len(repo.creates) != 0 {
		t.Fatal("a refused create was written")
	}
}

func TestATypeOnlyUpdateToARemoteMCPIsJudgedOnTheStoredSettings(t *testing.T) {
	t.Parallel()

	put := func(repo *defaultsRecordingRepo, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011", bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		newDefaultsRouter(t, repo).ServeHTTP(recorder, request)
		return recorder
	}
	urlless := &defaultsRecordingRepo{storedType: "github", storedSettings: map[string]any{"repository": "x"}}
	assertMissingMCPURL(t, put(urlless, `{"type": "mcp"}`), "type-only update")
	if len(urlless.updates) != 0 {
		t.Fatal("a refused update was written")
	}
}

// B3 review: a body that restates the type the row already has changes
// nothing, so a URL-less row stored before the rule can still be renamed by a
// client that always sends the type.
func TestRestatingTheStoredMCPTypeIsNotJudged(t *testing.T) {
	t.Parallel()

	repo := &defaultsRecordingRepo{storedType: "mcp", storedSettings: map[string]any{"url": ""}}
	request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011",
		bytes.NewBufferString(`{"name": "renamed", "type": "mcp"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	newDefaultsRouter(t, repo).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || len(repo.updates) != 1 {
		t.Fatalf("status = %d (updates %d), want 200 and one write; body=%s", recorder.Code, len(repo.updates), recorder.Body.String())
	}
}

// flakyTypeReadRepo fails its second GetToolkit, the first read of the type
// (the save reads the row once before it), and answers the rest.
type flakyTypeReadRepo struct {
	*defaultsRecordingRepo
	reads int
}

func (r *flakyTypeReadRepo) GetToolkit(ctx context.Context, projectID, toolkitID string) (map[string]any, error) {
	r.reads++
	if r.reads == 2 {
		return nil, errors.New("connection reset")
	}
	return r.defaultsRecordingRepo.GetToolkit(ctx, projectID, toolkitID)
}

// B3 review: an update that sends settings and no type is judged by the
// stored type. When the first read of it fails, the later read that resolves
// the type still applies the URL rule: a failed read is not a way past it.
func TestAFailedTypeReadDoesNotLetAURLlessMCPThrough(t *testing.T) {
	t.Parallel()

	repo := &flakyTypeReadRepo{defaultsRecordingRepo: &defaultsRecordingRepo{storedType: "mcp"}}
	request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011", bytes.NewBufferString(`{"settings": {"url": ""}}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	newDefaultsRouter(t, repo).ServeHTTP(recorder, request)
	assertMissingMCPURL(t, recorder, "update after a failed type read")
	if repo.reads < 3 || len(repo.updates) != 0 {
		t.Fatalf("reads = %d, updates = %d; want the type resolved by a later read and nothing written", repo.reads, len(repo.updates))
	}
}

func TestARemoteMCPWithAURLSaves(t *testing.T) {
	t.Parallel()

	repo := &defaultsRecordingRepo{storedType: "mcp"}
	router := newDefaultsRouter(t, repo)
	if recorder := postToolkit(t, router,
		`{"name": "kit", "type": "mcp", "settings": {"url": "https://mcp.example.test/mcp"}}`); recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
	}
	// A rename carries no settings and is never judged by them.
	request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011", bytes.NewBufferString(`{"name": "renamed"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("rename status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
}

func assertMissingMCPURL(t *testing.T, recorder *httptest.ResponseRecorder, label string) {
	t.Helper()
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("%s: status = %d, want 400; body=%s", label, recorder.Code, recorder.Body.String())
	}
	var body struct {
		Valid          *bool `json:"valid"`
		SettingsErrors []struct {
			Loc  []string `json:"loc"`
			Msg  string   `json:"msg"`
			Code string   `json:"code"`
		} `json:"settings_errors"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: body %s: %v", label, recorder.Body.String(), err)
	}
	if body.Valid == nil || *body.Valid {
		t.Fatalf("%s: valid = %v, want false", label, body.Valid)
	}
	// loc[1] is the key the form paints the error beside.
	if len(body.SettingsErrors) != 1 || body.SettingsErrors[0].Code != "missing_url" ||
		len(body.SettingsErrors[0].Loc) != 2 || body.SettingsErrors[0].Loc[0] != "settings" ||
		body.SettingsErrors[0].Loc[1] != "url" || body.SettingsErrors[0].Msg == "" {
		t.Fatalf("%s: settings_errors = %+v", label, body.SettingsErrors)
	}
}
