package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The fixed bounds of a report (ADR-0058 decision 12), in bytes; the client
// scrubber cuts to the same ones (TELEMETRY_BOUNDS in libs/ts/client-core).
const (
	MaxBodyBytes       = 16 << 10
	MaxMessageBytes    = 1 << 10
	MaxStackBytes      = 8 << 10
	MaxBreadcrumbs     = 20
	MaxErrorClassBytes = 128
	MaxVersionBytes    = 64
)

// The breadcrumb types a report may carry.
const (
	BreadcrumbNavigation = "navigation"
	BreadcrumbRequest    = "request"
	BreadcrumbLifecycle  = "lifecycle"
	BreadcrumbError      = "error"
)

// The reasons a field is dropped: the only label of the dropped-field
// counter.
const (
	DropTooLong          = "too_long"
	DropNotRouteTemplate = "not_route_template"
	DropBreadcrumbType   = "breadcrumb_type"
	DropBreadcrumbExcess = "breadcrumb_excess"
	DropInvalid          = "invalid"
	DropSecret           = "secret"
)

// DropReasons lists every reason, for the counter's documentation and tests.
func DropReasons() []string {
	return []string{DropTooLong, DropNotRouteTemplate, DropBreadcrumbType, DropBreadcrumbExcess, DropInvalid, DropSecret}
}

// Report is a report as the sink receives it: validated and scrubbed. A field
// that failed a check is absent (an optional field) or empty (a required
// one); nothing in it is the client's text unchecked.
type Report struct {
	ErrorClass       string       `json:"error_class"`
	Message          string       `json:"message"`
	Stack            string       `json:"stack,omitempty"`
	AppVersion       string       `json:"app_version"`
	Platform         string       `json:"platform"`
	OSVersion        string       `json:"os_version,omitempty"`
	Route            string       `json:"route,omitempty"`
	SupportReference string       `json:"support_reference,omitempty"`
	Breadcrumbs      []Breadcrumb `json:"breadcrumbs,omitempty"`
	// Level is the level the client reported (errors when absent).
	Level string `json:"level"`
}

// Breadcrumb is one allowlisted breadcrumb: what happened before the error,
// never what was said.
type Breadcrumb struct {
	Type   string `json:"type"`
	At     string `json:"at,omitempty"`
	Route  string `json:"route,omitempty"`
	Method string `json:"method,omitempty"`
	Status int    `json:"status,omitempty"`
	Code   string `json:"code,omitempty"`
}

// outcome is what processing one report did, for the counters and the
// answer.
type outcome struct {
	scrubbed int
	dropped  map[string]int
}

func (o *outcome) drop(reason string) {
	if o.dropped == nil {
		o.dropped = map[string]int{}
	}
	o.dropped[reason]++
}

func (o *outcome) droppedTotal() int {
	total := 0
	for _, n := range o.dropped {
		total += n
	}
	return total
}

