package adminplans_test

// The routes of the approval page of a critical plan: opening the page approves
// nothing, only a browser session reaches them, the sign-in is asked from the
// plane the session came in by and bound to this plan, and each refusal of the
// sign-in has its code.

import (
	"context"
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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminplans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
)

// fakeApprovals runs the closures the page hands over, as the plan store does.
type fakeApprovals struct {
	calls []string
	start plans.StartApprovalInput
	flow  plans.Flow
	err   error
	at    time.Time
}

func (f *fakeApprovals) StartApproval(ctx context.Context, in plans.StartApprovalInput) (plans.Flow, error) {
	f.calls, f.start = append(f.calls, "start"), in
	if f.err != nil {
		return plans.Flow{}, f.err
	}
	return in.Begin(ctx, plans.Plan{ID: in.PlanID})
}

func (f *fakeApprovals) CompleteApproval(ctx context.Context, in plans.CompleteApprovalInput) (plans.Plan, error) {
	f.calls = append(f.calls, "complete")
	if f.err != nil {
		return plans.Plan{}, f.err
	}
	if _, err := in.Authenticated(ctx); err != nil {
		return plans.Plan{}, err
	}
	return plans.Plan{ID: in.PlanID, State: plans.StateReady}, nil
}

type fakeFresh struct {
	begins   []freshauth.BeginInput
	consumed []freshauth.ConsumeInput
	notOffer map[freshauth.Method]bool
	err      error
	consume  error
}

func (f *fakeFresh) Begin(_ context.Context, in freshauth.BeginInput) (freshauth.Flow, error) {
	f.begins = append(f.begins, in)
	if f.notOffer[in.Method] {
		return freshauth.Flow{}, freshauth.ErrNotOffered
	}
	if f.err != nil {
		return freshauth.Flow{}, f.err
	}
	id := objectids.New[objectids.ObjectID]()
	return freshauth.Flow{ID: id, Method: in.Method, ExpiresAt: time.Now().Add(time.Minute), URL: "/auth/" + string(in.Method) + "/fresh?flow=" + id.String()}, nil
}

func (f *fakeFresh) Consume(_ context.Context, in freshauth.ConsumeInput) (freshauth.Result, error) {
	f.consumed = append(f.consumed, in)
	return freshauth.Result{ID: in.ID, UserID: in.UserID, AuthenticatedAt: time.Now()}, f.consume
}

type approvalRig struct {
	store    *fakeStore
	approval *fakeApprovals
	fresh    *fakeFresh
	sessions []string
}

func newApprovalRig() *approvalRig {
	return &approvalRig{store: &fakeStore{}, approval: &fakeApprovals{}, fresh: &fakeFresh{notOffer: map[freshauth.Method]bool{}},
		sessions: []string{freshauth.SessionDigest("cookie")}}
}

