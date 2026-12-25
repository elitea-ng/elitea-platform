package credentialgovernance

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/modechange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

type fakeService struct {
	err      error
	proposed *modechange.ProposeRequest
	actor    string
}

func (f *fakeService) ModeState(context.Context) (modechange.State, error) {
	return modechange.State{Stored: profile.ModeState{Mode: profile.ModeAudit, PolicyRevisionID: "rev-1", Version: 2}, HasState: true}, f.err
}
func (f *fakeService) Locked() bool { return false }
func (f *fakeService) Preflight(context.Context, profile.Mode) (modechange.Preflight, error) {
	return modechange.Preflight{}, f.err
}
func (f *fakeService) History(context.Context, int, int) ([]modechange.Change, int64, error) {
	return nil, 0, f.err
}
func (f *fakeService) Propose(_ context.Context, actor string, request modechange.ProposeRequest) (modechange.Change, modechange.Preflight, error) {
	f.actor, f.proposed = actor, &request
	return modechange.Change{ID: "chg-1", ToMode: request.Target, State: "pending"}, modechange.Preflight{}, f.err
}
func (f *fakeService) Confirm(_ context.Context, actor, _ string, _ *int64) (modechange.Change, error) {
	f.actor = actor
	return modechange.Change{}, f.err
}
func (f *fakeService) Decline(context.Context, string, string) (modechange.Change, error) {
	return modechange.Change{}, f.err
}
func (f *fakeService) Cancel(context.Context, string, string) (modechange.Change, error) {
	return modechange.Change{}, f.err
}

func serve(t *testing.T, service *fakeService, method, target, body string, signedIn bool) *httptest.ResponseRecorder {
	t.Helper()
	handler, err := New(service, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Post("/changes", handler.Propose)
	router.Post("/changes/{id}:confirm", handler.Confirm)
	router.Get("/", handler.GetState)
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if signedIn {
		request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{UserID: "00000000-0000-0000-0000-000000000042"}))
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func codeOf(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("the answer is not JSON: %q", recorder.Body.String())
	}
	return body.Code
}

// Every refusal of the use case has its own registered code and status.
func TestEachRefusalHasItsOwnCodeAndStatus(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   faults.Code
	}{
		{modechange.ErrLocked, http.StatusConflict, faults.CredentialGovernanceModeLocked},
		{modechange.ErrPreflightBlocked, http.StatusConflict, faults.CredentialGovernancePreflightBlocked},
		{modechange.ErrAcknowledgementRequired, http.StatusConflict, faults.CredentialGovernanceAcknowledgementRequired},
		{modechange.ErrSamePerson, http.StatusForbidden, faults.CredentialGovernanceSamePerson},
		{modechange.ErrProposerOnly, http.StatusForbidden, faults.CredentialGovernanceProposerOnly},
		{modechange.ErrNoteInvalid, http.StatusBadRequest, faults.CredentialGovernanceNoteInvalid},
		{modechange.ErrNotFound, http.StatusNotFound, faults.CredentialGovernanceChangeNotFound},
		{modechange.ErrExpired, http.StatusConflict, faults.CredentialGovernanceChangeExpired},
	} {
		recorder := serve(t, &fakeService{err: tc.err}, http.MethodPost, "/changes/x:confirm", `{}`, true)
		if recorder.Code != tc.status || codeOf(t, recorder) != string(tc.code) {
			t.Errorf("%v: status %d code %q, want %d %q", tc.err, recorder.Code, codeOf(t, recorder), tc.status, tc.code)
		}
	}
}

func TestAnUnexpectedErrorIsAnInternalFaultThatLeaksNothing(t *testing.T) {
	recorder := serve(t, &fakeService{err: errors.New("pq: password for secret-host failed")}, http.MethodPost, "/changes", `{"target_mode":"audit","note":"a long enough note"}`, true)
	if recorder.Code != http.StatusInternalServerError || strings.Contains(recorder.Body.String(), "secret-host") {
		t.Fatalf("status %d body %q", recorder.Code, recorder.Body.String())
	}
}

func TestTheProposerIsTheSignedInUserNotTheBody(t *testing.T) {
	service := &fakeService{}
	recorder := serve(t, service, http.MethodPost, "/changes", `{"target_mode":"audit","note":"a long enough note","proposed_by":"00000000-0000-0000-0000-000000000007"}`, true)
	if recorder.Code != http.StatusCreated && recorder.Code != http.StatusBadRequest {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Code == http.StatusCreated && service.actor != "00000000-0000-0000-0000-000000000042" {
		t.Fatalf("the proposer is %q, want the signed-in user 42", service.actor)
	}
}

func TestACallerWithNoSignedInUserIsRefused(t *testing.T) {
	service := &fakeService{}
	recorder := serve(t, service, http.MethodPost, "/changes", `{"target_mode":"audit","note":"a long enough note"}`, false)
	if recorder.Code != http.StatusUnauthorized || service.proposed != nil {
		t.Fatalf("status %d, proposed %v: an anonymous caller reached the service", recorder.Code, service.proposed)
	}
}

// A would-deny row with no toolkit leaves the field out: a 16-byte GUID is
// never "empty" to omitempty, so only omitzero drops the nil GUID.
func TestWouldDenyOmitsTheNilToolkitGUID(t *testing.T) {
	raw, err := json.Marshal(WouldDeny{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "toolkit_id") {
		t.Fatalf("nil toolkit GUID was written: %s", raw)
	}
}
