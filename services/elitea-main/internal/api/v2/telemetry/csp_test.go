package telemetry_test

// The CSP report route (ADR-0058 E9.9a): both report formats, the field
// grammars, the 204 answer whatever happened, the 8 KiB read bound and the
// global cap.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/cspreport"
)

// recordingBuffer is the test signal buffer.
type recordingBuffer struct {
	mu      sync.Mutex
	budgets []securitysignal.Budget
	inputs  []securitysignal.Input
}

func (b *recordingBuffer) Offer(budget securitysignal.Budget, in securitysignal.Input) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.budgets = append(b.budgets, budget)
	b.inputs = append(b.inputs, in)
	return true
}

func (b *recordingBuffer) offered() []securitysignal.Input {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.inputs)
}

// The markers of the fields the route must never read.
const (
	pageMarker     = "PAGEMARKER7"
	referrerMarker = "REFERRERMARKER7"
	sampleMarker   = "SAMPLEMARKER7"
	policyMarker   = "POLICYMARKER7"
)

func legacyBody(directive, blocked, disposition string) string {
	body, _ := json.Marshal(map[string]any{"csp-report": map[string]any{
		"document-uri":        "https://app.example.com/chat/" + pageMarker + "?token=" + pageMarker,
		"referrer":            "https://elsewhere.example.com/?q=" + referrerMarker,
		"script-sample":       sampleMarker,
		"original-policy":     "default-src 'self'; report-uri /x " + policyMarker,
		"effective-directive": directive,
		"violated-directive":  directive + " 'self'",
		"blocked-uri":         blocked,
		"disposition":         disposition,
		"status-code":         200,
	}})
	return string(body)
}

func reportingBody(directive, blocked, disposition string) string {
	body, _ := json.Marshal([]map[string]any{{
		"type": "csp-violation", "age": 10, "url": "https://app.example.com/chat?x=" + pageMarker,
		"user_agent": "test",
		"body": map[string]any{
			"documentURL":        "https://app.example.com/chat?x=" + pageMarker,
			"referrer":           "https://elsewhere.example.com/?q=" + referrerMarker,
			"sample":             sampleMarker,
			"originalPolicy":     "default-src 'self' " + policyMarker,
			"effectiveDirective": directive,
			"blockedURL":         blocked,
			"disposition":        disposition,
			"statusCode":         200,
		},
	}})
	return string(body)
}

func postCSP(t *testing.T, h *telemetry.CSPHandler, contentType string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v2/telemetry/csp", body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.Report(rec, req)
	return rec
}

func labelValue(in securitysignal.Input, prefix string) (string, bool) {
	for _, l := range in.Labels {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v, true
		}
	}
	return "", false
}

func assertNoMarker(t *testing.T, in securitysignal.Input) {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{pageMarker, referrerMarker, sampleMarker, policyMarker, "?", "token="} {
		if strings.Contains(string(raw), m) {
			t.Fatalf("the signal holds %q: %s", m, raw)
		}
	}
}

func TestAPostedReportGivesOneSignalWithTheDirectiveAndTheBlockedHost(t *testing.T) {
	for _, c := range []struct {
		name, contentType, body string
		disposition             securitysignal.Disposition
	}{
		{"legacy csp-report", "application/csp-report", legacyBody("script-src-elem", "https://cdn.example.com:8443/lib.js?v="+pageMarker, "enforce"), securitysignal.DispositionBlocked},
		{"reporting api", "application/reports+json", reportingBody("script-src-elem", "https://cdn.example.com/lib.js?v="+pageMarker, "report"), securitysignal.DispositionObserved},
		{"legacy as json", "application/json; charset=utf-8", legacyBody("script-src-elem", "https://cdn.example.com/lib.js", "enforce"), securitysignal.DispositionBlocked},
		{"reporting api as json", "application/json", reportingBody("script-src-elem", "https://cdn.example.com/lib.js", "enforce"), securitysignal.DispositionBlocked},
	} {
		t.Run(c.name, func(t *testing.T) {
			buf := &recordingBuffer{}
			h := telemetry.NewCSP(telemetry.CSPConfig{Signals: buf, ClientKey: func(*http.Request) (string, bool) { return "203.0.113.7", true }})
			rec := postCSP(t, h, c.contentType, strings.NewReader(c.body))
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Fatalf("answer %d %q, want 204 with no body", rec.Code, rec.Body.String())
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("the route set a CORS header")
			}
			got := buf.offered()
			if len(got) != 1 {
				t.Fatalf("%d signals, want 1", len(got))
			}
			in := got[0]
			if in.Type != cspreport.Type || in.Origin != securitysignal.OriginClient || !in.ProjectID.IsZero() ||
				in.Disposition != c.disposition || in.ClientKey != "203.0.113.7" || in.Actor.Type != "unknown" {
				t.Fatalf("signal %+v", in)
			}
			if buf.budgets[0] != securitysignal.BudgetPreAuth {
				t.Fatalf("offered to budget %d, want the pre-authentication budget", buf.budgets[0])
			}
			if d, _ := labelValue(in, cspreport.LabelDirective); d != "script-src-elem" {
				t.Fatalf("directive %q", d)
			}
			if host, _ := labelValue(in, cspreport.LabelBlockedHost); host != "cdn.example.com" {
				t.Fatalf("blocked host %q", host)
			}
			assertNoMarker(t, in)
			if s := h.Stats(); s.Accepted != 1 || len(s.Dropped) != 0 {
				t.Fatalf("stats %+v", s)
			}
		})
	}
}

