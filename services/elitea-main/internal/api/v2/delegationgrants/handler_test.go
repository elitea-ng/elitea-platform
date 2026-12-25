package delegationgrants

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	appgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationgrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

type fakeService struct {
	err      error
	approve  []dg.Item
	approves int
	view     appgrants.View
}

func (f *fakeService) List(context.Context, objectids.ProjectID, objectids.ApplicationID, bool) ([]appgrants.View, error) {
	return []appgrants.View{f.view}, f.err
}
func (f *fakeService) Get(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ObjectID) (appgrants.View, error) {
	if f.err == dg.ErrGoverned { // the refusal is the approve route's, the read still works
		return f.view, nil
	}
	return f.view, f.err
}
func (f *fakeService) Propose(context.Context, appgrants.ProposeRequest) (appgrants.View, error) {
	return f.view, f.err
}
func (f *fakeService) Approve(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, _ objectids.ObjectID, _ objectids.UserID, choose []dg.Item) (appgrants.View, error) {
	f.approves++
	f.approve = choose
	return f.view, f.err
}
func (f *fakeService) Revoke(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ObjectID, objectids.UserID) (appgrants.View, error) {
	return f.view, f.err
}
func (f *fakeService) Preview(context.Context, appgrants.PreviewRequest) (appgrants.Preview, error) {
	return appgrants.Preview{Callee: dg.Callee{ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(5), Name: "A"}}, f.err
}