var (
	platformGrammar  = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	referenceGrammar = regexp.MustCompile(`^[0-9a-f]{32}$`)
	isoTimeGrammar   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d{1,9})?)?(?:Z|[+-]\d{2}:\d{2})$`)
	codeGrammar      = regexp.MustCompile(`^[a-z0-9_.]{1,64}$`)
	methods          = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}
	breadcrumbTypes  = map[string]bool{BreadcrumbNavigation: true, BreadcrumbRequest: true, BreadcrumbLifecycle: true, BreadcrumbError: true}
)

// errInvalid is a body that is not a report: not one JSON object, a required
// field absent or not a string, or a level outside the levels. It never
// quotes the body.
var errInvalid = errors.New("telemetry: the body is not a report")

// decodeObject reads one JSON object of raw members, and nothing after it.
func decodeObject(raw []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var fields map[string]json.RawMessage
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		return nil, errInvalid
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errInvalid
	}
	return fields, nil
}

// stringOf answers a member as a string: present reports whether the member
// is there at all, ok whether it is a JSON string. JSON null is not a string
// (json.Unmarshal would read it as "" without an error).
func stringOf(fields map[string]json.RawMessage, name string) (value string, present, ok bool) {
	raw, present := fields[name]
	if !present {
		return "", false, false
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", true, false
	}
	if err := json.Unmarshal(raw, &value); err != nil || !utf8.ValidString(value) {
		return "", true, false
	}
	return value, true, true
}

// parseReport validates the body and answers the report after the server's
// checks: validate first (the shape, the required fields, the level), then
// bound, scrub and check each field. A field that fails is dropped and
// counted and the report is kept; only a body that is not a report at all is
// refused.
func parseReport(raw []byte, routes *RouteTable) (Report, outcome, error) {
	var out outcome
	fields, err := decodeObject(raw)
	if err != nil {
		return Report{}, out, err
	}
	required := map[string]string{}
	for _, name := range []string{"error_class", "message", "app_version", "platform"} {
		value, _, ok := stringOf(fields, name)
		if !ok {
			return Report{}, out, errInvalid
		}
		required[name] = value
	}
	level := platformconfig.TelemetryLevelErrors
	if value, present, ok := stringOf(fields, "level"); present {
		if !ok || !platformconfig.ValidTelemetryLevel(value) {
			return Report{}, out, errInvalid
		}
		level = value
	}

	report := Report{Level: level}
	report.ErrorClass = out.requiredText(required["error_class"], MaxErrorClassBytes)
	report.Message = out.requiredText(required["message"], MaxMessageBytes)
	report.AppVersion = out.requiredText(required["app_version"], MaxVersionBytes)
	if platform := required["platform"]; platformGrammar.MatchString(platform) {
		report.Platform = platform
	} else {
		report.Platform = "unknown"
		out.drop(DropInvalid)
	}
	report.Stack = out.optionalText(fields, "stack", MaxStackBytes)
	report.OSVersion = out.optionalText(fields, "os_version", MaxVersionBytes)
	if value, present, ok := stringOf(fields, "route"); present {
		report.Route = out.pageRoute(value, ok)
	}
	if value, present, ok := stringOf(fields, "support_reference"); present {
		if ok && referenceGrammar.MatchString(value) {
			report.SupportReference = value
		} else {
			out.drop(DropInvalid)
		}
	}
	if raw, present := fields["breadcrumbs"]; present {
		report.Breadcrumbs = out.breadcrumbs(raw, routes)
	}
	return report, out, nil
}

// text bounds and scrubs one free-text field: over its bound it is dropped
// (empty), never cut; a value that still holds a secret after the text rules
// is dropped.
func (o *outcome) text(value string, limit int) string {
	if value == "" {
		return ""
	}
	if len(value) > limit {
		o.drop(DropTooLong)
		return ""
	}
	scrubbed := scrubText(value)
	if scrubbed != value {
		o.scrubbed++
	}
	if holdsSecret(scrubbed) {
		o.drop(DropSecret)
		return ""
	}
	return scrubbed
}

// requiredText is text for a required field: a value the server drops (over
// its bound, or still holding a secret) becomes the marker [redacted], so the
// sink never mistakes a dropped field for one the client sent empty. The
// client may send message and app_version empty (scrub.ts fills them so).
func (o *outcome) requiredText(value string, limit int) string {
	kept := o.text(value, limit)
	if kept == "" && value != "" {
		return markerRedacted
	}
	return kept
}

func (o *outcome) optionalText(fields map[string]json.RawMessage, name string, limit int) string {
	value, present, ok := stringOf(fields, name)
	if !present {
		return ""
	}
	if !ok {
		o.drop(DropInvalid)
		return ""
	}
	return o.text(value, limit)
}

// pageRoute keeps a page route only when it is template-shaped.
func (o *outcome) pageRoute(value string, ok bool) string {
	switch {
	case !ok:
		o.drop(DropInvalid)
	case len(value) > maxRouteBytes:
		o.drop(DropTooLong)
	case !TemplateShaped(value):
		o.drop(DropNotRouteTemplate)
	default:
		return value
	}
	return ""
}

// apiRoute keeps a request breadcrumb's route only when it is one of Main's
// route templates.
func (o *outcome) apiRoute(value string, ok bool, routes *RouteTable) string {
	switch {
	case !ok:
		o.drop(DropInvalid)
	case len(value) > maxRouteBytes:
		o.drop(DropTooLong)
	case !routes.Has(value):
		o.drop(DropNotRouteTemplate)
	default:
		return value
	}
	return ""
}

// breadcrumbs keeps the newest MaxBreadcrumbs breadcrumbs of an allowlisted
// type, each with its valid fields only.
func (o *outcome) breadcrumbs(raw json.RawMessage, routes *RouteTable) []Breadcrumb {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		o.drop(DropInvalid)
		return nil
	}
	if len(items) > MaxBreadcrumbs {
		for range len(items) - MaxBreadcrumbs {
			o.drop(DropBreadcrumbExcess)
		}
		items = items[len(items)-MaxBreadcrumbs:]
	}
	kept := make([]Breadcrumb, 0, len(items))
	for _, item := range items {
		if crumb, ok := o.breadcrumb(item, routes); ok {
			kept = append(kept, crumb)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

func (o *outcome) breadcrumb(raw json.RawMessage, routes *RouteTable) (Breadcrumb, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		o.drop(DropInvalid)
		return Breadcrumb{}, false
	}
	kind, _, ok := stringOf(fields, "type")
	if !ok || !breadcrumbTypes[kind] {
		o.drop(DropBreadcrumbType)
		return Breadcrumb{}, false
	}
	crumb := Breadcrumb{Type: kind}
	if value, present, ok := stringOf(fields, "at"); present {
		if ok && isoTimeGrammar.MatchString(value) {
			crumb.At = value
		} else {
			o.drop(DropInvalid)
		}
	}
	if value, present, ok := stringOf(fields, "route"); present {
		if kind == BreadcrumbRequest {
			crumb.Route = o.apiRoute(value, ok, routes)
		} else {
			crumb.Route = o.pageRoute(value, ok)
		}
	}
	if value, present, ok := stringOf(fields, "method"); present {
		if ok && methods[value] {
			crumb.Method = value
		} else {
			o.drop(DropInvalid)
		}
	}
	if raw, present := fields["status"]; present {
		var status int
		if err := json.Unmarshal(raw, &status); err == nil && status >= 100 && status <= 599 {
			crumb.Status = status
		} else {
			o.drop(DropInvalid)
		}
	}
	if value, present, ok := stringOf(fields, "code"); present {
		if ok && codeGrammar.MatchString(value) {
			crumb.Code = value
		} else {
			o.drop(DropInvalid)
		}
	}
	return crumb, true
}