func TestAForgedDirectiveOrAHostileHostIsDroppedAndCounted(t *testing.T) {
	cases := []struct {
		name, directive, blocked string
		wantDirective, wantHost  string
		dropped                  string
	}{
		{"forged directive", "script-src|cs1=evil", "https://cdn.example.com/a.js", "", "cdn.example.com", telemetry.CSPFieldDirective},
		{"unknown directive", "exfil-src", "inline", "", "inline", telemetry.CSPFieldDirective},
		{"directive with a line break", "script-src\nCEF:0|x", "eval", "", "eval", telemetry.CSPFieldDirective},
		{"host with a pipe", "img-src", "https://cdn|x.example.com/a.png", "img-src", "", telemetry.CSPFieldBlockedHost},
		{"host with an equals sign", "img-src", "https://cdn=x.example.com/a.png", "img-src", "", telemetry.CSPFieldBlockedHost},
		{"host with a line break", "img-src", "https://cdn\nx.example.com/a.png", "img-src", "", telemetry.CSPFieldBlockedHost},
		{"not an address", "img-src", "javascript:alert(1)", "img-src", "", telemetry.CSPFieldBlockedHost},
		{"a keyword", "script-src", "'eval'", "script-src", "eval", ""},
		{"a data address", "img-src", "data:image/png;base64,AAAA", "img-src", "data", ""},
		{"an IPv6 literal", "connect-src", "wss://[2001:db8::1]:9000/ws", "connect-src", "2001:db8::1", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, format := range []struct{ contentType, body string }{
				{"application/csp-report", legacyBody(c.directive, c.blocked, "enforce")},
				{"application/reports+json", reportingBody(c.directive, c.blocked, "enforce")},
			} {
				buf := &recordingBuffer{}
				h := telemetry.NewCSP(telemetry.CSPConfig{Signals: buf})
				if rec := postCSP(t, h, format.contentType, strings.NewReader(format.body)); rec.Code != http.StatusNoContent {
					t.Fatalf("%s: answer %d", format.contentType, rec.Code)
				}
				got := buf.offered()
				if len(got) != 1 {
					t.Fatalf("%s: %d signals, want 1 (the signal is kept without the field)", format.contentType, len(got))
				}
				d, hasD := labelValue(got[0], cspreport.LabelDirective)
				host, hasH := labelValue(got[0], cspreport.LabelBlockedHost)
				if d != c.wantDirective || hasD != (c.wantDirective != "") || host != c.wantHost || hasH != (c.wantHost != "") {
					t.Fatalf("%s: directive %q host %q, want %q %q", format.contentType, d, host, c.wantDirective, c.wantHost)
				}
				for _, l := range got[0].Labels {
					if strings.ContainsAny(l, "|=\r\n") {
						t.Fatalf("%s: a label holds an export separator: %q", format.contentType, l)
					}
				}
				s := h.Stats()
				if c.dropped == "" && len(s.Dropped) != 0 || c.dropped != "" && s.Dropped[c.dropped] != 1 {
					t.Fatalf("%s: dropped %v, want %q counted once", format.contentType, s.Dropped, c.dropped)
				}
			}
		})
	}
}

// countingReader serves an endless body and counts what was read.
type countingReader struct{ read int }

func (r *countingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	r.read += len(p)
	return len(p), nil
}

