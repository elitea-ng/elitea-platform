package adminplans_test

// The routes of the plan page: who reaches them, that reading applies nothing,
// and how each refusal of the plan store is answered.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminplans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

const planID = "pl_0123456789abcdef0123456789abcdef"

type fakeStore struct {
	calls   []string
	err     error
	plan    plans.Plan
	confirm plans.ConfirmInput
	apply   plans.ConsoleApplyInput
	person  steprunner.Person
	fill    plans.SlotInput
}

func (f *fakeStore) ShowSlot(_ context.Context, p steprunner.Person, _ string, _ int) (plans.Plan, error) {
	f.calls, f.person = append(f.calls, "slot"), p
	return f.plan, f.err
}

func (f *fakeStore) FillSlot(_ context.Context, in plans.SlotInput) (plans.Plan, error) {
	f.calls, f.fill = append(f.calls, "fill"), in
	return f.plan, f.err
}

func (f *fakeStore) EmptySlot(_ context.Context, p steprunner.Person, _ string, _ int) (plans.Plan, error) {
	f.calls, f.person = append(f.calls, "empty"), p
	return f.plan, f.err
}

func (f *fakeStore) Show(_ context.Context, p steprunner.Person, _ string) (plans.Plan, error) {
	f.calls, f.person = append(f.calls, "show"), p
	return f.plan, f.err
}

func (f *fakeStore) Confirm(_ context.Context, in plans.ConfirmInput) (plans.Plan, error) {
	f.calls, f.confirm = append(f.calls, "confirm"), in
	return f.plan, f.err
}

func (f *fakeStore) ApplyInConsole(_ context.Context, in plans.ConsoleApplyInput) (plans.Plan, error) {
	f.calls, f.apply = append(f.calls, "apply"), in
	return f.plan, f.err
}

func (f *fakeStore) Decline(_ context.Context, p steprunner.Person, _ string) (plans.Plan, error) {
	f.calls, f.person = append(f.calls, "decline"), p
	return f.plan, f.err
}

type grants []string

func (g grants) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{Permissions: g}, nil
}

func person() auth.User {
	return auth.User{
		ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", Email: "ada@example.com", CredentialKind: auth.CredentialKindForm, BrowserSessionRef: 3,
		BrowserSessionProvider: browsersession.ProviderForm, BrowserSessionAuthenticationProven: true,
		BrowserSessionAuthenticatedAt: time.Now().Add(-time.Minute),
	}
}

func serve(store adminplans.Store, user *auth.User, resolver auth.PermissionResolver, method, path, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Route("/api/v2/console", func(r chi.Router) { adminplans.New(store, resolver).Register(r) })
	req := httptest.NewRequest(method, "/api/v2/console"+path, strings.NewReader(body))
	ctx := audit.ContextWithReasonCode(req.Context(), adminaccess.ReasonMaintenance)
	if user != nil {
		ctx = auth.ContextWithAuthenticatedUser(ctx, *user, auth.AuthenticationSourceSession)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	return w
}

func codeOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct{ Code, Error string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error == "" {
		t.Fatalf("status %d, body %q: %v", w.Code, w.Body.String(), err)
	}
	return body.Code
}

var writes = map[string]string{"confirm": `{"digest":"d","typed_name":"Team Blue","reason":"why"}`, "apply": `{"digest":"d","typed_name":"Team Blue","reason":"why"}`, "discard": ``}

func TestOnlyABrowserSessionReachesAPlan(t *testing.T) {
	held := grants{adminaccess.LLMAlertsManage}
	for _, kind := range []auth.CredentialKind{
		auth.CredentialKindMCP, auth.CredentialKindRun, auth.CredentialKindToken, auth.CredentialKindNative, auth.CredentialKindSealed, "",
	} {
		user := person()
		user.CredentialKind = kind
		store := &fakeStore{}
		if w := serve(store, &user, held, http.MethodGet, "/plans/"+planID, ""); w.Code != http.StatusForbidden || codeOf(t, w) != "admin_mcp.plan_browser_only" {
			t.Errorf("%q reads: %d %s", kind, w.Code, w.Body)
		}
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			if w := serve(store, &user, held, method, "/plans/"+planID+"/slots/0", `{"secret":"x"}`); w.Code != http.StatusForbidden {
				t.Errorf("%q %s a slot: %d", kind, method, w.Code)
			}
		}
		for op, body := range writes {
			if w := serve(store, &user, held, http.MethodPost, "/plans/"+planID+"/"+op, body); w.Code != http.StatusForbidden {
				t.Errorf("%q %s: %d", kind, op, w.Code)
			}
		}
		if len(store.calls) != 0 {
			t.Errorf("%q reached the store: %v", kind, store.calls)
		}
	}
	store := &fakeStore{}
	if w := serve(store, nil, held, http.MethodGet, "/plans/"+planID, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("nobody: %d", w.Code)
	}
	unreferenced := person()
	unreferenced.BrowserSessionRef = 0
	if w := serve(store, &unreferenced, held, http.MethodGet, "/plans/"+planID, ""); w.Code != http.StatusForbidden {
		t.Errorf("a session with no reference: %d", w.Code)
	}
	user := person()
	if w := serve(store, &user, grants{}, http.MethodGet, "/plans/"+planID, ""); w.Code != http.StatusForbidden || codeOf(t, w) != "admin.permission_not_held" {
		t.Errorf("a person with no administration permission: %d", w.Code)
	}
	if len(store.calls) != 0 {
		t.Errorf("the store was reached: %v", store.calls)
	}
}

