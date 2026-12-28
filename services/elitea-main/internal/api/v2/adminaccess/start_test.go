package adminaccess_test

// The start and the end of an elevation (ADR-0059 R2.2c, issue 2597), driven
// behind the gates the production router puts in front of them, with a fake
// ledger: the credential check, the recent sign-in, the provisional grants,
// and the mapping of the ledger's refusals.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// fakeStarts is the start and end ledger: it records what it was asked and
// answers what the test scripted.
type fakeStarts struct {
	starts []registry.ElevationStartRequest
	ends   []registry.ElevationEndRequest
	record registry.ElevationRecord
	err    error
}

func (f *fakeStarts) Start(_ context.Context, s registry.ElevationStartRequest) (registry.ElevationStarted, error) {
	f.starts = append(f.starts, s)
	if f.err != nil {
		return registry.ElevationStarted{}, f.err
	}
	record := f.record
	record.StartedAt, record.ExpiresAt = s.At, s.At.Add(time.Hour)
	return registry.ElevationStarted{Elevation: record, Notices: 2}, nil
}

func (f *fakeStarts) End(_ context.Context, e registry.ElevationEndRequest) (registry.ElevationRecord, error) {
	f.ends = append(f.ends, e)
	if f.err != nil {
		return registry.ElevationRecord{}, f.err
	}
	record := f.record
	record.EndedAt = e.At
	return record, nil
}

// startRouter mounts the routes as the production router does.
func startRouter(starts console.ElevationStartStore, provisional bool, now time.Time) http.Handler {
	return startRouterWith(&fakeElevations{}, starts, provisional, now)
}

func startRouterWith(ledger *fakeElevations, starts console.ElevationStartStore, provisional bool, now time.Time) http.Handler {
	d := requestDirectory()
	central := func(permissions ...string) func(http.Handler) http.Handler {
		return apimw.RequireCentralPermissions(d, auth.PermissionModeAdministration, permissions...)
	}
	r := chi.NewRouter()
	console.NewElevationsHandler(ledger, breakGlassSettings, d).
		WithClock(func() time.Time { return now }).
		WithStarts(starts, func() bool { return provisional }).
		Register(r, console.ElevationGates{
			Request: central(registry.AccessBreakglassRequest),
			Approve: central(registry.AccessBreakglassApprove),
			History: central(registry.AccessRolesView),
			End:     central(registry.AccessBreakglassRequest, registry.AccessBreakglassApprove),
		})
	return r
}

// signedIn is a browser session of the person, from an OIDC sign-in `age`
// before requestClock, as apimw.Auth puts it on the context.
func signedIn(id objectids.UserID, age time.Duration) auth.User {
	user := browser(id)
	user.BrowserSessionProvider = browsersession.ProviderOIDC
	user.BrowserSessionAuthenticationProven = true
	user.BrowserSessionAuthenticatedAt = requestClock.Add(-age)
	return user
}

