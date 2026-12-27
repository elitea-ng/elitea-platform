package browserauth

// The Form password prompt of the fresh sign-in primitive (ADR-0064 §4, issue
// 3835): the same limiter and failure counting as the sign-in, the same person
// as the flow, refused while break_glass.refuse_form_admin applies, and no
// cookie at all.

import (
	"context"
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
	users map[string]objectids.UserID
}

func (stub freshUsersStub) LinkedUser(_ context.Context, login string) (objectids.UserID, error) {
	if id, ok := stub.users[login]; ok {
		return id, nil
	}
	return objectids.UserID{}, ErrNoAccount
}

type freshFormRig struct {
	handler *Handler
	deps    *testDependencies
	service *freshauth.Service
	refused bool
}

func newFreshFormRig(t *testing.T) *freshFormRig {
	t.Helper()
	handler, deps := newTestHandler(t)
	form, err := browserapp.NewFormProvider([]byte(`{"users":[
{"login":"alice","password":"correct horse battery","email":"alice@example.test"},
{"login":"bob","password":"another long password","email":"bob@example.test"}]}`))
	require.NoError(t, err)
	handler.form = form
	rig := &freshFormRig{handler: handler, deps: deps}
	rig.service, err = freshauth.New(freshauthtest.NewMemory(),
		freshauth.WithOffered(func(context.Context, freshauth.Method) bool { return true }),
		freshauth.WithFormRefusal(func(context.Context) (bool, error) { return rig.refused, nil }))
	require.NoError(t, err)
	handler.WithFreshSignIn(rig.service, freshUsersStub{users: map[string]objectids.UserID{
		"alice": formFreshPerson, "bob": objectids.UserIDFromTestNumber(8)}})
	return rig
}

func (rig *freshFormRig) begin(t *testing.T) freshauth.Flow {
	t.Helper()
	flow, err := rig.service.Begin(context.Background(), freshauth.BeginInput{
		UserID: formFreshPerson, RequestID: "plan-1", Method: freshauth.MethodForm, ReturnTo: "/approve?plan=1",
	})
	require.NoError(t, err)
	return flow
}

func (rig *freshFormRig) post(flow freshauth.Flow, login, password string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/form/fresh", strings.NewReader(url.Values{
		"flow": {flow.ID.String()}, "login": {login}, "password": {password}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	rig.handler.Routes().ServeHTTP(recorder, request)
	return recorder
}

func (rig *freshFormRig) consume(flow freshauth.Flow) (freshauth.Result, error) {
	return rig.service.Consume(context.Background(), freshauth.ConsumeInput{ID: flow.ID, UserID: formFreshPerson, RequestID: "plan-1"})
}

func TestTheFormFreshPromptAsksForTheLoginAndPasswordAndSetsNoCookie(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	recorder := httptest.NewRecorder()
	rig.handler.Routes().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/form/fresh?flow="+flow.ID.String(), nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `type="password"`)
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

func TestAFormFreshSignInOfAnotherPersonIsRefused(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	recorder := rig.post(flow, "bob", "another long password")
	require.Equal(t, freshauth.ReturnURL("/approve?plan=1", flow.ID), recorder.Header().Get("Location"))
	_, err := rig.consume(flow)
	var refused *freshauth.RefusedError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, freshauth.RefusedOtherPerson, refused.Reason)
}

func TestAFormFreshSignInIsRefusedWhileFormAdministrationIsRefused(t *testing.T) {
	rig := newFreshFormRig(t)
	flow := rig.begin(t)
	rig.refused = true
	recorder := httptest.NewRecorder()
	rig.handler.Routes().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/form/fresh?flow="+flow.ID.String(), nil))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	post := rig.post(flow, "alice", "correct horse battery")
	require.Equal(t, http.StatusServiceUnavailable, post.Code)
	require.Equal(t, 0, rig.deps.admitter.calls, "the password is not even looked at")
	_, err := rig.consume(flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted)

	_, err = rig.service.Begin(context.Background(), freshauth.BeginInput{
		UserID: formFreshPerson, RequestID: "plan-2", Method: freshauth.MethodForm, ReturnTo: "/x"})
	require.ErrorIs(t, err, freshauth.ErrFormRefused)
}

func TestTheFormFreshRouteIsUnavailableWithoutThePrimitive(t *testing.T) {
	handler, _ := newTestHandler(t)
	recorder := httptest.NewRecorder()
	handler.Routes().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/form/fresh?flow="+objectids.UserIDFromTestNumber(1).String(), nil))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
}