func TestOpeningAPlanOnlyShowsIt(t *testing.T) {
	user := person()
	people := 0
	store := &fakeStore{plan: plans.Plan{
		ID: planID, State: plans.StateReady, Level: plans.LevelCritical, ClientID: "agent", CredentialKind: "mcp",
		Digest: "d", Target: plans.Target{Name: "Team Blue", People: &people},
		Steps: []plans.StepInfo{{Kind: "k", Danger: adminaccess.DangerCritical}},
	}}
	w := serve(store, &user, grants{"x"}, http.MethodGet, "/plans/"+planID, "")
	if w.Code != http.StatusOK || len(store.calls) != 1 || store.calls[0] != "show" {
		t.Fatalf("status %d, calls %v", w.Code, store.calls)
	}
	if store.person.UserID != objectids.UserIDFromTestNumber(7) || store.person.Kind != auth.CredentialKindForm || store.person.BrowserSessionRef != 3 {
		t.Fatalf("the person is %+v", store.person)
	}
	if got := w.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("Cache-Control %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["decision"] != "apply" || body["people"] != float64(0) || body["projects"] != nil || body["digest"] != "d" {
		t.Fatalf("the body is %v", body)
	}
}

func TestTheDecisionFollowsTheLevelAndTheState(t *testing.T) {
	user := person()
	at := plans.Confirmation{Method: plans.ConfirmedOnPage, At: time.Now()}
	for name, c := range map[string]struct {
		plan plans.Plan
		want string
	}{
		"none":         {plans.Plan{State: plans.StateReady, Level: plans.LevelNone}, "none"},
		"access":       {plans.Plan{State: plans.StateReady, Level: plans.LevelAccess}, "confirm"},
		"dangerous":    {plans.Plan{State: plans.StateReady, Level: plans.LevelDangerous}, "confirm"},
		"confirmed":    {plans.Plan{State: plans.StateReady, Level: plans.LevelDangerous, Confirmation: &at}, "none"},
		"critical":     {plans.Plan{State: plans.StateReady, Level: plans.LevelCritical}, "apply"},
		"console only": {plans.Plan{State: plans.StateReady, Level: plans.LevelNone, ConsoleOnly: true}, "apply"},
		"slots":        {plans.Plan{State: plans.StatePendingSlots, Level: plans.LevelCritical}, "fill"},
		"ended":        {plans.Plan{State: plans.StateApplied, Level: plans.LevelCritical}, "none"},
	} {
		w := serve(&fakeStore{plan: c.plan}, &user, grants{"x"}, http.MethodGet, "/plans/"+planID, "")
		var body struct{ Decision string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if body.Decision != c.want {
			t.Errorf("%s: %q, want %q", name, body.Decision, c.want)
		}
	}
}

// The reason check of the router takes the text from the header too, so the
// decision does.
func TestTheReasonTextOfADecisionMayComeInTheHeader(t *testing.T) {
	user := person()
	store := &fakeStore{}
	r := chi.NewRouter()
	r.Route("/api/v2/console", func(r chi.Router) { adminplans.New(store, grants{"x"}).Register(r) })
	req := httptest.NewRequest(http.MethodPost, "/api/v2/console/plans/"+planID+"/confirm", strings.NewReader(`{"digest":"d","typed_name":"Team Blue"}`))
	req.Header.Set(adminaccess.ReasonHeader, "caf%C3%A9%20budget")
	ctx := audit.ContextWithReasonCode(req.Context(), adminaccess.ReasonOther)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(auth.ContextWithAuthenticatedUser(ctx, user, auth.AuthenticationSourceSession)))
	if want := (adminaccess.ReasonInput{Code: adminaccess.ReasonOther, Text: "café budget"}); w.Code != http.StatusOK || store.confirm.Reason != want {
		t.Fatalf("%d %s: %+v", w.Code, w.Body, store.confirm.Reason)
	}
}

