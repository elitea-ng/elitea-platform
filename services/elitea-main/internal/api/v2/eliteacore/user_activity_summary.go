package eliteacore

// GET /elitea_core/user_activity_summary/administration (ADR-0058 E10.4b,
// issue 2707): per UTC day, one person's model calls and the runs that called
// a model, across every project. The admin User activity drawer shows it
// above the audit rows, because an ordinary user's audit rows are usually
// empty: chats and model calls are not audit rows.
//
// Gated in internal/api/router.go on the Audit Trail permission
// (models.admin.audit_trail.view), the gate of the drawer it serves. It
// answers counts only: no project, model, prompt or other person.
//
// A user id that names no account (a deleted or erased person) answers 404:
// the summary describes an account, and user ids are never reused, so the
// read cannot hand one person's counts to another.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

type userActivityDay struct {
	Date               string `json:"date"`
	ModelCalls         int64  `json:"model_calls"`
	RunsWithModelCalls int64  `json:"runs_with_model_calls"`
}

// UserActivitySummary serves the summary for `user_id` over
// [date_from, date_to), which must span at most 90 days.
func (h *Handler) UserActivitySummary(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	userID, err := objectids.ParseUserID(query.Get("user_id"))
	if err != nil || !userID.Valid() {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.AuditActivityUserInvalid, nil))
		return
	}
	from, to := optionalTime(query.Get("date_from")), optionalTime(query.Get("date_to"))
	if from == nil || to == nil || to.Before(*from) || to.Sub(*from) > repos.UserActivitySummaryMaxWindow {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.AuditActivityWindowInvalid, nil))
		return
	}
	if h.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"days": []userActivityDay{}})
		return
	}

	exists, err := h.auditAccountExists(r.Context(), userID)
	if err != nil {
		auditReadFailed(w, "user activity summary")
		return
	}
	if !exists {
		httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.AuditActivityUserNotFound, nil))
		return
	}

	days, err := repos.ReadUserActivitySummary(r.Context(), h.pool, userID, from.UTC(), to.UTC())
	if errors.Is(err, analytics.ErrNoSource) {
		// A deployment without the request log says so, not "the read failed".
		httperr.Write(w, r, slog.Default(), http.StatusNotImplemented, faults.New(faults.AuditActivitySourceAbsent, err))
		return
	}
	if err != nil {
		// A failure, never an empty strip: "no model calls" and "the read
		// failed" must not render alike.
		auditReadFailed(w, "user activity summary")
		return
	}
	out := make([]userActivityDay, 0, len(days))
	for _, day := range days {
		out = append(out, userActivityDay(day))
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": out})
}

// auditAccountExists reports whether userID names an account. A database with
// no account table (the bare test bootstrap) cannot tell, and answers true.
func (h *Handler) auditAccountExists(ctx context.Context, userID objectids.UserID) (bool, error) {
	identity, err := h.resolveAuditIdentity(ctx)
	if err != nil {
		return false, err
	}
	if identity.join == "" {
		return true, nil
	}
	var exists bool
	err = h.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM `+auditUserTable+` WHERE id = $1)`, userID).Scan(&exists)
	return exists, err
}