func TestTheRouteAnswers204ForAMalformedAnOversizeAndAValidBody(t *testing.T) {
	buf := &recordingBuffer{}
	h := telemetry.NewCSP(telemetry.CSPConfig{Signals: buf})
	for _, c := range []struct {
		name, contentType, body string
	}{
		{"malformed", "application/csp-report", "{not json"},
		{"empty", "application/csp-report", ""},
		{"no report member", "application/csp-report", `{"other": {}}`},
		{"a list with no csp entry", "application/reports+json", `[{"type":"deprecation","body":{}}]`},
		{"another media type", "text/plain", legacyBody("script-src", "inline", "enforce")},
		{"no media type", "", legacyBody("script-src", "inline", "enforce")},
		{"oversize", "application/csp-report", `{"csp-report":{"effective-directive":"script-src","x":"` + strings.Repeat("a", telemetry.MaxCSPBodyBytes) + `"}}`},
	} {
		if rec := postCSP(t, h, c.contentType, strings.NewReader(c.body)); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("%s: answer %d %q, want 204 with no body", c.name, rec.Code, rec.Body.String())
		}
	}
	if got := buf.offered(); len(got) != 0 {
		t.Fatalf("%d signals from bodies that are no valid report", len(got))
	}
	if rec := postCSP(t, h, "application/csp-report", strings.NewReader(legacyBody("script-src", "inline", "enforce"))); rec.Code != http.StatusNoContent {
		t.Fatalf("valid: answer %d", rec.Code)
	}
	if got := buf.offered(); len(got) != 1 {
		t.Fatalf("%d signals from a valid report, want 1", len(got))
	}
	s := h.Stats()
	if s.Refused[telemetry.CSPRefuseMalformed] != 4 || s.Refused[telemetry.CSPRefuseMediaType] != 2 || s.Refused[telemetry.CSPRefuseTooLarge] != 1 {
		t.Fatalf("refused %v", s.Refused)
	}

	// An endless body with no declared length is read to the bound (and
	// one byte that tells it is over), never further.
	endless := &countingReader{}
	req := httptest.NewRequest(http.MethodPost, "/api/v2/telemetry/csp", endless)
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/csp-report")
	rec := httptest.NewRecorder()
	h.Report(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("endless: answer %d", rec.Code)
	}
	if endless.read > telemetry.MaxCSPBodyBytes+512 {
		t.Fatalf("read %d bytes of an endless body, want at most the 8 KiB bound", endless.read)
	}
	// A declared length above the bound is not read at all.
	declared := &countingReader{}
	req = httptest.NewRequest(http.MethodPost, "/api/v2/telemetry/csp", declared)
	req.ContentLength = telemetry.MaxCSPBodyBytes + 1
	req.Header.Set("Content-Type", "application/csp-report")
	h.Report(httptest.NewRecorder(), req)
	if declared.read != 0 {
		t.Fatalf("read %d bytes of a body declared over the bound", declared.read)
	}
}

// postCSPAs posts one legacy report as the client key `key` (the test's
// ClientKey resolver reads it from X-Test-Client-Key).
func postCSPAs(t *testing.T, h *telemetry.CSPHandler, key string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v2/telemetry/csp",
		strings.NewReader(legacyBody("script-src", "inline", "enforce")))
	req.Header.Set("Content-Type", "application/csp-report")
	req.Header.Set("X-Test-Client-Key", key)
	h.Report(httptest.NewRecorder(), req)
}

func testClientKey(r *http.Request) (string, bool) {
	key := r.Header.Get("X-Test-Client-Key")
	return key, key != ""
}

func TestTheGlobalCapBoundsTheSignalsOfOneSecond(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	buf := &recordingBuffer{}
	h := telemetry.NewCSP(telemetry.CSPConfig{
		Signals: buf, ReportsPerSecond: 5, ReportsPerKeyPerSecond: 2, ClientKey: testClientKey,
		Now: func() time.Time { return now },
	})
	// Ten keys, two reports each: the keys' shares admit 20, the global cap 5.
	for i := range 10 {
		for range 2 {
			postCSPAs(t, h, fmt.Sprintf("203.0.113.%d", i))
		}
	}
	if got := len(buf.offered()); got != 5 {
		t.Fatalf("%d signals in one second, want the cap of 5", got)
	}
	now = now.Add(time.Second)
	postCSPAs(t, h, "203.0.113.1")
	if got := len(buf.offered()); got != 6 {
		t.Fatalf("%d signals after the next second began, want 6", got)
	}
	if s := h.Stats(); s.Refused[telemetry.CSPRefuseRouteCap] != 15 || s.Refused[telemetry.CSPRefuseKeyCap] != 0 {
		t.Fatalf("refused %v, want 15 over the global cap and none over a key's share", s.Refused)
	}
}

// One key that floods spends only its own share: the global cap still
// admits the other browsers' reports in the same second.
func TestOneKeyCannotSpendTheGlobalCap(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	buf := &recordingBuffer{}
	h := telemetry.NewCSP(telemetry.CSPConfig{
		Signals: buf, ReportsPerSecond: 10, ReportsPerKeyPerSecond: 3, ClientKey: testClientKey,
		Now: func() time.Time { return now },
	})
	for range 100 {
		postCSPAs(t, h, "198.51.100.66")
	}
	for i := range 5 {
		postCSPAs(t, h, fmt.Sprintf("203.0.113.%d", i))
	}
	if got := len(buf.offered()); got != 3+5 {
		t.Fatalf("%d signals, want the flooding key's 3 and the other five browsers' 5", got)
	}
	s := h.Stats()
	if s.Refused[telemetry.CSPRefuseKeyCap] != 97 || s.Refused[telemetry.CSPRefuseRouteCap] != 0 {
		t.Fatalf("refused %v, want 97 over the key's share and none over the global cap", s.Refused)
	}
}
