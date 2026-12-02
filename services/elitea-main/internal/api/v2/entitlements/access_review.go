package entitlements

// The access review export (ADR-0059, Rollout P2; story R4.3, issue 2549):
//
//	GET /api/v2/admin/entitlements/access_review?format=csv|json&sets=…&from=…&to=…
//
// The entitlement export gains the administration access of the platform, as
// four sets (internal/domain/entitlements/access_review.go): who holds an
// administration role and since when (role_holders) with the grant history
// of the period (role_history), the personal access tokens with
// administration access (tokens), and the elevations of the period with
// their review outcome (elevations).
//
// # Who may run it
//
// The router gates it on access.roles.view, the names it narrows, or
// entitlements.export. The security auditor holds access.roles.view and not
// entitlements.export (ADR-0059 decision 3), and the ADR asks that the
// auditor can run it: these sets are the Access reads in a file, so they
// take the gate of the Access reads. The project entitlement rows stay on
// entitlements.export (handler.go). The export changes nothing: it reads in
// one read-only snapshot and writes only its audit row.
//
// # What it records
//
// Every run writes one audit_events row naming the caller, the format, each
// set with its row count, and the period, BEFORE the first byte leaves. An
// export the trail cannot record is refused with 503. The row records an
// export that STARTED, with the counts of its snapshot; it is not updated
// when the stream fails after the status is sent (a client gone, a read
// error), so it does not prove that the file arrived whole. The counts are
// what a whole file holds: compare them, or X-Access-Review-Rows, with it.
//
// # Formats
//
// JSON carries every asked set (all four by default). CSV carries exactly
// one set (`sets` names it), with its row count in X-Access-Review-Rows.
// Both are streamed; nothing is held in memory.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// AccessReviewPath is the route, relative to the /api/v2/admin group.
const AccessReviewPath = "/entitlements/access_review"

// AccessReviewRowsHeader carries the number of data rows of a CSV export.
const AccessReviewRowsHeader = "X-Access-Review-Rows"

// AccessReviewStore is *repos.Entitlements.
type AccessReviewStore interface {
	StreamAccessReview(ctx context.Context, query repos.AccessReviewQuery,
		before func(counts map[string]int) error, emit func(set string, row domain.AccessReviewRow) error) error
	RecordAccessReview(ctx context.Context, record repos.AccessReviewAudit) error
}

// AccessReviewHandler serves the access review export.
type AccessReviewHandler struct {
	store AccessReviewStore
	now   func() time.Time
}

// NewAccessReviewHandler returns the handler; a nil store answers 503.
func NewAccessReviewHandler(store AccessReviewStore) *AccessReviewHandler {
	return &AccessReviewHandler{store: store, now: time.Now}
}

// accessReviewRequest is a parsed request.
type accessReviewRequest struct {
	format string
	sets   []string
	period domain.AccessReviewPeriod
}

// parseAccessReview reads the query, or answers the 400 message.
func parseAccessReview(r *http.Request) (accessReviewRequest, string) {
	query := r.URL.Query()
	request := accessReviewRequest{format: query.Get("format")}
	if request.format == "" {
		request.format = "json"
	}
	if request.format != "json" && request.format != "csv" {
		return request, "format is json or csv"
	}
	asked := map[string]bool{}
	if raw := strings.TrimSpace(query.Get("sets")); raw != "" {
		for _, name := range strings.Split(raw, ",") {
			name = strings.TrimSpace(name)
			if !domain.IsAccessReviewSet(name) {
				return request, "sets is a comma-separated list of " + strings.Join(domain.AccessReviewSets, ", ")
			}
			asked[name] = true
		}
	}
	for _, set := range domain.AccessReviewSets {
		if len(asked) == 0 || asked[set] {
			request.sets = append(request.sets, set)
		}
	}
	if request.format == "csv" && len(request.sets) != 1 {
		return request, "a CSV export carries one set: name it in sets"
	}
	for _, field := range []struct {
		name   string
		target *time.Time
	}{{"from", &request.period.From}, {"to", &request.period.To}} {
		raw := query.Get(field.name)
		if raw == "" {
			continue
		}
		at, dateOnly, ok := parseInstant(raw)
		if !ok {
			return request, field.name + " is an RFC 3339 time or a date (YYYY-MM-DD)"
		}
		if dateOnly && field.name == "to" {
			// A date names the last day of the period, included: the bound is
			// the first instant of the next day.
			at = at.AddDate(0, 0, 1)
		}
		*field.target = at
	}
	if !request.period.From.IsZero() && !request.period.To.IsZero() && !request.period.From.Before(request.period.To) {
		return request, "from is before to"
	}
	return request, ""
}

// parseInstant reads an RFC 3339 time, or a date as its first instant in UTC.
func parseInstant(raw string) (at time.Time, dateOnly bool, ok bool) {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.UTC(), false, true
	}
	if parsed, err := time.Parse(time.DateOnly, raw); err == nil {
		return parsed.UTC(), true, true
	}
	return time.Time{}, false, false
}

