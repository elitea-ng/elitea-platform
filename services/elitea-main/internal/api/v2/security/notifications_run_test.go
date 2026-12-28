package security

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

type countingRunner struct {
	runs   int
	result notify.DispatchResult
	err    error
}

func (c *countingRunner) RunOnce(context.Context) (notify.DispatchResult, error) {
	c.runs++
	return c.result, c.err
}

func post(t *testing.T, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/console"+RunNotificationsPath, nil))
	return rec
}

// The run-now route runs the loop's RunOnce once and answers its counts; a
// deployment with no dispatcher answers 503, a failed pass 500.
func TestRunNotificationsNowRunsOnePass(t *testing.T) {
	runner := &countingRunner{result: notify.DispatchResult{Examined: 3, Notified: 2, Notices: 1}}
	rec := post(t, NewNotificationsRunHandler(runner).Run)
	if rec.Code != http.StatusOK || runner.runs != 1 {
		t.Fatalf("run-now: %d after %d runs", rec.Code, runner.runs)
	}
	got := decodeBody[notify.DispatchResult](t, rec)
	if got != runner.result {
		t.Fatalf("answer %+v, want %+v", got, runner.result)
	}

	var nilDispatcher *notify.Dispatcher
	for _, h := range []*NotificationsRunHandler{nil, NewNotificationsRunHandler(nil), NewNotificationsRunHandler(nilDispatcher)} {
		if rec := post(t, h.Run); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("no dispatcher: %d, want 503", rec.Code)
		}
	}
	failing := &countingRunner{err: errors.New("database gone")}
	if rec := post(t, NewNotificationsRunHandler(failing).Run); rec.Code != http.StatusInternalServerError {
		t.Fatalf("a failed pass: %d, want 500", rec.Code)
	}
}
