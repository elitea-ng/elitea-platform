package auditchain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type fakeService struct {
	got   auditexport.ReanchorRequest
	err   error
	state []auditexport.ChainBreak
}

func (f *fakeService) Reanchor(_ context.Context, req auditexport.ReanchorRequest) (auditexport.ChainLinkRecord, error) {
	f.got = req
	if f.err != nil {
		return auditexport.ChainLinkRecord{}, f.err
	}
	return auditexport.ChainLinkRecord{ID: 7, Stream: req.Stream, Partition: req.Partition, BreakSequence: 4,
		AcknowledgedAtSequence: req.AcknowledgedSequence, KeyID: "k", CreatedAt: time.Unix(0, 0)}, nil
}

func (f *fakeService) ChainState(context.Context) ([]auditexport.ChainBreak, error) {
	return f.state, nil
}

func post(t *testing.T, h *Handler, body string, user bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v2/console"+ReanchorPath, strings.NewReader(body))
	if user {
		r = r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000012", UserID: "00000000-0000-0000-0000-000000000012", CredentialKind: auth.CredentialKindSession}))
	}
	w := httptest.NewRecorder()
	h.Reanchor(w, r)
	return w
}

// ADR-0058 E4.15a (issue 2571): the route passes the acting user and the
// stated reason to the service and answers the link.
func TestReanchorRoutePassesTheActorAndReason(t *testing.T) {
	svc := &fakeService{}
	w := post(t, NewHandler(svc), `{"stream":"admin_audit","partition":"0","acknowledged_at_sequence":9,"reason":"restored"}`, true)
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if svc.got.ActorUserID != objectids.UserIDFromTestNumber(12) || svc.got.Reason != "restored" || svc.got.AcknowledgedSequence != 9 {
		t.Fatalf("request %+v", svc.got)
	}
	var link Link
	if err := json.Unmarshal(w.Body.Bytes(), &link); err != nil || link.ID != 7 || link.KeyID != "k" {
		t.Fatalf("answer %s (%v)", w.Body, err)
	}
}

func TestReanchorRouteRefusals(t *testing.T) {
	ok := `{"stream":"admin_audit","partition":"0","acknowledged_at_sequence":9,"reason":"r"}`
	for name, tc := range map[string]struct {
		err  error
		body string
		user bool
		want int
	}{
		"no user":       {nil, ok, false, http.StatusForbidden},
		"bad body":      {nil, `{"stream":`, true, http.StatusBadRequest},
		"unknown field": {nil, `{"stream":"admin_audit","by":"me"}`, true, http.StatusBadRequest},
		"trailing data": {nil, ok + `garbage`, true, http.StatusBadRequest},
		"two objects":   {nil, ok + ok, true, http.StatusBadRequest},
		"no reason":     {auditexport.ErrReanchorReasonRequired, ok, true, http.StatusBadRequest},
		"out of range":  {auditexport.ErrReanchorOutOfRange, ok, true, http.StatusBadRequest},
		"no open break": {auditexport.ErrReanchorNoOpenBreak, ok, true, http.StatusConflict},
		"key missing":   {auditexport.ErrReanchorKeyMissing, ok, true, http.StatusServiceUnavailable},
	} {
		w := post(t, NewHandler(&fakeService{err: tc.err}), tc.body, tc.user)
		if w.Code != tc.want {
			t.Errorf("%s: status %d, want %d (%s)", name, w.Code, tc.want, w.Body)
		}
	}
	var nilHandler *Handler
	if w := post(t, nilHandler, ok, true); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil handler: %d", w.Code)
	}
	if w := post(t, NewHandler((*auditexport.ReanchorService)(nil)), ok, true); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil service: %d", w.Code)
	}
}

func TestChainStateRouteListsTheBreaks(t *testing.T) {
	ack := int64(9)
	svc := &fakeService{state: []auditexport.ChainBreak{{Stream: "admin_audit", Partition: "0", Status: "broken",
		BrokenSinceSequence: 4, AcknowledgedAtSequence: &ack}}}
	w := httptest.NewRecorder()
	NewHandler(svc).State(w, httptest.NewRequest(http.MethodGet, "/api/v2/console"+StatePath, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	var out StateList
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Breaks) != 1 || *out.Breaks[0].AcknowledgedAtSequence != 9 {
		t.Fatalf("answer %s (%v)", w.Body, err)
	}
	empty := httptest.NewRecorder()
	NewHandler(&fakeService{}).State(empty, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(empty.Body.String(), `"breaks":[]`) {
		t.Fatalf("an empty state: %s", empty.Body)
	}
}
