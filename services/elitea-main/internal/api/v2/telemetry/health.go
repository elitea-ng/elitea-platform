package telemetry

// The Client health read (ADR-0058 §12, story E9.12, issue 2704):
//
//	GET /api/v2/console/security_signals/client_health   security.signals.view
//
// It answers aggregates over the recent window of E9.1c
// (elitea_runtime.client_telemetry_recent) for the admin console's Client
// health card: reports per client kind, per platform and app version, per
// hour over the last 24 hours, the top error classes with their route
// template and the support reference of their newest report, how many
// people reported, the oldest and newest entry, and the policy of each
// kind. The policy lets the card tell "forbidden", "off by default" and
// "quiet" apart when a kind sent nothing.
//
// AGGREGATE ONLY. The answer has no user id, no email and no message text:
// the window keeps the sender for the account delete, and this read must
// not become a way to read one person's errors. A count of distinct
// reporting people is allowed.
//
// A read on the gate the Security signals page already needs: no audit
// row, no elevation action entry.

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/clienttelemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// HealthPath is the route pattern, relative to /api/v2/console.
const HealthPath = "/security_signals/client_health"

// PolicyUnknown is a kind's policy while the client_telemetry section
// cannot be read. The route never guesses it: the console says the policy
// is unknown rather than that reporting is forbidden.
const PolicyUnknown = "unknown"

// HealthStore reads the window's aggregates (repos.ClientTelemetryHealth).
type HealthStore interface {
	Read(ctx context.Context, now time.Time) (repos.ClientHealth, error)
}

// HealthConfig composes the handler.
type HealthConfig struct {
	// Store reads the window. Nil answers 503.
	Store HealthStore
	// Policy reads the client_telemetry section; nil or an error gives
	// every kind the policy "unknown".
	Policy PolicySource
	// Now is the clock; nil is time.Now. Tests only.
	Now func() time.Time
}

// Health serves the route.
type Health struct {
	cfg HealthConfig
	now func() time.Time
}

// NewHealth builds the handler.
func NewHealth(cfg HealthConfig) *Health {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Health{cfg: cfg, now: now}
}

// ClientHealthView is the wire shape (v2.yaml ClientHealth).
type ClientHealthView struct {
	GeneratedAt    time.Time               `json:"generated_at"`
	OldestAt       *time.Time              `json:"oldest_at"`
	NewestAt       *time.Time              `json:"newest_at"`
	Reports        int64                   `json:"reports"`
	ReportingUsers int64                   `json:"reporting_users"`
	Level          string                  `json:"level"`
	Kinds          []ClientHealthKindView  `json:"kinds"`
	Versions       []ClientHealthGroupView `json:"versions"`
	Hours          []ClientHealthHourView  `json:"hours"`
	TopErrors      []ClientHealthErrorView `json:"top_errors"`
}

// ClientHealthKindView is one client kind (v2.yaml ClientHealthKind).
type ClientHealthKindView struct {
	Kind           string `json:"kind"`
	Policy         string `json:"policy"`
	Reports        int64  `json:"reports"`
	ReportingUsers int64  `json:"reporting_users"`
}

// ClientHealthGroupView is one platform and app version of a kind.
type ClientHealthGroupView struct {
	Kind       string `json:"kind"`
	Platform   string `json:"platform"`
	AppVersion string `json:"app_version"`
	Reports    int64  `json:"reports"`
}

// ClientHealthHourView is one hour of the series, per kind.
type ClientHealthHourView struct {
	Start   time.Time `json:"start"`
	Web     int64     `json:"web"`
	Desktop int64     `json:"desktop"`
	Mobile  int64     `json:"mobile"`
}

// ClientHealthErrorView is one entry of the top error list.
type ClientHealthErrorView struct {
	Kind                   string    `json:"kind"`
	ErrorClass             string    `json:"error_class"`
	RouteTemplate          *string   `json:"route_template"`
	Reports                int64     `json:"reports"`
	LatestAt               time.Time `json:"latest_at"`
	LatestSupportReference *string   `json:"latest_support_reference"`
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func optionalTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}