// Export answers GET /admin/entitlements/access_review.
func (h *AccessReviewHandler) Export(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the access review export is not available on this deployment")
		return
	}
	principal, _ := auth.UserFromContext(r.Context())
	userID, ok := principal.OwningUserID()
	if !ok || userID <= 0 {
		apierr.WriteStatus(w, http.StatusUnauthorized, "the access review export needs a signed-in user")
		return
	}
	request, invalid := parseAccessReview(r)
	if invalid != "" {
		apierr.WriteStatus(w, http.StatusBadRequest, invalid)
		return
	}
	record := repos.AccessReviewAudit{
		UserID: userID, Actor: principal.Email, Format: request.format, Sets: request.sets,
		Period: request.period, Route: chi.RouteContext(r.Context()).RoutePattern(),
	}
	if administration, resolved := audit.AdministrationFromContext(r.Context()); resolved {
		record.ActingRoles = administration.ActingRoles
	}
	if kind := string(principal.CredentialKind); audit.KnownCredentialKind(kind) {
		record.CredentialKind = kind
	}
	writer := &accessReviewWriter{w: w, request: request, generatedAt: h.now().UTC()}
	err := h.store.StreamAccessReview(r.Context(), repos.AccessReviewQuery{Sets: request.sets, Period: request.period},
		func(counts map[string]int) error {
			record.Counts = counts
			if err := h.store.RecordAccessReview(r.Context(), record); err != nil {
				slog.ErrorContext(r.Context(), "access review: export not audited, refusing it",
					"format", request.format, "error", err)
				return errNotRecorded
			}
			return writer.start(counts)
		}, writer.row)
	switch {
	case !writer.started && errors.Is(err, errNotRecorded):
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the export could not be recorded in the audit trail")
		return
	case !writer.started && err != nil:
		slog.ErrorContext(r.Context(), "access review: export", "error", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the access review")
		return
	case err != nil:
		// The status is sent. The file is short of the counts it announced,
		// which is how a reader detects it; a JSON file is left unclosed.
		slog.ErrorContext(r.Context(), "access review: export cut short", "error", err)
		return
	}
	if err := writer.finish(); err != nil {
		slog.ErrorContext(r.Context(), "access review: flush", "error", err)
	}
}

// accessReviewWriter writes the answer once the audit row is written.
type accessReviewWriter struct {
	w           http.ResponseWriter
	request     accessReviewRequest
	generatedAt time.Time
	started     bool

	csv *domain.AccessReviewCSV
	// opened is how many sets of a JSON answer have their array opened;
	// rows counts the rows of the last opened one.
	opened int
	rows   int
}

func (a *accessReviewWriter) start(counts map[string]int) error {
	header := a.w.Header()
	header.Set("Cache-Control", "no-store")
	if a.request.format == "csv" {
		set := a.request.sets[0]
		header.Set("Content-Type", "text/csv; charset=utf-8")
		header.Set("Content-Disposition", `attachment; filename="access-review-`+set+`.csv"`)
		header.Set(AccessReviewRowsHeader, strconv.Itoa(counts[set]))
		a.w.WriteHeader(http.StatusOK)
		a.started = true
		var err error
		a.csv, err = domain.NewAccessReviewCSV(a.w, set)
		return err
	}
	header.Set("Content-Type", "application/json")
	header.Set("Content-Disposition", `attachment; filename="access-review.json"`)
	a.w.WriteHeader(http.StatusOK)
	a.started = true
	head := map[string]any{
		"generated_at": a.generatedAt.Format(time.RFC3339),
		"period":       map[string]any{"from": instant(a.request.period.From), "to": instant(a.request.period.To)},
		"sets":         a.request.sets,
		"counts":       counts,
	}
	encoded, err := json.Marshal(head)
	if err != nil {
		return err
	}
	// The head object without its closing brace: the sets follow as members.
	_, err = a.w.Write(encoded[:len(encoded)-1])
	return err
}

func instant(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UTC().Format(time.RFC3339)
}

func (a *accessReviewWriter) row(set string, row domain.AccessReviewRow) error {
	if token, ok := row.(domain.AdminToken); ok && token.AdminAccess == adminaccess.TokenAccessInherit {
		// The end date the Access listing shows (access_tokens.go).
		token.InheritEndsOn = adminaccess.InheritEndsOn()
		row = token
	}
	if a.csv != nil {
		return a.csv.Write(row)
	}
	index := slices.Index(a.request.sets, set)
	if err := a.openThrough(index); err != nil {
		return err
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		return err
	}
	if a.rows > 0 {
		if _, err := io.WriteString(a.w, ","); err != nil {
			return err
		}
	}
	a.rows++
	_, err = a.w.Write(encoded)
	return err
}

// openThrough opens the arrays of the sets up to index, closing each one
// before it: a set with no row is an empty array.
func (a *accessReviewWriter) openThrough(index int) error {
	for a.opened <= index {
		closing := ""
		if a.opened > 0 {
			closing = "]"
		}
		if _, err := io.WriteString(a.w, closing+`,"`+a.request.sets[a.opened]+`":[`); err != nil {
			return err
		}
		a.opened++
		a.rows = 0
	}
	return nil
}

func (a *accessReviewWriter) finish() error {
	if a.csv != nil {
		return a.csv.Close()
	}
	if err := a.openThrough(len(a.request.sets) - 1); err != nil {
		return err
	}
	_, err := io.WriteString(a.w, "]}\n")
	return err
}
