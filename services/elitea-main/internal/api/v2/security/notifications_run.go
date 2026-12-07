package security

// Admin › Tasks: run the security signal notification pass now (ADR-0058
// E5.6b, issue 2671).
//
//	POST /api/v2/admin/background_jobs/administration/security_signal_notifications:run
//
// The delivery engine (securitysignal/notify, dispatch.go) runs every five
// seconds in every replica, one replica at a time. An operator diagnosing
// "the auditors say they were never told" asks for one pass now, on the
// same surface and behind the same gate as the personal access token
// expiry notice (platform.operations.manage in the administration mode),
// and gets what the pass did. It runs the SAME RunOnce the loop runs: a
// run-now on a different path would prove nothing about the loop.
//
// The answer is counts only: no signal, no recipient.

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// RunNotificationsPath is the run-now route, relative to /api/v2/admin. One
// static segment, so it cannot collide with the two-segment
// `{kind}/{jobID}:cancel` route beside it.
const RunNotificationsPath = "/background_jobs/administration/security_signal_notifications:run"

// NotificationRunner is one pass of the delivery engine.
// *notify.Dispatcher implements it.
type NotificationRunner interface {
	RunOnce(ctx context.Context) (notify.DispatchResult, error)
}

// NotificationsRunHandler serves the run-now route.
type NotificationsRunHandler struct{ runner NotificationRunner }

// NewNotificationsRunHandler builds the handler. A nil runner (no database)
// answers 503: "this deployment cannot run the pass" must not read as "the
// pass ran and found nothing".
func NewNotificationsRunHandler(runner NotificationRunner) *NotificationsRunHandler {
	if d, ok := runner.(*notify.Dispatcher); ok && d == nil {
		runner = nil
	}
	return &NotificationsRunHandler{runner: runner}
}

// Run performs one pass and reports what it did.
func (h *NotificationsRunHandler) Run(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.runner == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "this deployment has no security signal notification dispatcher")
		return
	}
	result, err := h.runner.RunOnce(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal notification run-now failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "the security signal notification pass failed")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