func callAs(t *testing.T, h http.Handler, user auth.User, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req = req.WithContext(auth.ContextWithAuthenticatedUser(req.Context(), user, auth.AuthenticationSourceSession))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func startPath(id uuid.UUID) string { return "/access/elevations/" + id.String() + "/start" }
func endPath(id uuid.UUID) string   { return "/access/elevations/" + id.String() + "/end" }

func approvedRequest(id uuid.UUID) registry.ElevationRecord {
	return registry.ElevationRecord{ID: id, UserID: requester, RequesterUserID: requester, ApproverUserID: approver,
		BrowserSessionRef: sessionRefOf(requester), Path: registry.ElevationPathApproved, Level: registry.ElevationLevelAdmin,
		ReasonCode: registry.ElevationReasonIncident, Reason: "the provider is down", Decision: registry.ElevationDecisionApproved,
		RequestedAt: requestClock.Add(-10 * time.Minute), DecidedAt: requestClock.Add(-5 * time.Minute), Duration: time.Hour}
}

// A start from a session whose sign-in is older than the window answers 401
// reauthentication_required with what the client needs to start the
// re-authentication; a recent one starts, bound to the caller's session.
func TestAStartNeedsARecentSignIn(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	store := &fakeStarts{record: approvedRequest(id)}
	h := startRouter(store, true, requestClock)

	rec := callAs(t, h, signedIn(requester, 16*time.Minute), http.MethodPost, startPath(id))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"code":"`+apimw.CodeReauthenticationRequired+`"`) {
		t.Fatalf("an old sign-in: %d %s, want 401 %s", rec.Code, rec.Body, apimw.CodeReauthenticationRequired)
	}
	if got := rec.Header().Get(apimw.HeaderReauthenticationMaxAge); got != strconv.Itoa(15*60) {
		t.Fatalf("max age header %q, want the 15-minute window", got)
	}
	if got := rec.Header().Get(apimw.HeaderReauthenticationMethod); got != browsersession.ProviderOIDC {
		t.Fatalf("method header %q, want oidc", got)
	}
	// An unproven authentication time is not recent either.
	unproven := signedIn(requester, time.Minute)
	unproven.BrowserSessionAuthenticationProven = false
	if rec := callAs(t, h, unproven, http.MethodPost, startPath(id)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unproven sign-in: %d, want 401", rec.Code)
	}
	if len(store.starts) != 0 {
		t.Fatal("a refused start reached the ledger")
	}

	rec = callAs(t, h, signedIn(requester, 2*time.Minute), http.MethodPost, startPath(id))
	if rec.Code != http.StatusOK {
		t.Fatalf("a recent sign-in: %d %s", rec.Code, rec.Body)
	}
	if len(store.starts) != 1 || store.starts[0].BrowserSessionRef != sessionRefOf(requester) || store.starts[0].UserID != requester ||
		store.starts[0].ID != id || store.starts[0].RequestLifetime != 30*time.Minute || !store.starts[0].At.Equal(requestClock) {
		t.Fatalf("the ledger was asked %+v", store.starts)
	}
}

// The ledger's refusals of a start reach the caller with their status and
// code: another session of the same person 403, a stale approval 410.
func TestTheLedgersRefusalsOfAStart(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{registry.ErrElevationOtherSession, http.StatusForbidden, console.CodeElevationOtherSession},
		{registry.ErrElevationApprovalExpired, http.StatusGone, console.CodeElevationApprovalExpired},
		{registry.ErrElevationNotApproved, http.StatusConflict, console.CodeElevationNotApproved},
		{registry.ErrElevationAlreadyStarted, http.StatusConflict, console.CodeElevationAlreadyStarted},
		{registry.ErrSessionAlreadyElevated, http.StatusConflict, console.CodeElevationSessionElevated},
		{registry.ErrElevationNotFound, http.StatusNotFound, console.CodeElevationNotFound},
		{registry.ErrElevationRequester, http.StatusForbidden, console.CodeElevationRequesterNotEligible},
		{registry.ErrElevationSession, http.StatusForbidden, console.CodeElevationCredentialRefused},
	} {
		h := startRouter(&fakeStarts{err: c.err}, true, requestClock)
		rec := callAs(t, h, signedIn(requester, time.Minute), http.MethodPost, startPath(id))
		if rec.Code != c.status || refusalCode(t, rec) != c.code {
			t.Errorf("%v: %d %s, want %d %s", c.err, rec.Code, rec.Body, c.status, c.code)
		}
	}
	// An internal failure is a 500 without its cause.
	h := startRouter(&fakeStarts{err: errors.New("pgx: secret detail")}, true, requestClock)
	rec := callAs(t, h, signedIn(requester, time.Minute), http.MethodPost, startPath(id))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret detail") {
		t.Fatalf("an internal failure: %d %s", rec.Code, rec.Body)
	}
}

// Without the provisional grants, nothing starts.
func TestNoStartWithoutTheProvisionalGrants(t *testing.T) {
	t.Parallel()
	store := &fakeStarts{record: approvedRequest(uuid.New())}
	h := startRouter(store, false, requestClock)
	if rec := callAs(t, h, signedIn(requester, time.Minute), http.MethodPost, startPath(store.record.ID)); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s, want 503", rec.Code, rec.Body)
	}
	if len(store.starts) != 0 {
		t.Fatal("the start reached the ledger")
	}
}

// A personal access token of an approver, a native session, a run token and
// a sealed session answer 403 on the start and the end.
func TestOnlyABrowserSessionStartsOrEnds(t *testing.T) {
	t.Parallel()
	store := &fakeStarts{record: approvedRequest(uuid.New())}
	h := startRouter(store, true, requestClock)
	id := uuid.New()
	for name, user := range map[string]auth.User{
		"approver token": {ID: objectids.TokenIDFromTestNumber(2).String(), UserID: objectids.UserIDFromTestNumber(2).String(), TokenID: objectids.TokenIDFromTestNumber(77).String(), CredentialKind: auth.CredentialKindToken},
		"native":         {ID: objectids.TokenIDFromTestNumber(2).String(), UserID: objectids.UserIDFromTestNumber(2).String(), CredentialKind: auth.CredentialKindNative},
		"run":            {ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindRun},
		"sealed":         {ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindSealed, BrowserSessionRef: 9},
	} {
		for _, path := range []string{startPath(id), endPath(id)} {
			if name == "sealed" && path == endPath(id) {
				// A sealed session ends its own elevation:
				// TestASealedSessionEndsItsOwnElevationOnly.
				continue
			}
			rec := callAs(t, h, user, http.MethodPost, path)
			if rec.Code != http.StatusForbidden || refusalCode(t, rec) != console.CodeElevationCredentialRefused {
				t.Errorf("%s %s: %d %s, want 403 %s", name, path, rec.Code, rec.Body, console.CodeElevationCredentialRefused)
			}
		}
	}
	if len(store.starts)+len(store.ends) != 0 {
		t.Fatal("a refused credential reached the ledger")
	}
}

// The holder ends the own elevation and an approver another person's (200);
// anyone else gets 403: the bystander at the gate, a requester who is not
// the holder in the ledger.
func TestTheHolderOrAnApproverEndsAnElevation(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	active := approvedRequest(id)
	active.StartedAt, active.ExpiresAt = requestClock.Add(-time.Minute), requestClock.Add(time.Hour)
	for _, caller := range []objectids.UserID{requester, approver} {
		store := &fakeStarts{record: active}
		rec := callAs(t, startRouter(store, true, requestClock), browser(caller), http.MethodPost, endPath(id))
		if rec.Code != http.StatusOK {
			t.Fatalf("end by %s: %d %s", caller, rec.Code, rec.Body)
		}
		if len(store.ends) != 1 || store.ends[0].ActorUserID != caller || store.ends[0].ActorSessionRef != sessionRefOf(caller) {
			t.Fatalf("the ledger was asked %+v", store.ends)
		}
	}
	store := &fakeStarts{record: active}
	if rec := callAs(t, startRouter(store, true, requestClock), browser(bystander), http.MethodPost, endPath(id)); rec.Code != http.StatusForbidden {
		t.Fatalf("a bystander: %d, want 403 at the gate", rec.Code)
	}
	if len(store.ends) != 0 {
		t.Fatal("the gate let a bystander reach the ledger")
	}
	store = &fakeStarts{err: registry.ErrElevationEndForbidden}
	rec := callAs(t, startRouter(store, true, requestClock), browser(requester), http.MethodPost, endPath(id))
	if rec.Code != http.StatusForbidden || refusalCode(t, rec) != console.CodeElevationEndForbidden {
		t.Fatalf("another requester: %d %s, want 403 %s", rec.Code, rec.Body, console.CodeElevationEndForbidden)
	}
	store = &fakeStarts{err: registry.ErrElevationNotActive}
	rec = callAs(t, startRouter(store, true, requestClock), browser(requester), http.MethodPost, endPath(id))
	if rec.Code != http.StatusConflict || refusalCode(t, rec) != console.CodeElevationNotActive {
		t.Fatalf("an elevation that is not active: %d %s", rec.Code, rec.Body)
	}
}

// The end answers the reason text by the History rule: the holder, the
// requester and the approver of the request, and a holder of
// access.breakglass.review read it; another approver who ends it does not.
func TestTheEndShowsTheReasonByTheHistoryRule(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	active := approvedRequest(id)
	active.Ticket = "INC-7"
	active.StartedAt, active.ExpiresAt = requestClock.Add(-time.Minute), requestClock.Add(time.Hour)
	for _, c := range []struct {
		name      string
		caller    objectids.UserID
		reviewers map[objectids.UserID]bool
		want      bool
	}{
		{"the holder", requester, nil, true},
		{"the approver of the request", approver, nil, true},
		{"another approver", superAdmin, nil, false},
		{"another approver who reviews", superAdmin, map[objectids.UserID]bool{superAdmin: true}, true},
	} {
		rec := callAs(t, startRouterWith(&fakeElevations{reviewers: c.reviewers}, &fakeStarts{record: active}, true, requestClock),
			browser(c.caller), http.MethodPost, endPath(id))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		var body struct {
			Reason *string `json:"reason"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if got := body.Reason != nil; got != c.want {
			t.Errorf("%s: reason shown %v, want %v", c.name, got, c.want)
		}
	}
}