func serve(t *testing.T, f Service, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := NewHandler(f)
	r := chi.NewRouter()
	r.Get("/p/{projectID}/{applicationID}", h.List)
	r.Post("/p/{projectID}/{applicationID}", h.Propose)
	r.Get("/preview/{projectID}/{applicationID}", h.Preview)
	r.Get("/g/{projectID}/{applicationID}/{grantID}", h.Get)
	r.Delete("/g/{projectID}/{applicationID}/{grantID}", h.Revoke)
	r.Post("/g/{projectID}/{applicationID}/{grantID}/approve", h.Approve)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func grantView() appgrants.View {
	return appgrants.View{Grant: dg.Grant{ID: objectids.V4FromTestNumber[objectids.ObjectID](3), ProjectID: objectids.ProjectIDFromTestNumber(1), Edge: dg.Edge{CallerEntityID: objectids.ApplicationIDFromTestNumber(2), CalleeEntityID: objectids.ApplicationIDFromTestNumber(1), Kind: dg.EdgeSubAgent}, State: dg.StatePending}}
}

func TestRoutesAnswerTheViewAndMapRefusals(t *testing.T) {
	ok := &fakeService{view: grantView()}
	if rec := serve(t, ok, http.MethodGet, "/p/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"grants"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, ok, http.MethodPost, "/p/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", `{"callee_application_id":"00000000-0000-0000-0000-000000000001","callee_version_id":"00000000-0000-0000-0000-000000000005","edge_kind":"sub_agent"}`); rec.Code != http.StatusCreated {
		t.Fatalf("propose: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, ok, http.MethodPost, "/p/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", `{"callee_application_id":"00000000-0000-0000-0000-000000000001"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("propose without a version: %d", rec.Code)
	}
	if rec := serve(t, ok, http.MethodPost, "/p/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", `{"x":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("propose with an unknown member: %d", rec.Code)
	}
	if rec := serve(t, ok, http.MethodGet, "/preview/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002?callee_application_id=00000000-0000-0000-0000-000000000001&callee_version_id=00000000-0000-0000-0000-000000000005&edge_kind=sub_agent", ""); rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, ok, http.MethodGet, "/preview/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002?callee_application_id=00000000-0000-0000-0000-000000000001", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("preview without a version: %d", rec.Code)
	}
	if rec := serve(t, &fakeService{err: dg.ErrNotFound, view: grantView()}, http.MethodGet, "/g/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/x", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("a bad grant id answers like an unknown one: %d", rec.Code)
	}
	for err, want := range map[error]int{
		dg.ErrNotFound: 404, dg.ErrCalleeNotFound: 404, dg.ErrActiveEdgeExists: 409, dg.ErrWrongState: 409,
		dg.ErrSelfApproval: 403, dg.ErrNothingToApprove: 400, dg.ErrInvalid: 400,
	} {
		if rec := serve(t, &fakeService{err: err, view: grantView()}, http.MethodDelete, "/g/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-4000-8000-000000000003", ""); rec.Code != want {
			t.Errorf("%v: %d, want %d", err, rec.Code, want)
		}
	}
}

func TestApproveTakesTheChosenItemsAndPointsAGovernedGrantAtItsChangeRequest(t *testing.T) {
	f := &fakeService{view: grantView()}
	body := `{"items":[{"kind":"toolkit","name":"toolkit:11"}]}`
	if rec := serve(t, f, http.MethodPost, "/g/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-4000-8000-000000000003/approve", body); rec.Code != http.StatusOK || len(f.approve) != 1 || f.approve[0].Name != "toolkit:11" {
		t.Fatalf("approve with items: %d %s %+v", rec.Code, rec.Body, f.approve)
	}
	// No body, or items: null, keeps everything (nil), an empty list keeps nothing.
	f = &fakeService{view: grantView()}
	serve(t, f, http.MethodPost, "/g/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-4000-8000-000000000003/approve", "")
	if f.approves != 1 || f.approve != nil {
		t.Fatalf("no body keeps all: %+v", f.approve)
	}
	serve(t, f, http.MethodPost, "/g/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-4000-8000-000000000003/approve", `{"items":[]}`)
	if f.approve == nil || len(f.approve) != 0 {
		t.Fatalf("an empty list keeps none: %+v", f.approve)
	}

	governed := grantView()
	governed.ChangeRequestID = objectids.V4FromTestNumber[objectids.ObjectID](77)
	gf := &fakeService{err: dg.ErrGoverned, view: governed}
	rec := serve(t, gf, http.MethodPost, "/g/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-4000-8000-000000000003/approve", "")
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusConflict || out["code"] != GovernedCode || out["change_request_id"] != "00000000-0000-4000-8000-000000000077" {
		t.Fatalf("governed: %d %s", rec.Code, rec.Body)
	}
}

// knownAgents is a service that has one agent and answers every other one as
// the store does: an empty list, or not found.
type knownAgents struct {
	fakeService
	known objectids.ApplicationID
}

func (k *knownAgents) List(_ context.Context, _ objectids.ProjectID, caller objectids.ApplicationID, _ bool) ([]appgrants.View, error) {
	if caller != k.known {
		return nil, nil
	}
	return []appgrants.View{k.view}, nil
}

func (k *knownAgents) Get(_ context.Context, _ objectids.ProjectID, caller objectids.ApplicationID, _ objectids.ObjectID) (appgrants.View, error) {
	if caller != k.known {
		return appgrants.View{}, dg.ErrNotFound
	}
	return k.view, nil
}

func (k *knownAgents) Revoke(_ context.Context, _ objectids.ProjectID, caller objectids.ApplicationID, _ objectids.ObjectID, _ objectids.UserID) (appgrants.View, error) {
	if caller != k.known {
		return appgrants.View{}, dg.ErrNotFound
	}
	return k.view, nil
}

// An id that is not a GUID (a number, upper case, empty, the nil GUID) answers
// exactly as a GUID nobody has: the same status and the same body. A project
// that is not a GUID is not found either.
func TestAnIdThatIsNotAGUIDAnswersLikeAnUnknownOne(t *testing.T) {
	project := "00000000-0000-0000-0000-000000000001"
	unknown := "00000000-0000-0000-0000-0000000000ff"
	service := &knownAgents{fakeService: fakeService{view: grantView()}, known: objectids.ApplicationIDFromTestNumber(2)}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/p/" + project + "/%s"},
		{http.MethodGet, "/g/" + project + "/%s/00000000-0000-4000-8000-000000000003"},
		{http.MethodDelete, "/g/" + project + "/%s/00000000-0000-4000-8000-000000000003"},
	} {
		want := serve(t, service, route.method, strings.Replace(route.path, "%s", unknown, 1), "")
		for _, id := range []string{"7", "0000000A-0000-0000-0000-000000000002", "00000000-0000-0000-0000-000000000000", "%20"} {
			got := serve(t, service, route.method, strings.Replace(route.path, "%s", id, 1), "")
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("%s %s with %q: %d %s, want %d %s", route.method, route.path, id, got.Code, got.Body, want.Code, want.Body)
			}
		}
	}
	for _, id := range []string{"7", "0000000A-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000000"} {
		if rec := serve(t, service, http.MethodGet, "/p/"+id+"/"+unknown, ""); rec.Code != http.StatusNotFound {
			t.Errorf("project %q: %d", id, rec.Code)
		}
	}
	// A number in a body is a bad request, as any text that is not a GUID.
	if rec := serve(t, service, http.MethodPost, "/p/"+project+"/"+unknown, `{"callee_application_id":1,"callee_version_id":5}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a number in a body: %d", rec.Code)
	}
}
