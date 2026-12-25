package securitycontent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

var p7 = objectids.V4FromTestNumber[objectids.ProjectID](7)

type fakeStore struct {
	err     error
	set     bool
	enabled bool
	actor   objectids.UserID
	project objectids.ProjectID
}

func (f *fakeStore) Read(_ context.Context, id objectids.ProjectID) (signalconfig.ProjectContent, error) {
	f.project = id
	return signalconfig.ProjectContent{ExcerptEnabled: true, ExcerptAvailable: false}, f.err
}

func (f *fakeStore) Set(_ context.Context, id objectids.ProjectID, actor objectids.UserID, enabled bool) (signalconfig.ProjectContent, error) {
	f.project, f.actor, f.enabled, f.set = id, actor, enabled, true
	return signalconfig.ProjectContent{ExcerptEnabled: enabled, ExcerptAvailable: true}, f.err
}

func serveAs(h *Handler, user *auth.User, method, id, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Get(ProjectPath, h.Get)
	router.Put(ProjectPath, h.Put)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/security_content/prompt_lib/"+id, bytes.NewBufferString(body))
	if user != nil {
		req = req.WithContext(auth.ContextWithUser(req.Context(), *user))
	}
	router.ServeHTTP(rec, req)
	return rec
}

func serve(h *Handler, method, id, body string) *httptest.ResponseRecorder {
	return serveAs(h, &auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"}, method, id, body)
}

func TestHandlerDecodesAndMapsErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		method, id, body string
		err              error
		want             int
		set              bool
	}{
		"get":           {http.MethodGet, p7.String(), "", nil, http.StatusOK, false},
		"put on":        {http.MethodPut, p7.String(), `{"excerpt_enabled": true}`, nil, http.StatusOK, true},
		"put off":       {http.MethodPut, p7.String(), `{"excerpt_enabled": false}`, nil, http.StatusOK, true},
		"null":          {http.MethodPut, p7.String(), `{"excerpt_enabled": null}`, nil, http.StatusBadRequest, false},
		"missing key":   {http.MethodPut, p7.String(), `{}`, nil, http.StatusBadRequest, false},
		"extra key":     {http.MethodPut, p7.String(), `{"excerpt_enabled": true, "ceiling": "excerpt"}`, nil, http.StatusBadRequest, false},
		"not a boolean": {http.MethodPut, p7.String(), `{"excerpt_enabled": "yes"}`, nil, http.StatusBadRequest, false},
		"not json":      {http.MethodPut, p7.String(), `on`, nil, http.StatusBadRequest, false},
		"bad id":        {http.MethodGet, "x", "", nil, http.StatusNotFound, false},
		"number":        {http.MethodGet, "7", "", nil, http.StatusNotFound, false},
		"nil GUID":      {http.MethodGet, "00000000-0000-0000-0000-000000000000", "", nil, http.StatusNotFound, false},
		"store failure": {http.MethodPut, p7.String(), `{"excerpt_enabled": true}`, errors.New("boom"), http.StatusInternalServerError, true},
		"no excerpt":    {http.MethodPut, p7.String(), `{"excerpt_enabled": true}`, signalconfig.ErrExcerptUnavailable, http.StatusConflict, true},
	} {
		fake := &fakeStore{err: tc.err}
		got := serve(NewHandler(fake), tc.method, tc.id, tc.body)
		if got.Code != tc.want || fake.set != tc.set {
			t.Errorf("%s: %d (set %v), want %d (set %v)", name, got.Code, fake.set, tc.want, tc.set)
		}
		if got.Code == http.StatusInternalServerError && bytes.Contains(got.Body.Bytes(), []byte("boom")) {
			t.Errorf("%s: the raw error reached the caller: %s", name, got.Body)
		}
	}
	if got := serve(NewHandler(nil), http.MethodGet, p7.String(), ""); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("no store = %d, want 503", got.Code)
	}
}

// The write's author is the signed-in person. With no principal the PUT is
// 401; an authenticated caller that is not a person (an API token) is 403,
// so a client does not take it for an expired session. Neither writes.
func TestHandlerPassesTheActor(t *testing.T) {
	fake := &fakeStore{}
	if got := serve(NewHandler(fake), http.MethodPut, p7.String(), `{"excerpt_enabled": true}`); got.Code != http.StatusOK || fake.actor != objectids.UserIDFromTestNumber(41) || fake.project != p7 || !fake.enabled {
		t.Fatalf("PUT = %d, actor %s project %s enabled %v", got.Code, fake.actor, fake.project, fake.enabled)
	}
	for name, tc := range map[string]struct {
		user *auth.User
		want int
	}{
		"anonymous":       {nil, http.StatusUnauthorized},
		"token":           {&auth.User{ID: "t", TokenID: "00000000-0000-0000-0000-000000000009", AuthType: "token"}, http.StatusForbidden},
		"id out of int32": {&auth.User{ID: "00000000-0000-0000-0000-004294967296", UserID: "00000000-0000-0000-0000-004294967296"}, http.StatusForbidden},
	} {
		fake := &fakeStore{}
		if got := serveAs(NewHandler(fake), tc.user, http.MethodPut, p7.String(), `{"excerpt_enabled": true}`); got.Code != tc.want || fake.set {
			t.Errorf("%s: PUT = %d (set %v), want %d and no write", name, got.Code, fake.set, tc.want)
		}
	}
}

// The GET (and the PUT) reveal exactly excerpt_enabled and
// excerpt_available, two booleans: never the ceiling or another setting.
func TestResponseRevealsOnlyTheSwitch(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		got := serve(NewHandler(&fakeStore{}), method, p7.String(), `{"excerpt_enabled": true}`)
		var walked map[string]any
		if err := json.Unmarshal(got.Body.Bytes(), &walked); err != nil {
			t.Fatalf("%s: %v (%s)", method, err, got.Body)
		}
		keys := make([]string, 0, len(walked))
		for k, v := range walked {
			keys = append(keys, k)
			if _, ok := v.(bool); !ok {
				t.Errorf("%s: %s is a %T, not a boolean", method, k, v)
			}
		}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"excerpt_available", "excerpt_enabled"}) {
			t.Errorf("%s: the body has %v", method, keys)
		}
	}
}
