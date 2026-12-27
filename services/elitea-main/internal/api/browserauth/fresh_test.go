package browserauth

// The Form password prompt of the fresh sign-in primitive (ADR-0064 §4, issue
// 3835): the same limiter and failure counting as the sign-in, the person of
// the flow and no other, a bounded number of entries per flow, the session that
// began the flow, refused while break_glass.refuse_form_admin applies, and no
// cookie at all.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth/freshauthtest"
)

var formFreshPerson = objectids.UserIDFromTestNumber(7)

type freshUsersStub struct {
	logins map[objectids.UserID]string
}

func (stub freshUsersStub) FormLogin(_ context.Context, user objectids.UserID) (string, error) {
	if login, ok := stub.logins[user]; ok {
		return login, nil
	}
	return "", ErrNoAccount
}

// formFreshSession is the session cookie of browser n: its value is the one
// freshauthtest.Session(n) is the digest of.
func formFreshSession(n int) *http.Cookie {
	return &http.Cookie{Name: "centry_auth_session", Value: fmt.Sprintf("session-cookie-%d", n)}
}

type freshFormRig struct {
	handler *Handler
	deps    *testDependencies
	service *freshauth.Service
	refused bool
	// session is the browser that makes the requests: 0 none.
	session int
}

func newFreshFormRig(t *testing.T) *freshFormRig {
	t.Helper()
	handler, deps := newTestHandler(t)
	form, err := browserapp.NewFormProvider([]byte(`{"users":[
{"login":"alice","password":"correct horse battery","email":"alice@example.test"},
{"login":"bob","password":"another long password","email":"bob@example.test"}]}`))
	require.NoError(t, err)
	handler.form = form
	rig := &freshFormRig{handler: handler, deps: deps, session: 1}
	rig.service, err = freshauth.New(freshauthtest.NewMemory(),
		freshauth.WithOffered(func(context.Context, freshauth.Method) bool { return true }),
		freshauth.WithFormRefusal(func(context.Context) (bool, error) { return rig.refused, nil }))
	require.NoError(t, err)
	handler.WithFreshSignIn(rig.service, freshUsersStub{logins: map[objectids.UserID]string{
		formFreshPerson: "alice", objectids.UserIDFromTestNumber(8): "bob"}})
	return rig
}

func (rig *freshFormRig) begin(t *testing.T) freshauth.Flow {
	t.Helper()
	flow, err := rig.service.Begin(context.Background(), freshauth.BeginInput{
		UserID: formFreshPerson, SessionDigest: freshauthtest.Session(1), RequestID: "plan-1",
		Method: freshauth.MethodForm, ReturnTo: "/approve?plan=1",
	})
	require.NoError(t, err)
	return flow
}

func (rig *freshFormRig) post(flow freshauth.Flow, login, password string) *httptest.ResponseRecorder {
	form := url.Values{"flow": {flow.ID.String()}, "password": {password}}
	if login != "" {
		form.Set("login", login)
	}
	request := httptest.NewRequest(http.MethodPost, "/form/fresh", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return rig.serve(request)
}

func (rig *freshFormRig) serve(request *http.Request) *httptest.ResponseRecorder {
	if rig.session > 0 {
		request.AddCookie(formFreshSession(rig.session))
	}
	recorder := httptest.NewRecorder()
	rig.handler.Routes().ServeHTTP(recorder, request)
	return recorder
}

func (rig *freshFormRig) get(flow freshauth.Flow) *httptest.ResponseRecorder {
	return rig.serve(httptest.NewRequest(http.MethodGet, "/form/fresh?flow="+flow.ID.String(), nil))
}

func (rig *freshFormRig) consume(flow freshauth.Flow) (freshauth.Result, error) {
	return rig.service.Consume(context.Background(), freshauth.ConsumeInput{ID: flow.ID, UserID: formFreshPerson, RequestID: "plan-1",
		SessionDigest: freshauthtest.Session(1)})
}

func TestTheFormFreshPromptShowsWhosePasswordItAsksAndSetsNoCookie(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	recorder := rig.get(flow)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `type="password"`)
	require.Contains(t, recorder.Body.String(), "<strong>alice</strong>")
	require.NotContains(t, recorder.Body.String(), `name="login"`, "no login is asked")
	require.Contains(t, recorder.Body.String(), flow.ID.String())
	require.Empty(t, recorder.Result().Cookies())
}

func TestAFormFreshSignInWithTheRightPasswordCompletesWithoutASessionOrCookie(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	recorder := rig.post(flow, "alice", "correct horse battery")
	require.Equal(t, http.StatusFound, recorder.Code, recorder.Body.String())
	require.Equal(t, freshauth.ReturnURL("/approve?plan=1", flow.ID), recorder.Header().Get("Location"))
	require.Empty(t, recorder.Result().Cookies(), "no session cookie, no cookie at all")
	for _, event := range *rig.deps.events {
		require.NotEqual(t, "complete", event, "the sign-in's own session flow is not used")
	}
	require.Equal(t, 1, rig.deps.admitter.calls, "the password is counted by the sign-in's limiter")
	require.Equal(t, BrowserAttemptFormCredential, rig.deps.admitter.attempt.Stage)
	require.NotZero(t, rig.deps.admitter.attempt.LoginDigest)
	result, err := rig.consume(flow)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now(), result.AuthenticatedAt, time.Minute)
}