// policies answers each kind's policy and the level, "unknown" when the
// section cannot be read.
func (h *Health) policies(ctx context.Context) (map[clienttelemetry.Kind]string, string) {
	out := map[clienttelemetry.Kind]string{}
	if h.cfg.Policy != nil {
		if policy, err := h.cfg.Policy(ctx); err == nil {
			for _, kind := range clienttelemetry.Kinds() {
				out[kind] = clienttelemetry.PolicyFor(policy, kind)
			}
			return out, policy.Level
		}
	}
	for _, kind := range clienttelemetry.Kinds() {
		out[kind] = PolicyUnknown
	}
	return out, PolicyUnknown
}

// hours is the dense series: one entry per hour of the last 24, the hour
// that holds now last, zero where no report fell.
func hours(now time.Time, rows []repos.ClientHealthHour) []ClientHealthHourView {
	last := now.UTC().Truncate(time.Hour)
	first := last.Add(-time.Duration(repos.ClientHealthHours-1) * time.Hour)
	out := make([]ClientHealthHourView, repos.ClientHealthHours)
	for i := range out {
		out[i].Start = first.Add(time.Duration(i) * time.Hour)
	}
	for _, row := range rows {
		i := int(row.Start.Sub(first) / time.Hour)
		if i < 0 || i >= len(out) {
			continue
		}
		switch clienttelemetry.Kind(row.Kind) {
		case clienttelemetry.KindWeb:
			out[i].Web += row.Reports
		case clienttelemetry.KindDesktop:
			out[i].Desktop += row.Reports
		case clienttelemetry.KindMobile:
			out[i].Mobile += row.Reports
		}
	}
	return out
}

// View turns the aggregates into the wire shape: every kind once, in the
// order web, desktop, mobile, with its policy.
func View(now time.Time, health repos.ClientHealth, policy map[clienttelemetry.Kind]string, level string) ClientHealthView {
	out := ClientHealthView{
		GeneratedAt: now.UTC(), OldestAt: optionalTime(health.Oldest), NewestAt: optionalTime(health.Newest),
		Reports: health.Reports, ReportingUsers: health.Users, Level: level,
		Kinds:     make([]ClientHealthKindView, 0, len(clienttelemetry.Kinds())),
		Versions:  make([]ClientHealthGroupView, 0, len(health.Groups)),
		Hours:     hours(now, health.Hours),
		TopErrors: make([]ClientHealthErrorView, 0, len(health.Errors)),
	}
	counts := map[string]repos.ClientHealthKindCount{}
	for _, kind := range health.Kinds {
		counts[kind.Kind] = kind
	}
	for _, kind := range clienttelemetry.Kinds() {
		count := counts[string(kind)]
		out.Kinds = append(out.Kinds, ClientHealthKindView{
			Kind: string(kind), Policy: policy[kind], Reports: count.Reports, ReportingUsers: count.Users,
		})
	}
	for _, group := range health.Groups {
		out.Versions = append(out.Versions, ClientHealthGroupView{
			Kind: group.Kind, Platform: group.Platform, AppVersion: group.AppVersion, Reports: group.Reports,
		})
	}
	for _, e := range health.Errors {
		out.TopErrors = append(out.TopErrors, ClientHealthErrorView{
			Kind: e.Kind, ErrorClass: e.ErrorClass, RouteTemplate: optional(e.Route), Reports: e.Reports,
			LatestAt: e.LatestAt, LatestSupportReference: optional(e.LatestSupportReference),
		})
	}
	return out
}

// Serve answers GET /console/security_signals/client_health.
func (h *Health) Serve(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.cfg.Store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the client health window is not available")
		return
	}
	now := h.now()
	health, err := h.cfg.Store.Read(r.Context(), now)
	if err != nil {
		slog.ErrorContext(r.Context(), "client health: the recent window could not be read", "err", err)
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the client health window could not be read")
		return
	}
	policy, level := h.policies(r.Context())
	writeJSON(w, http.StatusOK, View(now, health, policy, level))
}