func (a *approvalRig) serve(user *auth.User, method, path, body string, wired bool) *httptest.ResponseRecorder {
	handler := adminplans.New(a.store, grants{adminaccess.LLMAlertsManage})
	if wired {
		handler.WithApproval(adminplans.Approval{
			Store: a.approval, Fresh: a.fresh, Sessions: func(*http.Request) []string { return a.sessions },
		})
	}
	r := chi.NewRouter()
	r.Route("/api/v2/admin", func(r chi.Router) { handler.Register(r) })
	req := httptest.NewRequest(method, "/api/v2/admin"+path, strings.NewReader(body))
	ctx := audit.ContextWithReasonCode(req.Context(), adminaccess.ReasonMaintenance)
	if user != nil {
		ctx = auth.ContextWithAuthenticatedUser(ctx, *user, auth.AuthenticationSourceSession)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	return w
}

const (
	startBody    = `{"digest":"d","typed_name":"Team Blue","reason":"why"}`
	approvalPath = "/plans/" + planID + "/approval"
)

func TestOpeningTheApprovalPageApprovesNothing(t *testing.T) {
	r := newApprovalRig()
	user := person()
	r.store.plan = plans.Plan{
		ID: planID, State: plans.StateReady, Level: plans.LevelCritical,
		Approval: &plans.ApprovalState{Available: true, Status: plans.ApprovalNone, ClientName: "Coding agent"},
	}
	for range 3 {
		w := r.serve(&user, http.MethodGet, "/plans/"+planID, "", true)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"client_name":"Coding agent"`) || !strings.Contains(w.Body.String(), `"available":true`) {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if len(r.approval.calls) != 0 || len(r.fresh.begins) != 0 || len(r.fresh.consumed) != 0 {
		t.Fatalf("reading approved or started something: %v %v %v", r.approval.calls, r.fresh.begins, r.fresh.consumed)
	}
	// The address the browser returns to is the same GET, with the flow in its query.
	if w := r.serve(&user, http.MethodGet, "/plans/"+planID+"?fresh_flow="+objectids.New[objectids.ObjectID]().String(), "", true); w.Code != http.StatusOK ||
		len(r.approval.calls) != 0 || len(r.fresh.consumed) != 0 {
		t.Fatalf("the return address approved: %d %v", w.Code, r.approval.calls)
	}
}

func TestOnlyABrowserSessionAsksForOrCompletesAnApproval(t *testing.T) {
	for _, kind := range []auth.CredentialKind{auth.CredentialKindMCP, auth.CredentialKindRun, auth.CredentialKindToken, auth.CredentialKindNative, ""} {
		r := newApprovalRig()
		user := person()
		user.CredentialKind = kind
		for _, path := range []string{approvalPath, approvalPath + "/complete"} {
			if w := r.serve(&user, http.MethodPost, path, startBody, true); w.Code != http.StatusForbidden {
				t.Errorf("%q %s: %d", kind, path, w.Code)
			}
		}
		if len(r.approval.calls) != 0 || len(r.fresh.begins) != 0 {
			t.Errorf("%q reached the approval", kind)
		}
	}
	r := newApprovalRig()
	if w := r.serve(nil, http.MethodPost, approvalPath, startBody, true); w.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d", w.Code)
	}
}

func TestTheApprovalRoutesAnswer503WithoutTheSignIn(t *testing.T) {
	r := newApprovalRig()
	user := person()
	for _, path := range []string{approvalPath, approvalPath + "/complete"} {
		w := r.serve(&user, http.MethodPost, path, startBody, false)
		if w.Code != http.StatusServiceUnavailable || codeOf(t, w) != "admin_mcp.plan_page_unavailable" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestTheSignInIsBoundToThePlanAndAskedFromThePlaneOfTheSession(t *testing.T) {
	r := newApprovalRig()
	user := person()
	user.CredentialKind = auth.CredentialKindSession
	// A session of a plane that is not known: OpenID Connect first, SAML when it is not offered.
	user.BrowserSessionProvider = ""
	r.fresh.notOffer[freshauth.MethodOIDC] = true
	w := r.serve(&user, http.MethodPost, approvalPath, startBody, true)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/auth/saml/fresh?flow=") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(r.fresh.begins) != 2 || r.fresh.begins[0].Method != freshauth.MethodOIDC || r.fresh.begins[1].Method != freshauth.MethodSAML {
		t.Fatalf("methods: %+v", r.fresh.begins)
	}
	begun := r.fresh.begins[1]
	if begun.UserID.String() != user.ID || begun.RequestID != "plan_approval:"+planID || begun.ReturnTo != adminplans.ConsolePath(planID) ||
		begun.SessionDigest != r.sessions[0] {
		t.Fatalf("begin: %+v", begun)
	}
	if r.approval.start.Digest != "d" || r.approval.start.TypedName != "Team Blue" || r.approval.start.Reason.Text != "why" ||
		r.approval.start.SessionDigest != r.sessions[0] {
		t.Fatalf("start: %+v", r.approval.start)
	}
	// A Form session asks the Form plane, and no other.
	r = newApprovalRig()
	form := person()
	if w := r.serve(&form, http.MethodPost, approvalPath, startBody, true); w.Code != http.StatusOK ||
		len(r.fresh.begins) != 1 || r.fresh.begins[0].Method != freshauth.MethodForm {
		t.Fatalf("form: %d %+v", w.Code, r.fresh.begins)
	}
	// No single session cookie, or two: nothing is begun.
	for _, presented := range [][]string{nil, {freshauth.SessionDigest("a"), freshauth.SessionDigest("b")}} {
		r = newApprovalRig()
		r.sessions = presented
		if w := r.serve(&form, http.MethodPost, approvalPath, startBody, true); w.Code != http.StatusForbidden ||
			codeOf(t, w) != "admin_mcp.plan_approval_sign_in_refused" || len(r.fresh.begins) != 0 {
			t.Fatalf("%d sessions: %d %s", len(presented), w.Code, w.Body)
		}
	}
}

func TestEachRefusalOfTheSignInHasItsCode(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"form refused":     {freshauth.ErrFormRefused, http.StatusForbidden, "admin_mcp.plan_approval_sign_in_refused"},
		"not offered":      {freshauth.ErrNotOffered, http.StatusForbidden, "admin_mcp.plan_approval_sign_in_refused"},
		"another person":   {freshauth.ErrWrongPerson, http.StatusNotFound, "admin_mcp.plan_approval_other_person"},
		"refused other":    {&freshauth.RefusedError{Reason: freshauth.RefusedOtherPerson}, http.StatusNotFound, "admin_mcp.plan_approval_other_person"},
		"instant too old":  {&freshauth.RefusedError{Reason: freshauth.RefusedNotRecent}, http.StatusForbidden, "admin_mcp.plan_approval_sign_in_refused"},
		"already consumed": {freshauth.ErrConsumed, http.StatusForbidden, "admin_mcp.plan_approval_sign_in_refused"},
		"not completed":    {freshauth.ErrNotCompleted, http.StatusForbidden, "admin_mcp.plan_approval_sign_in_refused"},
		"other session":    {freshauth.ErrWrongSession, http.StatusForbidden, "admin_mcp.plan_approval_sign_in_refused"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApprovalRig()
			user := person()
			r.fresh.consume = tc.err
			flow := objectids.New[objectids.ObjectID]().String()
			w := r.serve(&user, http.MethodPost, approvalPath+"/complete", `{"flow":"`+flow+`"}`, true)
			if w.Code != tc.status || codeOf(t, w) != tc.code {
				t.Fatalf("complete: %d %s", w.Code, w.Body)
			}
			r = newApprovalRig()
			r.fresh.err = tc.err
			if tc.err == freshauth.ErrFormRefused || tc.err == freshauth.ErrNotOffered {
				w = r.serve(&user, http.MethodPost, approvalPath, startBody, true)
				if w.Code != tc.status || codeOf(t, w) != tc.code {
					t.Fatalf("start: %d %s", w.Code, w.Body)
				}
			}
		})
	}
	// A failure of the store is the page's own failure, never a sign-in refusal.
	r := newApprovalRig()
	user := person()
	r.fresh.consume = errors.New("database down")
	w := r.serve(&user, http.MethodPost, approvalPath+"/complete", `{"flow":"`+objectids.New[objectids.ObjectID]().String()+`"}`, true)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("a store failure: %d %s", w.Code, w.Body)
	}
}

func TestTheCompletionNamesTheFlowAndTheSession(t *testing.T) {
	r := newApprovalRig()
	user := person()
	flow := objectids.New[objectids.ObjectID]()
	w := r.serve(&user, http.MethodPost, approvalPath+"/complete", `{"flow":"`+flow.String()+`"}`, true)
	if w.Code != http.StatusOK || len(r.fresh.consumed) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := r.fresh.consumed[0]
	if got.ID != flow || got.UserID.String() != user.ID || got.RequestID != "plan_approval:"+planID || got.SessionDigest != r.sessions[0] {
		t.Fatalf("consume: %+v", got)
	}
	for _, body := range []string{``, `{}`, `{"flow":"nope"}`, `{"flow":"` + flow.String() + `","x":1}`} {
		r = newApprovalRig()
		if w := r.serve(&user, http.MethodPost, approvalPath+"/complete", body, true); w.Code != http.StatusBadRequest || len(r.fresh.consumed) != 0 {
			t.Errorf("%q: %d", body, w.Code)
		}
	}
}

// Both single sign-on planes are on: the person signs in again by the plane the
// session came in by, so a SAML person is never sent to OpenID Connect.
func TestTheSignInIsTheOneTheBrowserSessionCameInBy(t *testing.T) {
	for _, tc := range []struct {
		provider string
		want     freshauth.Method
	}{
		{browsersession.ProviderSAML, freshauth.MethodSAML},
		{browsersession.ProviderOIDC, freshauth.MethodOIDC},
	} {
		r := newApprovalRig()
		user := person()
		user.CredentialKind = auth.CredentialKindSession
		user.BrowserSessionProvider = tc.provider
		w := r.serve(&user, http.MethodPost, approvalPath, startBody, true)
		if w.Code != http.StatusOK || len(r.fresh.begins) != 1 || r.fresh.begins[0].Method != tc.want {
			t.Errorf("%s: %d %+v", tc.provider, w.Code, r.fresh.begins)
		}
	}
	// The plane of the session is not offered any more: the person is refused, not
	// sent to the other plane.
	r := newApprovalRig()
	user := person()
	user.CredentialKind = auth.CredentialKindSession
	user.BrowserSessionProvider = browsersession.ProviderSAML
	r.fresh.notOffer[freshauth.MethodSAML] = true
	if w := r.serve(&user, http.MethodPost, approvalPath, startBody, true); w.Code == http.StatusOK ||
		len(r.fresh.begins) != 1 || r.fresh.begins[0].Method != freshauth.MethodSAML {
		t.Errorf("a SAML session was sent elsewhere: %d %+v", w.Code, r.fresh.begins)
	}
}