// sealedHolder is the sealed session of the person requester, bound to the
// session reference sessionRefOf(requester), as apimw.Auth puts it on the
// context.
func sealedHolder() auth.User {
	user := browser(requester)
	user.CredentialKind = auth.CredentialKindSealed
	user.BrowserSessionProvider = browsersession.ProviderSealed
	return user
}

func sealedElevation(id uuid.UUID) registry.ElevationRecord {
	active := approvedRequest(id)
	active.Path = registry.ElevationPathSealed
	active.StartedAt, active.ExpiresAt = requestClock.Add(-time.Minute), requestClock.Add(time.Hour)
	return active
}

// A sealed session ends the elevation it runs on: the ledger is asked as the
// session's own (SealedSessionRef), no role gate stands in the way, and the
// answer clears the sealed cookie, so the person is signed out. A refusal of
// the ledger (another elevation) clears nothing.
func TestASealedSessionEndsItsOwnElevationOnly(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	store := &fakeStarts{record: sealedElevation(id)}
	rec := callAs(t, startRouter(store, true, requestClock), sealedHolder(), http.MethodPost, endPath(id))
	if rec.Code != http.StatusOK {
		t.Fatalf("the sealed session ending its elevation: %d %s", rec.Code, rec.Body)
	}
	if len(store.ends) != 1 || store.ends[0].SealedSessionRef != sessionRefOf(requester) ||
		store.ends[0].ActorUserID != requester || store.ends[0].ID != id {
		t.Fatalf("the ledger was asked %+v", store.ends)
	}
	cleared := false
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == browsersession.SealedCookieName && cookie.Value == "" && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Errorf("the sealed cookie was not cleared: %v", rec.Result().Cookies())
	}

	// The ledger refuses an elevation of another session: 403, and the
	// session keeps its cookie (it was not ended).
	store = &fakeStarts{err: registry.ErrElevationEndForbidden}
	rec = callAs(t, startRouter(store, true, requestClock), sealedHolder(), http.MethodPost, endPath(uuid.New()))
	if rec.Code != http.StatusForbidden || refusalCode(t, rec) != console.CodeElevationEndForbidden {
		t.Fatalf("another elevation: %d %s, want 403 %s", rec.Code, rec.Body, console.CodeElevationEndForbidden)
	}
	if len(store.ends) != 1 || store.ends[0].SealedSessionRef == 0 {
		t.Fatalf("the refused end did not reach the ledger as a sealed session's: %+v", store.ends)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Errorf("a refused end wrote cookies %v", cookies)
	}

	// An ordinary session's end never carries the sealed binding.
	store = &fakeStarts{record: sealedElevation(id)}
	callAs(t, startRouter(store, true, requestClock), browser(requester), http.MethodPost, endPath(id))
	if len(store.ends) != 1 || store.ends[0].SealedSessionRef != 0 {
		t.Fatalf("an ordinary session's end: %+v", store.ends)
	}
}

