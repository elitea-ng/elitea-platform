package toolkits_test

// The toolkit target scope (ADR-0044 amendment 2, A2.3, #4595): under
// `required`, and always under the governed credential profile, a toolkit of a
// family that can write is not saved without a list of allowed targets. Open
// saves as before. Only a save is judged.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type scopeRepo struct {
	*defaultsRecordingRepo
	forks int
}

func (r *scopeRepo) ForkToolkit(context.Context, string, map[string]any) (toolkits.Tool, error) {
	r.forks++
	return toolkits.Tool{}, nil
}

// approvedFamilies approves every family, so a governed gate (approved_only)
// leaves the target scope as the only reason to refuse.
func approvedFamilies() connectorGrants {
	var approved []connectorapproval.ApprovedConnector
	for _, toolkitType := range append(toolkittargets.Types(), "jira") {
		approved = append(approved, connectorapproval.ApprovedConnector{TargetKind: connectorapproval.TargetToolkitType, Target: toolkitType})
	}
	return connectorGrants{approved: approved}
}

func newScopeRouter(t *testing.T, repo toolkits.Repository, scope platformconfig.ToolkitTargetScope, governed bool, readErr error) http.Handler {
	t.Helper()
	gate, err := connectorapproval.NewGate(func(context.Context) (platformconfig.CatalogueSettings, error) {
		return platformconfig.CatalogueSettings{ToolkitTargetScope: scope}, readErr
	}, approvedFamilies(), governed)
	if err != nil {
		t.Fatal(err)
	}
	handler := toolkits.NewHandlerWithRepo(repo, toolkits.WithCatalogue(pinnedCatalogue(t)), toolkits.WithConnectorGate(gate))
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(),
				auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", AuthType: "user"})))
		})
	})
	router.With(toolkits.SignedInCaller).Post("/tools/prompt_lib/{projectID}", handler.Create)
	router.Put("/tool/prompt_lib/{projectID}/{toolkitID}", handler.Update)
	router.Post("/fork_toolkit/prompt_lib/{projectID}", handler.ForkToolkit)
	return router
}

func doScope(t *testing.T, router http.Handler, method, path, payload string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(payload))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

const (
	scopeProject = "00000000-0000-0000-0000-000000000001"
	scopeKit     = "00000000-0000-0000-0000-000000000011"
)

func TestRequiredScopeRefusesAWriteCapableToolkitWithNoListOnCreateAndUpdate(t *testing.T) {
	t.Parallel()
	for _, family := range targetFamilies {
		t.Run(family.toolkitType, func(t *testing.T) {
			t.Parallel()
			repo := &scopeRepo{defaultsRecordingRepo: &defaultsRecordingRepo{storedType: family.toolkitType}}
			router := newScopeRouter(t, repo, platformconfig.ToolkitTargetScopeRequired, false, nil)
			settings := `{` + family.settings + `}`
			created := doScope(t, router, http.MethodPost, "/tools/prompt_lib/"+scopeProject,
				`{"name": "kit", "type": "`+family.toolkitType+`", "settings": `+settings+`}`)
			assertTargetsRefused(t, created, faults.ToolkitAllowedTargetsRequired, "create")
			updated := doScope(t, router, http.MethodPut, "/tool/prompt_lib/"+scopeProject+"/"+scopeKit, `{"settings": `+settings+`}`)
			assertTargetsRefused(t, updated, faults.ToolkitAllowedTargetsRequired, "update")
			// An empty list is no list.
			empty := doScope(t, router, http.MethodPost, "/tools/prompt_lib/"+scopeProject,
				`{"name": "kit", "type": "`+family.toolkitType+`", "settings": {`+family.settings+`, "allowed_targets": []}}`)
			assertTargetsRefused(t, empty, faults.ToolkitAllowedTargetsRequired, "empty list")
			if len(repo.creates)+len(repo.updates) != 0 {
				t.Fatal("a refused save was written")
			}
			// With a list the same save goes through.
			saved := doScope(t, router, http.MethodPost, "/tools/prompt_lib/"+scopeProject,
				`{"name": "kit", "type": "`+family.toolkitType+`", "settings": {`+family.settings+`, "allowed_targets": `+family.list+`}}`)
			if saved.Code != http.StatusCreated {
				t.Fatalf("a toolkit with a list: status %d body %s", saved.Code, saved.Body.String())
			}
		})
	}
}

func TestOpenScopeSavesWithNoList(t *testing.T) {
	t.Parallel()
	for _, scope := range []platformconfig.ToolkitTargetScope{platformconfig.ToolkitTargetScopeOpen, ""} {
		repo := &scopeRepo{defaultsRecordingRepo: &defaultsRecordingRepo{storedType: "github"}}
		router := newScopeRouter(t, repo, scope, false, nil)
		recorder := doScope(t, router, http.MethodPost, "/tools/prompt_lib/"+scopeProject,
			`{"name": "kit", "type": "github", "settings": {"github_configuration": {"elitea_title": "c", "private": false}, "repository": "acme/widgets"}}`)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("scope %q: status %d body %s", scope, recorder.Code, recorder.Body.String())
		}
	}
}

