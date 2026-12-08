// Package cspreport reads a browser's content security policy report and
// builds its device.csp_violation signal (ADR-0058 §12 "Browser policy
// reports", story E9.9a). It holds only the parsing and the signal shape, so
// the public route (internal/api/v2/telemetry) and the no-content journey's
// producer (internal/securitysignal/signaltest) run the same code without the
// test helper depending on an API package.
//
// Only three members of a report are ever decoded: the effective directive,
// the blocked address and the disposition. The page address, the referrer,
// the sample and the original policy are not decoded at all, so no signal
// field can hold them. The directive must be one of Directives, and the
// blocked host one of the fixed keywords (inline, eval, data, blob, self) or
// a host name or address that passes the signal host grammar
// (securitysignal.Host). A value that fails is dropped and named, and the
// signal is built without it.
package cspreport

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Type is the signal type of a report.
const Type = "device.csp_violation"

// The labels of a CSP signal: the directive and the blocked host, each only
// after its check.
const (
	LabelDirective   = "directive:"
	LabelBlockedHost = "blocked_host:"
)

// The fields a report can drop, by the name the route's counter uses.
const (
	FieldDirective   = "directive"
	FieldBlockedHost = "blocked_host"
)

// The media types a report may arrive as.
const (
	MediaCSPReport   = "application/csp-report"
	MediaReportsJSON = "application/reports+json"
	MediaJSON        = "application/json"
)

// MaxEntries bounds the entries read from one Reporting API list.
const MaxEntries = 16

// Directives are the directive names a report may name.
var Directives = []string{
	"default-src", "script-src", "script-src-elem", "script-src-attr", "style-src", "style-src-elem",
	"style-src-attr", "img-src", "font-src", "connect-src", "media-src", "object-src", "frame-src",
	"child-src", "worker-src", "manifest-src", "base-uri", "form-action", "frame-ancestors",
	"navigate-to", "require-trusted-types-for", "trusted-types", "sandbox",
}

// keywords are the blocked-URI values that are no address.
var keywords = []string{"inline", "eval", "data", "blob", "self"}

// Violation is one report as the route reads it: the three members it
// keeps, before their checks.
type Violation struct {
	Directive   string
	BlockedURI  string
	Disposition string
}

type legacyBody struct {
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

// Parse reads the reports of a body of one of the three media types; ok is
// false for a body that is not a report.
func Parse(mediaType string, body []byte) ([]Violation, bool) {
	trimmed := strings.TrimLeft(string(body), " \t\r\n")
	if trimmed == "" {
		return nil, false
	}
	switch mediaType {
	case MediaCSPReport:
		return parseLegacy(body)
	case MediaReportsJSON:
		return parseReportingAPI(body)
	case MediaJSON:
		if trimmed[0] == '[' {
			return parseReportingAPI(body)
		}
		return parseLegacy(body)
	}
	return nil, false
}

func parseLegacy(body []byte) ([]Violation, bool) {
	var b legacyBody
	if err := json.Unmarshal(body, &b); err != nil || b.Report == nil {
		return nil, false
	}
	directive := b.Report.EffectiveDirective
	if directive == "" {
		// Older browsers send the violated directive with its sources.
		directive, _, _ = strings.Cut(strings.TrimSpace(b.Report.ViolatedDirective), " ")
	}
	return []Violation{{Directive: directive, BlockedURI: b.Report.BlockedURI, Disposition: b.Report.Disposition}}, true
}

func parseReportingAPI(body []byte) ([]Violation, bool) {
	var entries []reportingAPIEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, false
	}
	var out []Violation
	for _, e := range entries {
		if e.Type != "csp-violation" || e.Body == nil {
			continue
		}
		if len(out) == MaxEntries {
			break
		}
		out = append(out, Violation{Directive: e.Body.EffectiveDirective, BlockedURI: e.Body.BlockedURL, Disposition: e.Body.Disposition})
	}
	return out, len(out) > 0
}

// Directive answers the directive if it is one of Directives (case is
// ignored; the result is lower case).
func Directive(s string) (string, bool) {
	d := strings.ToLower(s)
	for _, known := range Directives {
		if d == known {
			return d, true
		}
	}
	return "", false
}

// BlockedHost answers the host of a blocked URI: a keyword (inline, eval,
// data, blob, self, also as a `data:` or `blob:` address), or the host of an
// http, https, ws or wss address after the signal host grammar. The path,
// the query and the port are never kept.
func BlockedHost(s string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(s))
	for _, k := range keywords {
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

// Signal is the signal of one report and the fields it dropped (FieldDirective,
// FieldBlockedHost).
func Signal(v Violation, clientKey string, at time.Time) (securitysignal.Input, []string) {
	in := securitysignal.Input{
		EventID: uuid.NewString(), Time: at.UTC(), Type: Type,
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
		if d, ok := Directive(v.Directive); ok {
			in.Labels = append(in.Labels, LabelDirective+d)
		} else {
			dropped = append(dropped, FieldDirective)
		}
	}
	if v.BlockedURI != "" {
		if host, ok := BlockedHost(v.BlockedURI); ok {
			in.Labels = append(in.Labels, LabelBlockedHost+host)
		} else {
			dropped = append(dropped, FieldBlockedHost)
		}
	}
	return in, dropped
}
