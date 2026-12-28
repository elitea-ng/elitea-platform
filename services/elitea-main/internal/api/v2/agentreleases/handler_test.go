package agentreleases

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentrelease"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

type fakeStore struct {
	rollbackErr    error
	rollbackReason string
	rollbackActor  objectids.UserID
	getErr         error
}

func (f *fakeStore) ListReleases(context.Context, objectids.ProjectID, objectids.ApplicationID) ([]agentrelease.Release, error) {
	return []agentrelease.Release{{ID: objectids.V4FromTestNumber[objectids.ReleaseID](2), ApplicationID: objectids.ApplicationIDFromTestNumber(31), State: agentrelease.StatePublished, IsHead: true}}, nil
}

func (f *fakeStore) GetRelease(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, releaseID objectids.ReleaseID) (repos.ReleaseDetail, error) {
	if f.getErr != nil {
		return repos.ReleaseDetail{}, f.getErr
	}
	return repos.ReleaseDetail{Release: agentrelease.Release{ID: releaseID, ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), Definition: json.RawMessage(`{"instructions":"x"}`)}}, nil
}

func (f *fakeStore) Rollback(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, releaseID objectids.ReleaseID, actorID objectids.UserID, reason string) (repos.RollbackOutcome, error) {
	f.rollbackReason, f.rollbackActor = reason, actorID
	if f.rollbackErr != nil {
		return repos.RollbackOutcome{}, f.rollbackErr
	}
	return repos.RollbackOutcome{From: agentrelease.Release{ID: objectids.V4FromTestNumber[objectids.ReleaseID](9), ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(40)}, To: agentrelease.Release{ID: releaseID, ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), IsHead: true}}, nil
}

func (f *fakeStore) ListRevisions(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) ([]agentrelease.Revision, error) {
	return nil, nil
}

func serve(t *testing.T, handler *Handler, method, target, body string, signedIn bool) (*httptest.ResponseRecorder, *audit.AnnotationSlot) {
	t.Helper()
	router := chi.NewRouter()
	router.Get(ReleasesPath, handler.List)
	router.Get(ReleasePath, handler.Get)
	router.Post(RollbackPath, handler.Rollback)
	router.Get(RevisionsPath, handler.Revisions)
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx, slot := audit.ContextWithAnnotationSlot(request.Context())
	if signedIn {
		ctx = auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000004", UserID: "00000000-0000-0000-0000-000000000004"})
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request.WithContext(ctx))
	return recorder, slot
}