func TestTheGovernedProfileForcesRequiredWhateverTheSettingSays(t *testing.T) {
	t.Parallel()
	repo := &scopeRepo{defaultsRecordingRepo: &defaultsRecordingRepo{storedType: "github"}}
	router := newScopeRouter(t, repo, platformconfig.ToolkitTargetScopeOpen, true, nil)
	recorder := doScope(t, router, http.MethodPost, "/tools/prompt_lib/"+scopeProject,
		`{"name": "kit", "type": "github", "settings": {"github_configuration": {"elitea_title": "c", "private": false}, "repository": "acme/widgets"}}`)
	assertTargetsRefused(t, recorder, faults.ToolkitAllowedTargetsRequired, "governed")
}

func TestAToolkitOfAnotherFamilyIsNotJudgedByTheScope(t *testing.T) {
	t.Parallel()
	repo := &scopeRepo{defaultsRecordingRepo: &defaultsRecordingRepo{storedType: "jira"}}
	router := newScopeRouter(t, repo, platformconfig.ToolkitTargetScopeRequired, true, nil)
	recorder := doScope(t, router, http.MethodPost, "/tools/prompt_lib/"+scopeProject,
		`{"name": "j", "type": "jira", "settings": {}}`)
	if bytes.Contains(recorder.Body.Bytes(), []byte(faults.ToolkitAllowedTargetsRequired)) {
		t.Fatalf("jira was judged by the scope: %s", recorder.Body.String())
	}
}

func TestAnUnreadableScopeRefusesTheSaveAndRenamesStayFree(t *testing.T) {
	t.Parallel()
	repo := &scopeRepo{defaultsRecordingRepo: &defaultsRecordingRepo{storedType: "github"}}
	router := newScopeRouter(t, repo, platformconfig.ToolkitTargetScopeOpen, false, errors.New("database down"))
	recorder := doScope(t, router, http.MethodPost, "/tools/prompt_lib/"+scopeProject,
		`{"name": "kit", "type": "github", "settings": {"github_configuration": {"elitea_title": "c", "private": false}, "repository": "acme/widgets"}}`)
	// The connector gate reads the same section first and answers 503.
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreadable: status = %d, want 503; body=%s", recorder.Code, recorder.Body.String())
	}
	if len(repo.creates) != 0 {
		t.Fatal("a save was written on a guess")
	}
	// A rename sends no settings and no type: it is not a change of what the
	// toolkit can reach, so it is not judged.
	required := newScopeRouter(t, repo, platformconfig.ToolkitTargetScopeRequired, true, nil)
	renamed := doScope(t, required, http.MethodPut, "/tool/prompt_lib/"+scopeProject+"/"+scopeKit, `{"name": "new name"}`)
	if renamed.Code == http.StatusBadRequest {
		t.Fatalf("a rename was refused: %s", renamed.Body.String())
	}
}

func TestRequiredScopeRefusesAForkOfAToolkitWithNoList(t *testing.T) {
	t.Parallel()
	repo := &scopeRepo{defaultsRecordingRepo: &defaultsRecordingRepo{
		storedType:     "github",
		storedSettings: map[string]any{"repository": "acme/widgets"},
	}}
	router := newScopeRouter(t, repo, platformconfig.ToolkitTargetScopeRequired, false, nil)
	recorder := doScope(t, router, http.MethodPost, "/fork_toolkit/prompt_lib/"+scopeProject, `{"source_id": "`+scopeKit+`"}`)
	assertTargetsRefused(t, recorder, faults.ToolkitAllowedTargetsRequired, "fork")
	if repo.forks != 0 {
		t.Fatal("a refused fork was written")
	}
	repo.storedSettings = map[string]any{"repository": "acme/widgets", "allowed_targets": []any{"acme/widgets"}}
	if recorder := doScope(t, router, http.MethodPost, "/fork_toolkit/prompt_lib/"+scopeProject, `{"source_id": "`+scopeKit+`"}`); recorder.Code != http.StatusOK || repo.forks != 1 {
		t.Fatalf("a fork of a toolkit with a list: status %d forks %d", recorder.Code, repo.forks)
	}
}

// A failed read answers with an error: a save or a fork whose stored toolkit
// cannot be read is not made unjudged, under the scope `required`.
func TestAFailedReadOfTheStoredToolkitAnswersWithAnErrorAndWritesNothing(t *testing.T) {
	t.Parallel()
	for name, readErr := range map[string]error{"missing row": pgx.ErrNoRows, "store down": errors.New("connection refused")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := &scopeRepo{defaultsRecordingRepo: &defaultsRecordingRepo{storedType: "jira", getErr: readErr}}
			router := newScopeRouter(t, repo, platformconfig.ToolkitTargetScopeRequired, false, nil)
			// A type-only change into a family that can write.
			update := doScope(t, router, http.MethodPut, "/tool/prompt_lib/"+scopeProject+"/"+scopeKit, `{"type": "github"}`)
			if update.Code < http.StatusBadRequest || len(repo.updates) != 0 {
				t.Fatalf("update: status %d, %d writes, body %s", update.Code, len(repo.updates), update.Body.String())
			}
			fork := doScope(t, router, http.MethodPost, "/fork_toolkit/prompt_lib/"+scopeProject, `{"source_id": "`+scopeKit+`"}`)
			want := http.StatusInternalServerError
			if errors.Is(readErr, pgx.ErrNoRows) {
				want = http.StatusNotFound
			}
			if fork.Code != want || repo.forks != 0 {
				t.Fatalf("fork: status %d (want %d), %d forks, body %s", fork.Code, want, repo.forks, fork.Body.String())
			}
		})
	}
}
