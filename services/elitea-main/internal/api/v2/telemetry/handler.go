// Package telemetry serves the client telemetry route (ADR-0058 §12, story
// E9.1b):
//
//	POST /api/v2/telemetry/client
//
// Error reports from the three clients (web, desktop, mobile) arrive here.
// The client already scrubbed the report (libs/ts/client-core, E9.2); the
// route validates it, rate-limits the sender, applies the server scrubber to
// every free-text field again and hands the result to a Sink. A client that
// scrubbed badly, or a caller that is not a client at all, must not get a
// home-directory path, a URL query, a credential or a message the checks
// refuse into the pipeline.
//
// WHO MAY POST. An authenticated caller whose credential names a client
// kind (clienttelemetry.KindOfCaller): a browser session is web, a native
// device session its platform's kind. A personal access token, a run token
// and every other credential is refused (403 telemetry_forbidden), and so is
// a caller whose kind's policy is `forbidden` in the client_telemetry
// section. The kind comes from the credential, never from the body. `required`,
// `default_on` and `default_off` all accept a report: the client decides
// within the policy, and a client that sends has its person's consent or a
// required policy. The reported `level` (errors when absent) must not be above
// the section's level.
//
// ORDER. Credential and policy, then the rate limit (per user and per client
// address, in memory per replica), then the body bound (16 KiB, 413), then
// validation (400), then the per-field bounds and the scrubber, where a
// field that fails is dropped and counted and the report is kept. The body
// is never logged.
//
// A report is not a security signal and is never written to the signal
// ledger.
package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/clienttelemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/failurelimit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// Path is the route, relative to the /api/v2 group.
const Path = "/telemetry/client"

// The refusal codes of the route.
const (
	// CodeForbidden: the caller's client kind may not report (its policy is
	// forbidden, or the credential names no client kind).
	CodeForbidden = "telemetry_forbidden"
	// CodeLevelNotAllowed: the reported level is above the policy's level.
	CodeLevelNotAllowed = "telemetry_level_not_allowed"
	// CodeInvalidReport: the body is not a report.
	CodeInvalidReport = "telemetry_invalid_report"
	// CodeTooLarge: the body is over 16 KiB.
	CodeTooLarge = "telemetry_report_too_large"
	// CodeRateLimited: the sender sent too many reports this minute.
	CodeRateLimited = "telemetry_rate_limited"
)

// The default rate limits: reports per minute.
const (
	DefaultReportsPerUser    = 30
	DefaultReportsPerAddress = 120
	rateWindow               = time.Minute
)

// ClientAddresses resolves the real caller address from the trusted proxy
// CIDRs; ok is false when it cannot be known.
type ClientAddresses interface {
	Resolve(*http.Request) (address string, ok bool)
}

// PolicySource answers the client_telemetry section. An error reads as every
// kind forbidden.
type PolicySource func(ctx context.Context) (platformconfig.ClientTelemetryPolicy, error)

// Config composes the handler.
type Config struct {
	// Policy is the section's reader (the cached native client policy
	// service in production). Nil forbids every kind.
	Policy PolicySource
	// Sink receives each accepted report. Nil is NopSink.
	Sink Sink
	// Routes is Main's route table, for request breadcrumbs. Nil drops every
	// request breadcrumb's route.
	Routes *RouteTable
	// Addresses resolves the caller address for the per-address limit; nil
	// or an unknown address limits per user only.
	Addresses ClientAddresses
	// ReportsPerUser and ReportsPerAddress are the reports allowed per
	// minute; zero is the default.
	ReportsPerUser    int
	ReportsPerAddress int
	// Now is the clock; nil is time.Now. Tests only.
	Now func() time.Time
}

// Handler serves the route.
type Handler struct {
	cfg       Config
	now       func() time.Time
	perUser   *failurelimit.Limiter
	perAddr   *failurelimit.Limiter
	stats     stats
	levelRank map[string]int
}