func TestRollbackAnnotatesTheAuditRecord(t *testing.T) {
	store := &fakeStore{}
	recorder, slot := serve(t, NewHandler(store), http.MethodPost,
		"/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031/00000000-0000-4000-8000-000000000005/rollback", `{"reason":"  v3 is wrong "}`, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
	if store.rollbackReason != "v3 is wrong" || store.rollbackActor != objectids.UserIDFromTestNumber(4) {
		t.Fatalf("rollback got reason %q actor %s", store.rollbackReason, store.rollbackActor)
	}
	annotation, ok := slot.Read()
	if !ok || annotation.Action != AuditActionRolledBack || annotation.EntityType != "application" ||
		annotation.EntityID != nil || annotation.EntityGUID == nil || *annotation.EntityGUID != objectids.ObjectID(objectids.ApplicationIDFromTestNumber(31)) || annotation.ProjectID == nil || *annotation.ProjectID != objectids.ProjectIDFromTestNumber(7) {
		t.Fatalf("annotation = %+v %v", annotation, ok)
	}
	var body struct {
		From, To ReleaseSummary
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.From.ID != objectids.V4FromTestNumber[objectids.ReleaseID](9) || body.To.ID != objectids.V4FromTestNumber[objectids.ReleaseID](5) || !body.To.IsPublishedRelease {
		t.Fatalf("body %s (%v)", recorder.Body, err)
	}
}

// A reason at the 200-character limit is accepted and survives whole in the
// reason column of the audit event; the entity name holds the two releases and
// stays inside the 256 bytes the audit store keeps.
func TestRollbackReasonAtTheLimitFitsTheAuditName(t *testing.T) {
	reason := strings.Repeat("r", maxReasonLength)
	store := &fakeStore{}
	recorder, slot := serve(t, NewHandler(store), http.MethodPost,
		"/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-002147483647/00000000-0000-4000-8000-000000000005/rollback", `{"reason":"`+reason+`"}`, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
	annotation, ok := slot.Read()
	if !ok || annotation.Reason != reason || len(annotation.EntityName) > 256 || strings.Contains(annotation.EntityName, "reason") {
		t.Fatalf("entity name %q (%d bytes), reason %q", annotation.EntityName, len(annotation.EntityName), annotation.Reason)
	}
}

func TestRollbackRefusals(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		body   string
		signed bool
		status int
		code   string
	}{
		{"drift", &agentrelease.DriftError{ToolkitID: objectids.ToolkitIDFromTestNumber(3), Reason: agentrelease.DriftToolkitMissing}, "", true, http.StatusConflict, agentrelease.DriftCode},
		{"not found", agentrelease.ErrNotFound, "", true, http.StatusNotFound, agentrelease.NotFoundCode},
		{"no head", agentrelease.ErrNotPublished, "", true, http.StatusConflict, "application_not_published"},
		{"already head", agentrelease.ErrAlreadyHead, "", true, http.StatusConflict, "release_already_published"},
		{"withdrawn", agentrelease.ErrWithdrawn, "", true, http.StatusConflict, "release_withdrawn"},
		{"unknown field", nil, `{"why":"x"}`, true, http.StatusBadRequest, ""},
		{"reason too long", nil, `{"reason":"` + strings.Repeat("é", 201) + `"}`, true, http.StatusBadRequest, ""},
		{"no user", nil, "", false, http.StatusUnauthorized, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			recorder, slot := serve(t, NewHandler(&fakeStore{rollbackErr: c.err}), http.MethodPost,
				"/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031/00000000-0000-4000-8000-000000000005/rollback", c.body, c.signed)
			if recorder.Code != c.status {
				t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
			}
			if c.code != "" && !strings.Contains(recorder.Body.String(), `"code":"`+c.code+`"`) {
				t.Fatalf("body %s, want code %s", recorder.Body, c.code)
			}
			if _, annotated := slot.Read(); annotated {
				t.Fatal("a refused rollback annotated the audit record")
			}
		})
	}
}

func TestReadsAndUnavailableStore(t *testing.T) {
	recorder, _ := serve(t, NewHandler(&fakeStore{}), http.MethodGet, "/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031", "", true)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"total":1`) {
		t.Fatalf("list %d %s", recorder.Code, recorder.Body)
	}
	recorder, _ = serve(t, NewHandler(&fakeStore{}), http.MethodGet, "/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031/00000000-0000-4000-8000-000000000005", "", true)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"toolkit_pins":[]`) ||
		!strings.Contains(recorder.Body.String(), `"changes":[]`) || !strings.Contains(recorder.Body.String(), `"previous_release_id":null`) {
		t.Fatalf("get %d %s", recorder.Code, recorder.Body)
	}
	recorder, _ = serve(t, NewHandler(&fakeStore{getErr: agentrelease.ErrNotFound}), http.MethodGet, "/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031/00000000-0000-4000-8000-000000000005", "", true)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing release %d", recorder.Code)
	}
	recorder, _ = serve(t, NewHandler(&fakeStore{}), http.MethodGet, "/version_revisions/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031/00000000-0000-0000-0000-000000000041", "", true)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"rows":[]`) {
		t.Fatalf("revisions %d %s", recorder.Code, recorder.Body)
	}
	// A number, upper case and the nil GUID answer like a GUID nobody has.
	for _, bad := range []string{"31", "00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-000000000000"} {
		recorder, _ = serve(t, NewHandler(&fakeStore{}), http.MethodGet, "/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/"+bad, "", true)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("bad id %q: %d", bad, recorder.Code)
		}
	}
	var none *repos.AgentReleases
	recorder, _ = serve(t, NewHandler(none), http.MethodGet, "/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031", "", true)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("no store %d", recorder.Code)
	}
}

func TestRollbackEntityNameNamesBothReleases(t *testing.T) {
	from, to := objectids.V4FromTestNumber[objectids.ReleaseID](5), objectids.V4FromTestNumber[objectids.ReleaseID](3)
	if got := rollbackEntityName(from, to); got != "from release:"+from.String()+" to release:"+to.String() {
		t.Fatalf("name: %q", got)
	}
}

type fakeGovernor struct{ err error }

func (f fakeGovernor) CheckDirectPublish(context.Context, objectids.ProjectID, objectids.ApplicationID) error {
	return f.err
}

// TestRollbackOfGovernedAgentNeedsTheGovernanceRole proves a rollback of an
// agent whose tier needs approval answers 409 change_request_required
// without the governance role, and goes through (audited) with it.
func TestRollbackOfGovernedAgentNeedsTheGovernanceRole(t *testing.T) {
	governed := fakeGovernor{err: agentlifecycle.Refuse(agentlifecycle.ChangeRequiredCode, "needs a change request")}
	for _, c := range []struct {
		name       string
		governor   fakeGovernor
		governance bool
		want       int
	}{
		{"governed, author", governed, false, http.StatusConflict},
		{"governed, governance role", governed, true, http.StatusOK},
		{"low tier", fakeGovernor{}, false, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := &fakeStore{}
			holds := func(*http.Request) (bool, error) { return c.governance, nil }
			recorder, slot := serve(t, NewHandler(store, WithGovernance(c.governor, holds)), http.MethodPost,
				"/application_releases/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031/00000000-0000-4000-8000-000000000005/rollback", `{"reason":"bad"}`, true)
			if recorder.Code != c.want {
				t.Fatalf("status %d, want %d: %s", recorder.Code, c.want, recorder.Body)
			}
			_, annotated := slot.Read()
			if c.want == http.StatusConflict {
				if !strings.Contains(recorder.Body.String(), agentlifecycle.ChangeRequiredCode) || store.rollbackActor != (objectids.UserID{}) || annotated {
					t.Fatalf("refused rollback: body %s, store actor %s, annotated %v", recorder.Body, store.rollbackActor, annotated)
				}
				return
			}
			if store.rollbackActor != objectids.UserIDFromTestNumber(4) || !annotated {
				t.Fatalf("rollback not done or not audited: actor %s, annotated %v", store.rollbackActor, annotated)
			}
		})
	}
}