// Every other elevation route still refuses a sealed session before any
// permission is read or the ledger is touched.
func TestASealedSessionStillCallsNoOtherElevationRoute(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	store := &fakeStarts{record: sealedElevation(id)}
	h := startRouter(store, true, requestClock)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, startPath(id)},
		{http.MethodPost, "/access/elevations"},
		{http.MethodGet, "/access/elevations"},
		{http.MethodGet, "/access/elevations/mine"},
		{http.MethodGet, "/access/elevations/pending"},
		{http.MethodPost, "/access/elevations/" + id.String() + "/approve"},
		{http.MethodPost, "/access/elevations/" + id.String() + "/deny"},
	} {
		rec := callAs(t, h, sealedHolder(), route.method, route.path)
		if rec.Code != http.StatusForbidden || refusalCode(t, rec) != console.CodeElevationCredentialRefused {
			t.Errorf("%s %s: %d %s, want 403 %s", route.method, route.path, rec.Code, rec.Body, console.CodeElevationCredentialRefused)
		}
	}
	if len(store.starts)+len(store.ends) != 0 {
		t.Fatal("a refused sealed request reached the ledger")
	}
}

// The cross-site write check applies to the sealed end: a cookie-
// authenticated write from another site is refused before the ledger.
func TestTheSealedEndIsRefusedFromAnotherSite(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	store := &fakeStarts{record: sealedElevation(id)}
	h := startRouter(store, true, requestClock)
	for site, want := range map[string]int{"cross-site": http.StatusForbidden, "same-site": http.StatusForbidden, "same-origin": http.StatusOK} {
		req := httptest.NewRequest(http.MethodPost, endPath(id), nil)
		req.Header.Set("Sec-Fetch-Site", site)
		req = req.WithContext(auth.ContextWithAuthenticatedUser(req.Context(), sealedHolder(), auth.AuthenticationSourceSession))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Sec-Fetch-Site %s: %d %s, want %d", site, rec.Code, rec.Body, want)
		}
	}
	if len(store.ends) != 1 {
		t.Fatalf("the ledger was asked %d times, want only the same-origin end", len(store.ends))
	}
}