// New builds the handler.
func New(cfg Config) *Handler {
	if cfg.Sink == nil {
		cfg.Sink = NopSink{}
	}
	if cfg.ReportsPerUser <= 0 {
		cfg.ReportsPerUser = DefaultReportsPerUser
	}
	if cfg.ReportsPerAddress <= 0 {
		cfg.ReportsPerAddress = DefaultReportsPerAddress
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	h := &Handler{
		cfg: cfg, now: now,
		perUser: failurelimit.New(cfg.ReportsPerUser, rateWindow),
		perAddr: failurelimit.New(cfg.ReportsPerAddress, rateWindow),
		levelRank: map[string]int{
			platformconfig.TelemetryLevelErrors:               1,
			platformconfig.TelemetryLevelErrorsAndPerformance: 2,
		},
	}
	h.perUser.SetClock(now)
	h.perAddr.SetClock(now)
	return h
}

// Stats answers what the handler counted.
func (h *Handler) Stats() Stats { return h.stats.snapshot() }

// Accepted is the 202 answer.
type Accepted struct {
	Accepted bool `json:"accepted"`
	// DroppedFields is how many fields the server's checks dropped.
	DroppedFields int `json:"dropped_fields"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, status int, reason, code, description string) {
	h.stats.refuse(r.Context(), reason)
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

// policy answers the section, or every kind forbidden when it cannot be
// read.
func (h *Handler) policy(ctx context.Context) platformconfig.ClientTelemetryPolicy {
	if h.cfg.Policy == nil {
		return platformconfig.UnreadableClientTelemetryPolicy()
	}
	policy, err := h.cfg.Policy(ctx)
	if err != nil {
		return platformconfig.UnreadableClientTelemetryPolicy()
	}
	return policy
}

// take charges one report to the user and to the address; when either is
// over its limit nothing is charged and it answers when to retry.
func (h *Handler) take(r *http.Request, userID objectids.UserID) (bool, time.Duration) {
	userKey := userref.Ref(userID)
	ok, retry := h.perUser.Take(userKey)
	if !ok {
		return false, retry
	}
	if h.cfg.Addresses == nil {
		return true, 0
	}
	address, known := h.cfg.Addresses.Resolve(r)
	if !known || address == "" {
		return true, 0
	}
	if ok, retry := h.perAddr.Take("address:" + address); !ok {
		h.perUser.Refund(userKey)
		return false, retry
	}
	return true, 0
}

// Report serves POST /api/v2/telemetry/client.
func (h *Handler) Report(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	userID, resolved := user.OwningUserID()
	if !ok || !resolved {
		h.refuse(w, r, http.StatusUnauthorized, RefuseUnauthenticated, "unauthenticated", "sign in to send a report")
		return
	}
	kind, isClient := clienttelemetry.KindOfCaller(user)
	policy := h.policy(r.Context())
	if !isClient || clienttelemetry.PolicyFor(policy, kind) == platformconfig.TelemetryForbidden {
		h.refuse(w, r, http.StatusForbidden, RefuseForbidden, CodeForbidden,
			"client telemetry is not allowed for this client")
		return
	}
	if ok, retry := h.take(r, userID); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
		h.refuse(w, r, http.StatusTooManyRequests, RefuseRateLimited, CodeRateLimited, "too many reports; retry later")
		return
	}
	if r.ContentLength > MaxBodyBytes {
		h.refuse(w, r, http.StatusRequestEntityTooLarge, RefuseTooLarge, CodeTooLarge, "a report is at most 16 KiB")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.refuse(w, r, http.StatusRequestEntityTooLarge, RefuseTooLarge, CodeTooLarge, "a report is at most 16 KiB")
			return
		}
		h.refuse(w, r, http.StatusBadRequest, RefuseInvalid, CodeInvalidReport, "the body could not be read")
		return
	}
	report, out, err := parseReport(raw, h.cfg.Routes)
	if err != nil {
		h.refuse(w, r, http.StatusBadRequest, RefuseInvalid, CodeInvalidReport,
			"the body must be one report object with error_class, message, app_version and platform")
		return
	}
	if h.levelRank[report.Level] > h.levelRank[policy.Level] {
		h.refuse(w, r, http.StatusForbidden, RefuseLevel, CodeLevelNotAllowed,
			"the reported level is above the level the policy allows")
		return
	}
	h.stats.accept(r.Context(), out)
	h.cfg.Sink.Accept(r.Context(), Received{Report: report, Kind: kind, UserID: userID, ReceivedAt: h.now().UTC()})
	writeJSON(w, http.StatusAccepted, Accepted{Accepted: true, DroppedFields: out.droppedTotal()})
}
