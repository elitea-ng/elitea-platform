package telemetry

// The content security policy report route (ADR-0058 §12 "Browser policy
// reports", story E9.9a):
//
//	POST /api/v2/telemetry/csp
//
// A browser posts a report here when a page breaks the site's content
// security policy. The route is open to anyone, so every byte is hostile:
//
//   - The answer is always 204 with no body, whatever happened (a valid, a
//     malformed, an oversize or a refused body alike), so the route tells a
//     caller nothing.
//   - The body is read to at most 8 KiB. A longer body is refused unread
//     past that bound; a declared length above it is refused unread.
//   - Two formats are parsed: the legacy `application/csp-report` object
//     (`csp-report` with `effective-directive`, `blocked-uri`,
//     `disposition`) and the Reporting API list (`application/reports+json`,
//     entries of type `csp-violation` with `effectiveDirective`,
//     `blockedURL`, `disposition`); `application/json` may carry either.
//     Only those three members are ever read: the page address, the
//     referrer, the sample and the original policy are not decoded at all,
//     so no signal field can hold them.
//   - The directive must be one of the CSP directive names (CSPDirectives),
//     and the blocked host one of the fixed keywords (inline, eval, data,
//     blob, self) or a host name or address that passes the signal host
//     grammar (securitysignal.Host). A value that fails is dropped and
//     counted, and the signal is stored without it.
//   - Each valid report becomes one device.csp_violation signal, origin
//     client, in the platform partition (no project), offered to the
//     request-path buffer's PRE-AUTHENTICATION budget: one aggregation entry
//     per client key per second, then the ledger row caps per key and per
//     prefix, then the coalescing window. A global cap per replica bounds
//     the reports one second can offer. The type is in no rule count
//     (securitysignal.Type.Uncounted and the rule for unauthenticated
//     client signals).
//
// No CORS header is set: a browser posts a report without credentials and
// reads no answer. The body is never logged and never echoed.

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// CSPPath is the route, relative to the /api/v2 group's prefix.
const CSPPath = "/telemetry/csp"

// MaxCSPBodyBytes bounds a report body.
const MaxCSPBodyBytes = 8 * 1024

// DefaultCSPReportsPerSecond is the global cap of the route: the reports one
// replica turns into signals in one second. Every further report is
// refused (route_cap) and answered 204.
const DefaultCSPReportsPerSecond = 50

// DefaultCSPReportsPerKeyPerSecond is one client key's share of the global
// cap: the reports of one key one replica admits in one second. Every
// further report of that key is refused (key_cap) before it can spend the
// global cap, so one source cannot crowd out every other browser.
const DefaultCSPReportsPerKeyPerSecond = 5

// maxCSPKeysPerSecond bounds the per-key table of one second. Keys past it
// share one bucket, so a spray of addresses cannot grow the table.
const maxCSPKeysPerSecond = 4096

// cspOverflowKey is the shared bucket of the keys past maxCSPKeysPerSecond
// (and of a report with no known client key).
const cspOverflowKey = "\x00overflow"

// maxCSPEntries bounds the entries of one Reporting API list.
const maxCSPEntries = 16

// TypeCSPViolation is the signal type of a report.
const TypeCSPViolation = "device.csp_violation"

// The labels of a CSP signal: the directive and the blocked host, each only
// after its check.
const (
	LabelDirective   = "directive:"
	LabelBlockedHost = "blocked_host:"
)

// The media types the route reads.
const (
	mediaCSPReport   = "application/csp-report"
	mediaReportsJSON = "application/reports+json"
	mediaJSON        = "application/json"
)

// CSPDirectives are the directive names a report may name.
var CSPDirectives = []string{
	"default-src", "script-src", "script-src-elem", "script-src-attr", "style-src", "style-src-elem",
	"style-src-attr", "img-src", "font-src", "connect-src", "media-src", "object-src", "frame-src",
	"child-src", "worker-src", "manifest-src", "base-uri", "form-action", "frame-ancestors",
	"navigate-to", "require-trusted-types-for", "trusted-types", "sandbox",
}

// cspKeywords are the blocked-URI values that are no address.
var cspKeywords = []string{"inline", "eval", "data", "blob", "self"}

// SignalBuffer is the request-path signal buffer (*securitysignal.Buffer).
type SignalBuffer interface {
	Offer(budget securitysignal.Budget, in securitysignal.Input) bool
}