func TestADecisionCarriesWhatThePersonSawTypedAndSaid(t *testing.T) {
	user := person()
	store := &fakeStore{}
	if w := serve(store, &user, grants{"x"}, http.MethodPost, "/plans/"+planID+"/confirm", writes["confirm"]); w.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", w.Code, w.Body)
	}
	want := adminaccess.ReasonInput{Code: adminaccess.ReasonMaintenance, Text: "why"}
	if in := store.confirm; in.Digest != "d" || in.TypedName != "Team Blue" || in.Reason != want || in.Method != plans.ConfirmedOnPage {
		t.Fatalf("confirm input %+v", in)
	}
	for name, authenticated := range map[string]time.Duration{"recent": time.Minute, "old": 48 * time.Hour} {
		user.BrowserSessionAuthenticatedAt = time.Now().Add(-authenticated)
		if w := serve(store, &user, grants{"x"}, http.MethodPost, "/plans/"+planID+"/apply", writes["apply"]); w.Code != http.StatusOK {
			t.Fatalf("apply: %d %s", w.Code, w.Body)
		}
		if in := store.apply; in.Digest != "d" || in.TypedName != "Team Blue" || in.Reason != want || in.SignedInRecently != (name == "recent") {
			t.Fatalf("%s: apply input %+v", name, in)
		}
	}
	calls := len(store.calls)
	for _, body := range []string{``, `[]`, `{"digest":"d","typed_name":"x","apply":true}`, `{"digest":"d"}{}`} {
		for _, op := range []string{"confirm", "apply"} {
			if w := serve(store, &user, grants{"x"}, http.MethodPost, "/plans/"+planID+"/"+op, body); w.Code != http.StatusBadRequest {
				t.Errorf("%s with %q: %d", op, body, w.Code)
			}
		}
	}
	if len(store.calls) != calls {
		t.Fatal("a body that cannot be read reached the store")
	}
}

func TestEveryRefusalHasItsStatusAndCode(t *testing.T) {
	user := person()
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{plans.ErrNotFound, 404, "admin_mcp.plan_not_found"},
		{plans.ErrStale, 409, "admin_mcp.plan_stale"},
		{plans.ErrTerminal, 409, "admin_mcp.plan_terminal"},
		{plans.ErrApplying, 409, "admin_mcp.plan_applying"},
		{plans.ErrNotReady, 409, "admin_mcp.plan_not_ready"},
		{plans.ErrChanged, 409, "admin_mcp.plan_changed"},
		{plans.ErrNotConfirmable, 409, "admin_mcp.plan_not_confirmable"},
		{plans.ErrNameMismatch, 422, "admin_mcp.plan_name_mismatch"},
		{plans.ErrWritesDisabled, 403, "admin_mcp.writes_disabled"},
		{&plans.RateError{RetryAfter: time.Minute}, 429, "admin_mcp.plan_rate_limited"},
		{&steprunner.Refused{Code: "admin_mcp.elevation_active", Message: "no", Status: 403}, 403, "admin_mcp.elevation_active"},
		{&steprunner.Refused{Code: adminaccess.CodeReauthenticationRequired, Message: "no", Status: 403}, 401, adminaccess.CodeReauthenticationRequired},
		{errors.New("password=hunter2"), 500, "admin_mcp.plan_page_unavailable"},
	} {
		w := serve(&fakeStore{err: c.err}, &user, grants{"x"}, http.MethodPost, "/plans/"+planID+"/apply", writes["apply"])
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.code) || strings.Contains(w.Body.String(), "hunter2") {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
		if c.status == 401 && w.Header().Get(apimw.HeaderReauthenticationMaxAge) == "" {
			t.Error("the sign-in refusal names no limit")
		}
		if c.status == 429 && w.Header().Get("Retry-After") != "60" {
			t.Errorf("Retry-After %q", w.Header().Get("Retry-After"))
		}
	}
	store := &fakeStore{}
	for _, id := range []string{"x", "pl_1", planID + "0"} {
		if w := serve(store, &user, grants{"x"}, http.MethodGet, "/plans/"+id, ""); w.Code != http.StatusNotFound || codeOf(t, w) != "admin_mcp.plan_not_found" {
			t.Errorf("id %q: %d", id, w.Code)
		}
	}
	if len(store.calls) != 0 {
		t.Error("a malformed id reached the store")
	}
	if w := serve(nil, &user, grants{"x"}, http.MethodGet, "/plans/"+planID, ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no store: %d", w.Code)
	}
}