func TestAFormFreshSignInWithAWrongPasswordIsCountedAndKeepsTheFlowOpen(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	recorder := rig.post(flow, "alice", "wrong")
	require.Equal(t, http.StatusFound, recorder.Code)
	require.Contains(t, recorder.Header().Get("Location"), "/auth/form/fresh?")
	require.Contains(t, recorder.Header().Get("Location"), "error=true")
	require.Equal(t, 1, rig.deps.admitter.calls, "a wrong password is counted")
	require.Empty(t, recorder.Result().Cookies())
	_, err := rig.consume(flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted)
	require.Equal(t, http.StatusFound, rig.post(flow, "alice", "correct horse battery").Code)
	_, err = rig.consume(flow)
	require.NoError(t, err)
}

func TestAFormFreshSignInIsThrottledBeforeThePasswordIsChecked(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	rig.deps.admitter.err = ErrAttemptLimited
	rig.deps.admitter.retryAfter = time.Minute
	recorder := rig.post(flow, "alice", "correct horse battery")
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	_, err := rig.consume(flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted, "a throttled attempt checks nothing")
}

func TestAFormFreshSignInIgnoresTheLoginOfTheAnswerAndTestsOnlyTheFlowsPerson(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	// Another account's own password, with its own login: not that account's
	// password to test. It is checked against the flow's person and fails.
	wrong := rig.post(flow, "bob", "another long password")
	require.Equal(t, http.StatusFound, wrong.Code)
	require.Contains(t, wrong.Header().Get("Location"), "error=true")
	_, err := rig.consume(flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted)
	require.Equal(t, sha256.Sum256([]byte("alice")), rig.deps.admitter.attempt.LoginDigest,
		"the limiter counts the flow's person, never the login typed")

	// The flow's person's own password, with any login in the answer: taken.
	right := rig.post(flow, "bob", "correct horse battery")
	require.Equal(t, freshauth.ReturnURL("/approve?plan=1", flow.ID), right.Header().Get("Location"))
	result, err := rig.consume(flow)
	require.NoError(t, err)
	require.Equal(t, formFreshPerson, result.UserID)
}

func TestAFormFreshFlowIsServedOnlyToTheSessionThatBeganIt(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	for _, session := range []int{2, 0} {
		rig.session = session
		get := rig.get(flow)
		require.Equal(t, http.StatusForbidden, get.Code, "session %d: the prompt", session)
		require.NotContains(t, get.Body.String(), `type="password"`)
		post := rig.post(flow, "alice", "correct horse battery")
		require.Equal(t, http.StatusForbidden, post.Code, "session %d: the answer", session)
	}
	require.Equal(t, 0, rig.deps.admitter.calls, "the password is not looked at")
	_, err := rig.consume(flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted, "another browser did not end the flow")

	rig.session = 1
	require.Equal(t, http.StatusFound, rig.post(flow, "alice", "correct horse battery").Code)
	_, err = rig.service.Consume(context.Background(), freshauth.ConsumeInput{
		ID: flow.ID, UserID: formFreshPerson, RequestID: "plan-1", SessionDigest: freshauthtest.Session(2)})
	require.ErrorIs(t, err, freshauth.ErrFlowUnknown, "another session cannot consume")
	_, err = rig.consume(flow)
	require.NoError(t, err)
}

func TestAFormFreshFlowTakesABoundedNumberOfPasswordEntries(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	for range freshauth.MaxPasswordAttempts {
		recorder := rig.post(flow, "alice", "wrong")
		require.Contains(t, recorder.Header().Get("Location"), "error=true")
	}
	// The next entry closes the flow, even with the right password.
	last := rig.post(flow, "alice", "correct horse battery")
	require.Equal(t, freshauth.ReturnURL("/approve?plan=1", flow.ID), last.Header().Get("Location"))
	require.Equal(t, freshauth.MaxPasswordAttempts, rig.deps.admitter.calls, "the closed flow checked no password")
	_, err := rig.consume(flow)
	var refused *freshauth.RefusedError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, freshauth.RefusedAttempts, refused.Reason)
	require.Equal(t, http.StatusBadRequest, rig.post(flow, "alice", "correct horse battery").Code)
}

func TestAFormFreshAnswerHoldsOnlyTheFlowThePasswordAndAnIgnoredLogin(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	request := httptest.NewRequest(http.MethodPost, "/form/fresh", strings.NewReader(url.Values{
		"flow": {flow.ID.String()}, "password": {"correct horse battery"}, "extra": {"x"}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	require.Equal(t, http.StatusBadRequest, rig.serve(request).Code)
}

func TestAFormFreshSignInIsRefusedWhileFormAdministrationIsRefused(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	rig.refused = true
	recorder := rig.get(flow)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	post := rig.post(flow, "alice", "correct horse battery")
	require.Equal(t, http.StatusServiceUnavailable, post.Code)
	require.Equal(t, 0, rig.deps.admitter.calls, "the password is not even looked at")
	_, err := rig.consume(flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted)

	_, err = rig.service.Begin(context.Background(), freshauth.BeginInput{
		UserID: formFreshPerson, SessionDigest: freshauthtest.Session(1), RequestID: "plan-2",
		Method: freshauth.MethodForm, ReturnTo: "/x"})
	require.ErrorIs(t, err, freshauth.ErrFormRefused)
}

func TestTheFormFreshRouteIsUnavailableWithoutThePrimitive(t *testing.T) {
	handler, _ := newTestHandler(t)
	recorder := httptest.NewRecorder()
	handler.Routes().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/form/fresh?flow="+objectids.UserIDFromTestNumber(1).String(), nil))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
}