// CSPConfig composes the CSP report handler.
type CSPConfig struct {
	// Signals receives each report's signal. Nil reads and counts reports
	// and offers nothing.
	Signals SignalBuffer
	// ClientKey resolves the caller's client key through the trusted proxy
	// list; nil, or an unknown address, offers the signal without one.
	ClientKey func(*http.Request) (string, bool)
	// ReportsPerSecond is the global cap; zero is the default.
	ReportsPerSecond int
	// ReportsPerKeyPerSecond is one client key's share; zero is the default.
	ReportsPerKeyPerSecond int
	// Now is the clock; nil is time.Now. Tests only.
	Now func() time.Time
}

// CSPHandler serves the route.
type CSPHandler struct {
	cfg   CSPConfig
	now   func() time.Time
	stats cspStats

	mu     sync.Mutex
	second int64
	used   int
	perKey map[string]int
}

// NewCSP builds the handler.
func NewCSP(cfg CSPConfig) *CSPHandler {
	if cfg.ReportsPerSecond <= 0 {
		cfg.ReportsPerSecond = DefaultCSPReportsPerSecond
	}
	if cfg.ReportsPerKeyPerSecond <= 0 {
		cfg.ReportsPerKeyPerSecond = DefaultCSPReportsPerKeyPerSecond
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &CSPHandler{cfg: cfg, now: now}
}

// Stats answers what the handler counted.
func (h *CSPHandler) Stats() CSPStats { return h.stats.snapshot() }

// CSPViolation is one report as the route reads it: the three members it
// keeps, before their checks.
type CSPViolation struct {
	Directive   string
	BlockedURI  string
	Disposition string
}

type legacyCSPBody struct {
	Report *struct {
		EffectiveDirective string `json:"effective-directive"`
		ViolatedDirective  string `json:"violated-directive"`
		BlockedURI         string `json:"blocked-uri"`
		Disposition        string `json:"disposition"`
	} `json:"csp-report"`
}

type reportingAPIEntry struct {
	Type string `json:"type"`
	Body *struct {
		EffectiveDirective string `json:"effectiveDirective"`
		BlockedURL         string `json:"blockedURL"`
		Disposition        string `json:"disposition"`
	} `json:"body"`
}

// ParseCSPReports reads the reports of a body of one of the three media
// types; ok is false for a body that is not a report.
func ParseCSPReports(mediaType string, body []byte) ([]CSPViolation, bool) {
	trimmed := strings.TrimLeft(string(body), " \t\r\n")
	if trimmed == "" {
		return nil, false
	}
	switch mediaType {
	case mediaCSPReport:
		return parseLegacy(body)
	case mediaReportsJSON:
		return parseReportingAPI(body)
	case mediaJSON:
		if trimmed[0] == '[' {
			return parseReportingAPI(body)
		}
		return parseLegacy(body)
	}
	return nil, false
}

func parseLegacy(body []byte) ([]CSPViolation, bool) {
	var b legacyCSPBody
	if err := json.Unmarshal(body, &b); err != nil || b.Report == nil {
		return nil, false
	}
	directive := b.Report.EffectiveDirective
	if directive == "" {
		// Older browsers send the violated directive with its sources.
		directive, _, _ = strings.Cut(strings.TrimSpace(b.Report.ViolatedDirective), " ")
	}
	return []CSPViolation{{Directive: directive, BlockedURI: b.Report.BlockedURI, Disposition: b.Report.Disposition}}, true
}

func parseReportingAPI(body []byte) ([]CSPViolation, bool) {
	var entries []reportingAPIEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, false
	}
	var out []CSPViolation
	for _, e := range entries {
		if e.Type != "csp-violation" || e.Body == nil {
			continue
		}
		if len(out) == maxCSPEntries {
			break
		}
		out = append(out, CSPViolation{Directive: e.Body.EffectiveDirective, BlockedURI: e.Body.BlockedURL, Disposition: e.Body.Disposition})
	}
	return out, len(out) > 0
}

// CSPDirective answers the directive if it is one of CSPDirectives (case is
// ignored; the result is lower case).
func CSPDirective(s string) (string, bool) {
	d := strings.ToLower(s)
	for _, known := range CSPDirectives {
		if d == known {
			return d, true
		}
	}
	return "", false
}

