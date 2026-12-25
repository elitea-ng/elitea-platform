package security

// The response routes (ADR-0058 E5.14a issue 2416, E5.14b issue 2676) over
// a fake store: the review gate, the list's filter and shape (the person by
// surrogate, never a user id), and the early end's answers and annotation.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
)

type fakeResponses struct {
	views      []response.View
	activeOnly []bool
	ended      []string
	endErr     error
}

func (f *fakeResponses) List(_ context.Context, activeOnly bool) ([]response.View, error) {
	f.activeOnly = append(f.activeOnly, activeOnly)
	return f.views, nil
}

func (f *fakeResponses) End(_ context.Context, id objectids.ObjectID, operatorID objectids.UserID) (response.Response, error) {
	if f.endErr != nil {
		return response.Response{}, f.endErr
	}
	f.ended = append(f.ended, id.String(), operatorID.String())
	at := time.Date(2026, 12, 10, 9, 45, 0, 0, time.UTC)
	return response.Response{ID: id, Kind: response.KindThrottleUser, Cause: response.CauseManual, TargetUserID: objectids.UserIDFromTestNumber(9),
		RequestsPerMin: 5, EndedAt: &at, EndedBy: response.EndedByOperator, TargetSubject: "3b7c9e2a-1d4f-4a6b-8c0e-2f5a7d9b1c3e"}, nil
}

func responsesRouter(store ResponseStore) http.Handler {
	r := chi.NewRouter()
	NewResponsesHandler(store).MountAdmin(r, gate(PermissionReview))
	return r
}

func TestResponsesListNamesThePersonBySurrogate(t *testing.T) {
	started := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	store := &fakeResponses{views: []response.View{{
		ID: objectids.V4FromTestNumber[objectids.ObjectID](41), Kind: response.KindThrottleUser, Cause: response.CauseRule, RuleID: "derived.authz_probe",
		CauseSignalID: reviewedEventID, TargetSubject: "3b7c9e2a-1d4f-4a6b-8c0e-2f5a7d9b1c3e", RequestsPerMin: 5,
		StartedAt: started, ExpiresAt: started.Add(time.Hour),
	}, {ID: objectids.V4FromTestNumber[objectids.ObjectID](40), Kind: response.KindRequireApproval, Cause: response.CauseManual, StartedAt: started,
		ExpiresAt: started.Add(time.Hour), EndedAt: &started, EndedBy: response.EndedByErasure}}}
	h := responsesRouter(store)
	if rec, _ := serveRule(t, h, ruleCall{method: http.MethodGet, path: AdminResponsesPath, user: reviewerUser,
		permissions: []string{PermissionView}}); rec.Code != http.StatusForbidden {
		t.Fatalf("without the review permission: status %d", rec.Code)
	}
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodGet, path: AdminResponsesPath + "?state=active", user: reviewerUser,
		permissions: []string{PermissionReview}})
	if rec.Code != http.StatusOK || len(store.activeOnly) != 1 || !store.activeOnly[0] {
		t.Fatalf("status %d (%s), filter %v", rec.Code, rec.Body, store.activeOnly)
	}
	var list ResponseList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Responses) != 2 {
		t.Fatalf("list %s", rec.Body)
	}
	active, ended := list.Responses[0], list.Responses[1]
	if active.State != ResponseActive || active.Subject == nil || active.RequestsPerMin == nil || *active.RequestsPerMin != 5 ||
		active.EndedAt != nil || active.EndedBy != nil {
		t.Fatalf("active %+v", active)
	}
	if ended.State != ResponseEnded || ended.Subject != nil || ended.RequestsPerMin != nil || ended.EndedBy == nil ||
		*ended.EndedBy != response.EndedByErasure {
		t.Fatalf("ended %+v", ended)
	}
	if strings.Contains(rec.Body.String(), "user_id") {
		t.Fatalf("the list names a user id: %s", rec.Body)
	}
	if rec, _ := serveRule(t, h, ruleCall{method: http.MethodGet, path: AdminResponsesPath + "?state=ended", user: reviewerUser,
		permissions: []string{PermissionReview}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("state=ended: status %d", rec.Code)
	}
}

func TestEndAResponseOnceAndAnnotateIt(t *testing.T) {
	store := &fakeResponses{}
	h := responsesRouter(store)
	path := "/security_signal_responses/" + objectids.V4FromTestNumber[objectids.ObjectID](41).String() + ":end"
	rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPost, path: path, user: reviewerUser,
		permissions: []string{PermissionReview}})
	if rec.Code != http.StatusOK || len(store.ended) != 2 || store.ended[0] != objectids.V4FromTestNumber[objectids.ObjectID](41).String() || store.ended[1] != objectids.UserIDFromTestNumber(42).String() {
		t.Fatalf("status %d (%s), ended %v", rec.Code, rec.Body, store.ended)
	}
	var view ResponseView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.Subject == nil ||
		*view.Subject != "3b7c9e2a-1d4f-4a6b-8c0e-2f5a7d9b1c3e" || view.State != ResponseEnded {
		t.Fatalf("ended view %s (%v): the person must stay named until erased", rec.Body, err)
	}
	if annotation.Action != "security_signal_response.ended" || annotation.EntityGUID == nil || annotation.EntityGUID.String() != objectids.V4FromTestNumber[objectids.ObjectID](41).String() ||
		!strings.Contains(annotation.EntityName, "ended_by:operator") {
		t.Fatalf("annotation %+v", annotation)
	}
	for name, test := range map[string]struct {
		err  error
		want int
	}{
		"ended":     {response.ErrEnded, http.StatusConflict},
		"not found": {response.ErrNotFound, http.StatusNotFound},
		"database":  {errors.New("down"), http.StatusInternalServerError},
	} {
		store.endErr = test.err
		if rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: path, user: reviewerUser,
			permissions: []string{PermissionReview}}); rec.Code != test.want {
			t.Errorf("%s: status %d, want %d", name, rec.Code, test.want)
		}
	}
	if rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: "/security_signal_responses/x:end", user: reviewerUser,
		permissions: []string{PermissionReview}}); rec.Code != http.StatusNotFound {
		t.Fatalf("a bad id: status %d", rec.Code)
	}
	if rec, _ := serveRule(t, responsesRouter(nil), ruleCall{method: http.MethodPost, path: path, user: reviewerUser,
		permissions: []string{PermissionReview}}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no store: status %d", rec.Code)
	}
}