// CSPBlockedHost answers the host of a blocked URI: a keyword (inline,
// eval, data, blob, self, also as a `data:` or `blob:` address), or the
// host of an http, https, ws or wss address after the signal host grammar.
// The path, the query and the port are never kept.
func CSPBlockedHost(s string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(s))
	for _, k := range cspKeywords {
		if v == k || v == "'"+k+"'" {
			return k, true
		}
	}
	if scheme, _, ok := strings.Cut(v, ":"); ok && (scheme == "data" || scheme == "blob") {
		return scheme, true
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return "", false
	}
	return securitysignal.Host(u.Hostname())
}

// CSPSignal is the signal of one report and the fields it dropped (by
// field name: directive, blocked_host).
func CSPSignal(v CSPViolation, clientKey string, at time.Time) (securitysignal.Input, []string) {
	in := securitysignal.Input{
		EventID: uuid.NewString(), Time: at.UTC(), Type: TypeCSPViolation,
		Disposition: securitysignal.DispositionBlocked,
		Origin:      securitysignal.OriginClient,
		Actor:       securitysignal.InputActor{Type: "unknown", Role: "subject"},
		ClientKey:   clientKey,
	}
	if strings.EqualFold(strings.TrimSpace(v.Disposition), "report") {
		// A report-only policy did not block it.
		in.Disposition = securitysignal.DispositionObserved
	}
	var dropped []string
	if v.Directive != "" {
		if d, ok := CSPDirective(v.Directive); ok {
			in.Labels = append(in.Labels, LabelDirective+d)
		} else {
			dropped = append(dropped, CSPFieldDirective)
		}
	}
	if v.BlockedURI != "" {
		if host, ok := CSPBlockedHost(v.BlockedURI); ok {
			in.Labels = append(in.Labels, LabelBlockedHost+host)
		} else {
			dropped = append(dropped, CSPFieldBlockedHost)
		}
	}
	return in, dropped
}

// takeCap charges n reports of clientKey to that key's share of the current
// second, then to the global cap, and answers how many the key's share and
// the global cap admit. The key's share is spent first, so one key cannot
// spend the global cap.
func (h *CSPHandler) takeCap(clientKey string, n int) (allowed, keyCapped int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sec := h.now().Unix()
	if sec != h.second || h.perKey == nil {
		h.second, h.used, h.perKey = sec, 0, map[string]int{}
	}
	key := clientKey
	if _, seen := h.perKey[key]; key == "" || (!seen && len(h.perKey) >= maxCSPKeysPerSecond) {
		key = cspOverflowKey
	}
	byKey := min(n, max(h.cfg.ReportsPerKeyPerSecond-h.perKey[key], 0))
	h.perKey[key] += byKey
	allowed = min(byKey, max(h.cfg.ReportsPerSecond-h.used, 0))
	h.used += allowed
	return allowed, n - byKey
}

func noContent(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// Report serves POST /api/v2/telemetry/csp. It always answers 204.
func (h *CSPHandler) Report(w http.ResponseWriter, r *http.Request) {
	defer noContent(w)
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (media != mediaCSPReport && media != mediaReportsJSON && media != mediaJSON) {
		h.stats.refuse(r.Context(), CSPRefuseMediaType)
		return
	}
	if r.ContentLength > MaxCSPBodyBytes {
		h.stats.refuse(r.Context(), CSPRefuseTooLarge)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxCSPBodyBytes+1))
	if err != nil {
		h.stats.refuse(r.Context(), CSPRefuseMalformed)
		return
	}
	if len(raw) > MaxCSPBodyBytes {
		h.stats.refuse(r.Context(), CSPRefuseTooLarge)
		return
	}
	reports, ok := ParseCSPReports(media, raw)
	if !ok {
		h.stats.refuse(r.Context(), CSPRefuseMalformed)
		return
	}
	clientKey := ""
	if h.cfg.ClientKey != nil {
		if key, known := h.cfg.ClientKey(r); known {
			clientKey = key
		}
	}
	allowed, keyCapped := h.takeCap(clientKey, len(reports))
	for range keyCapped {
		h.stats.refuse(r.Context(), CSPRefuseKeyCap)
	}
	for range len(reports) - keyCapped - allowed {
		h.stats.refuse(r.Context(), CSPRefuseRouteCap)
	}
	at := h.now()
	for _, report := range reports[:allowed] {
		in, dropped := CSPSignal(report, clientKey, at)
		h.stats.accept(r.Context(), dropped)
		if h.cfg.Signals != nil {
			h.cfg.Signals.Offer(securitysignal.BudgetPreAuth, in)
		}
	}
}
