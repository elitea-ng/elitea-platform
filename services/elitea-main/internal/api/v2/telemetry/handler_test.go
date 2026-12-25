package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/clienttelemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// recordingSink is the test sink.
type recordingSink struct {
	mu       sync.Mutex
	received []telemetry.Received
}

func (s *recordingSink) Accept(_ context.Context, received telemetry.Received) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.received = append(s.received, received)
}

func (s *recordingSink) all() []telemetry.Received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]telemetry.Received(nil), s.received...)
}

func (s *recordingSink) last(t *testing.T) telemetry.Report {
	t.Helper()
	all := s.all()
	if len(all) == 0 {
		t.Fatal("the sink received nothing")
	}
	return all[len(all)-1].Report
}

// fakeClock is a settable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fixedAddress string

func (a fixedAddress) Resolve(*http.Request) (string, bool) { return string(a), a != "" }

// The callers.
var (
	webUser = auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", Email: "u@example.test", CredentialKind: auth.CredentialKindSession}
	macUser = auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000070", Email: "u@example.test", CredentialKind: auth.CredentialKindNative,
		NativeClientID: "ai.elitea.desktop", NativePlatform: "macos"}
	patUser = auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000071", AuthType: "token", CredentialKind: auth.CredentialKindToken}
)

func openPolicy() platformconfig.ClientTelemetryPolicy {
	return platformconfig.ClientTelemetryPolicy{
		Web: platformconfig.TelemetryDefaultOn, Desktop: platformconfig.TelemetryDefaultOff,
		Mobile: platformconfig.TelemetryRequired, Level: platformconfig.TelemetryLevelErrors,
	}
}

type harness struct {
	handler *telemetry.Handler
	sink    *recordingSink
	clock   *fakeClock
	policy  platformconfig.ClientTelemetryPolicy
	readErr error
}

func newHarness(t *testing.T, mutate ...func(*telemetry.Config)) *harness {
	t.Helper()
	h := &harness{sink: &recordingSink{}, clock: &fakeClock{now: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}, policy: openPolicy()}
	cfg := telemetry.Config{
		Policy: func(context.Context) (platformconfig.ClientTelemetryPolicy, error) { return h.policy, h.readErr },
		Sink:   h.sink,
		Routes: telemetry.NewStaticRouteTable("/api/v2/chat/{conversationID}", "/api/v2/agents/{agentID}", "/api/v2/elitea_core/platform_settings"),
		Now:    h.clock.Now,
	}
	for _, m := range mutate {
		m(&cfg)
	}
	h.handler = telemetry.New(cfg)
	return h
}

func (h *harness) post(user *auth.User, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/v2"+telemetry.Path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if user != nil {
		request = request.WithContext(auth.ContextWithUser(request.Context(), *user))
	}
	recorder := httptest.NewRecorder()
	h.handler.Report(recorder, request)
	return recorder
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func baseReport() map[string]any {
	return map[string]any{
		"error_class": "TypeError",
		"message":     "Cannot read properties of undefined",
		"app_version": "1.4.0",
		"platform":    "web",
	}
}

func with(report map[string]any, key string, value any) map[string]any {
	out := map[string]any{}
	for k, v := range report {
		out[k] = v
	}
	out[key] = value
	return out
}

func TestReportIsScrubbedBeforeTheSink(t *testing.T) {
	cases := []struct {
		name, field, input, want string
	}{
		{"macOS home in a frame", "stack", "at fn (/Users/alice/app/main.js:1:2)", "at fn (~/app/main.js:1:2)"},
		{"macOS home in a file URL", "stack", "at x (file:///Users/alice/app.js:3:4)", "at x (file://~/app.js:3:4)"},
		{"Linux home", "message", "open /home/carol/.config/elitea/x.json failed", "open ~/.config/elitea/x.json failed"},
		{"Windows home", "stack", `at C:\Users\dave\src\main.rs:5:5`, `at ~\src\main.rs:5:5`},
		{"Windows home with forward slashes", "message", "read c:/Users/Dave/notes.txt", "read ~/notes.txt"},
		{"home after a Unicode space", "message", "open\u00a0/Users/erin/x", "open\u00a0~/x"},
		{"URL query and fragment", "message", "GET https://api.example.com/api/v2/chat?token=abc123#x failed", "GET https://api.example.com/api/v2/chat failed"},
		{"URL query in a frame keeps the position", "stack", "at a (https://app.example.com/a.js?v=7:10:5)", "at a (https://app.example.com/a.js:10:5)"},
		{"bearer token", "message", "retry with bearer s3cr3t-value", "retry with Bearer [redacted]"},
		{"authorization header", "message", "Authorization: Bearer abc.def-123", "Authorization: [redacted]"},
		{"JWT", "message", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl here", "token [jwt] here"},
		{"long opaque token", "message", "key 0123456789abcdefABCDEF0123456789xyz", "key [token]"},
		{"credential parameter", "message", `api_key=sk-live-1 password="hunter2 x"`, "api_key=[redacted] password=[redacted]"},
		{"URL credentials", "message", "postgres://app:Hunter2pw@db.internal:5432/x", "postgres://[redacted]@db.internal:5432/x"},
		{"a clean field is unchanged", "message", "Maximum call stack size exceeded", "Maximum call stack size exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			recorder := h.post(&webUser, mustJSON(t, with(baseReport(), tc.field, tc.input)))
			if recorder.Code != http.StatusAccepted {
				t.Fatalf("= %d %s", recorder.Code, recorder.Body.String())
			}
			report := h.sink.last(t)
			got := report.Message
			if tc.field == "stack" {
				got = report.Stack
			}
			if got != tc.want {
				t.Fatalf("%s = %q, want %q", tc.field, got, tc.want)
			}
			if tc.input != tc.want && h.handler.Stats().Scrubbed != 1 {
				t.Fatalf("scrubbed = %d, want 1", h.handler.Stats().Scrubbed)
			}
		})
	}
}

func TestAFieldThatStillHoldsASecretIsDropped(t *testing.T) {
	h := newHarness(t)
	// An access key id is shorter than the opaque-token rule: the platform
	// secret rule set (secret_rules.json) is what catches it.
	recorder := h.post(&webUser, mustJSON(t, with(baseReport(), "message", "upload failed for AKIAIOSFODNN7EXAMPLF")))
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("= %d %s", recorder.Code, recorder.Body.String())
	}
	report := h.sink.last(t)
	// A required field the server drops is the marker, never an empty
	// string the sink could read as one the client sent empty.
	if report.Message != "[redacted]" || report.ErrorClass != "TypeError" {
		t.Fatalf("report = %+v; want the message replaced by the marker and the rest kept", report)
	}
	if h.handler.Stats().Dropped[telemetry.DropSecret] != 1 {
		t.Fatalf("dropped = %v", h.handler.Stats().Dropped)
	}
}

func TestForbiddenPolicyRefusesTheReport(t *testing.T) {
	t.Run("web forbidden", func(t *testing.T) {
		h := newHarness(t)
		h.policy.Web = platformconfig.TelemetryForbidden
		recorder := h.post(&webUser, mustJSON(t, baseReport()))
		if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), telemetry.CodeForbidden) {
			t.Fatalf("= %d %s", recorder.Code, recorder.Body.String())
		}
		if len(h.sink.all()) != 0 {
			t.Fatal("the sink received a forbidden report")
		}
	})
	t.Run("desktop forbidden while web is default_on", func(t *testing.T) {
		h := newHarness(t)
		h.policy.Web = platformconfig.TelemetryDefaultOn
		h.policy.Desktop = platformconfig.TelemetryForbidden
		if recorder := h.post(&macUser, mustJSON(t, with(baseReport(), "platform", "macos"))); recorder.Code != http.StatusForbidden {
			t.Fatalf("desktop = %d %s", recorder.Code, recorder.Body.String())
		}
		if len(h.sink.all()) != 0 {
			t.Fatal("the sink received a forbidden desktop report")
		}
		// The same body from a browser is accepted: the kind is the
		// credential's, not the body's.
		if recorder := h.post(&webUser, mustJSON(t, with(baseReport(), "platform", "macos"))); recorder.Code != http.StatusAccepted {
			t.Fatalf("web = %d %s", recorder.Code, recorder.Body.String())
		}
		if got := h.sink.all(); len(got) != 1 || got[0].Kind != clienttelemetry.KindWeb {
			t.Fatalf("sink = %+v", got)
		}
	})
	t.Run("an unreadable section forbids", func(t *testing.T) {
		h := newHarness(t)
		h.readErr = errors.New("store down")
		if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusForbidden {
			t.Fatalf("= %d", recorder.Code)
		}
	})
	t.Run("every non-forbidden policy accepts", func(t *testing.T) {
		for _, policy := range []string{platformconfig.TelemetryDefaultOff, platformconfig.TelemetryDefaultOn, platformconfig.TelemetryRequired} {
			h := newHarness(t)
			h.policy.Desktop = policy
			if recorder := h.post(&macUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
				t.Fatalf("%s = %d %s", policy, recorder.Code, recorder.Body.String())
			}
			if got := h.sink.all(); len(got) != 1 || got[0].Kind != clienttelemetry.KindDesktop || got[0].UserID != objectids.UserIDFromTestNumber(7) {
				t.Fatalf("%s: sink = %+v", policy, got)
			}
		}
	})
}

func TestInvalidFieldsAreDroppedAndCountedAndTheReportKept(t *testing.T) {
	h := newHarness(t)
	report := baseReport()
	report["route"] = "/chat/0123456789abcdef0123" // a value, not a template
	report["message"] = strings.Repeat("x", telemetry.MaxMessageBytes+1)
	report["support_reference"] = "not a reference"
	report["breadcrumbs"] = []any{
		map[string]any{"type": "console", "message": "debug output"},
		map[string]any{"type": "request", "method": "GET", "route": "/api/v2/not_a_route/{id}", "status": 500},
		map[string]any{"type": "request", "method": "GET", "route": "/api/v2/agents/:id", "status": 200},
		map[string]any{"type": "navigation", "route": "/chat/:conversationId"},
	}
	recorder := h.post(&webUser, mustJSON(t, report))
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("= %d %s", recorder.Code, recorder.Body.String())
	}
	var answer telemetry.Accepted
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	if !answer.Accepted || answer.DroppedFields != 5 {
		t.Fatalf("answer = %+v, want 5 dropped fields", answer)
	}
	got := h.sink.last(t)
	if got.Route != "" || got.Message != "[redacted]" || got.SupportReference != "" || got.ErrorClass != "TypeError" {
		t.Fatalf("report = %+v", got)
	}
	want := []telemetry.Breadcrumb{
		{Type: "request", Method: "GET", Status: 500},
		{Type: "request", Method: "GET", Route: "/api/v2/agents/:id", Status: 200},
		{Type: "navigation", Route: "/chat/:conversationId"},
	}
	if len(got.Breadcrumbs) != len(want) {
		t.Fatalf("breadcrumbs = %+v, want %+v", got.Breadcrumbs, want)
	}
	for i := range want {
		if got.Breadcrumbs[i] != want[i] {
			t.Fatalf("breadcrumb %d = %+v, want %+v", i, got.Breadcrumbs[i], want[i])
		}
	}
	dropped := h.handler.Stats().Dropped
	if dropped[telemetry.DropNotRouteTemplate] != 2 || dropped[telemetry.DropTooLong] != 1 ||
		dropped[telemetry.DropBreadcrumbType] != 1 || dropped[telemetry.DropInvalid] != 1 {
		t.Fatalf("dropped = %v", dropped)
	}
}

func TestBreadcrumbsAreBoundedToTheNewestTwenty(t *testing.T) {
	h := newHarness(t)
	crumbs := make([]any, 25)
	for i := range crumbs {
		crumbs[i] = map[string]any{"type": "lifecycle", "code": "step_" + string(rune('a'+i))}
	}
	if recorder := h.post(&webUser, mustJSON(t, with(baseReport(), "breadcrumbs", crumbs))); recorder.Code != http.StatusAccepted {
		t.Fatalf("= %d %s", recorder.Code, recorder.Body.String())
	}
	got := h.sink.last(t).Breadcrumbs
	if len(got) != telemetry.MaxBreadcrumbs || got[0].Code != "step_f" || got[19].Code != "step_y" {
		t.Fatalf("breadcrumbs = %+v", got)
	}
	if h.handler.Stats().Dropped[telemetry.DropBreadcrumbExcess] != 5 {
		t.Fatalf("dropped = %v", h.handler.Stats().Dropped)
	}
}

func TestBodyBoundsCredentialAndShape(t *testing.T) {
	h := newHarness(t)
	big := with(baseReport(), "stack", strings.Repeat("y", telemetry.MaxBodyBytes))
	if recorder := h.post(&webUser, mustJSON(t, big)); recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over 16 KiB = %d", recorder.Code)
	}
	if recorder := h.post(&patUser, mustJSON(t, baseReport())); recorder.Code != http.StatusForbidden ||
		!strings.Contains(recorder.Body.String(), telemetry.CodeForbidden) {
		t.Fatalf("personal access token = %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := h.post(nil, mustJSON(t, baseReport())); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", recorder.Code)
	}
	other := auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000072", CredentialKind: auth.CredentialKindNative,
		NativeClientID: "x.y.z", NativePlatform: "other"}
	if recorder := h.post(&other, mustJSON(t, baseReport())); recorder.Code != http.StatusForbidden {
		t.Fatalf("a native session of no kind = %d", recorder.Code)
	}
	for name, body := range map[string][]byte{
		"not JSON":                []byte("not json"),
		"an array":                []byte(`[]`),
		"two objects":             []byte(`{"error_class":"E","message":"m","app_version":"1","platform":"web"}{}`),
		"no message":              mustJSON(t, map[string]any{"error_class": "E", "app_version": "1", "platform": "web"}),
		"a number for message":    mustJSON(t, with(baseReport(), "message", 42)),
		"an unknown level":        mustJSON(t, with(baseReport(), "level", "everything")),
		"a level of a wrong type": mustJSON(t, with(baseReport(), "level", 1)),
		"a null error class":      []byte(`{"error_class":null,"message":"m","app_version":"1","platform":"web"}`),
		"a null message":          []byte(`{"error_class":"E","message":null,"app_version":"1","platform":"web"}`),
		"a null app version":      []byte(`{"error_class":"E","message":"m","app_version":null,"platform":"web"}`),
		"a null platform":         []byte(`{"error_class":"E","message":"m","app_version":"1","platform":null}`),
	} {
		if recorder := h.post(&webUser, body); recorder.Code != http.StatusBadRequest ||
			!strings.Contains(recorder.Body.String(), telemetry.CodeInvalidReport) {
			t.Fatalf("%s = %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
	if len(h.sink.all()) != 0 {
		t.Fatal("the sink received a refused report")
	}
	refused := h.handler.Stats().Refused
	if refused[telemetry.RefuseTooLarge] != 1 || refused[telemetry.RefuseForbidden] != 2 ||
		refused[telemetry.RefuseUnauthenticated] != 1 || refused[telemetry.RefuseInvalid] != 11 {
		t.Fatalf("refused = %v", refused)
	}
}

func TestReportedLevelMustBeAllowedByThePolicy(t *testing.T) {
	h := newHarness(t)
	performance := with(baseReport(), "level", platformconfig.TelemetryLevelErrorsAndPerformance)
	if recorder := h.post(&webUser, mustJSON(t, performance)); recorder.Code != http.StatusForbidden ||
		!strings.Contains(recorder.Body.String(), telemetry.CodeLevelNotAllowed) {
		t.Fatalf("performance above an errors policy = %d %s", recorder.Code, recorder.Body.String())
	}
	h.policy.Level = platformconfig.TelemetryLevelErrorsAndPerformance
	if recorder := h.post(&webUser, mustJSON(t, performance)); recorder.Code != http.StatusAccepted {
		t.Fatalf("performance within the policy = %d", recorder.Code)
	}
	if recorder := h.post(&webUser, mustJSON(t, with(baseReport(), "level", "errors"))); recorder.Code != http.StatusAccepted {
		t.Fatalf("errors within the policy = %d", recorder.Code)
	}
	// No level reads as errors.
	if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted || h.sink.last(t).Level != "errors" {
		t.Fatalf("no level = %d, level %q", recorder.Code, h.sink.last(t).Level)
	}
}

func TestRateLimitAnswers429WithRetryAfter(t *testing.T) {
	t.Run("per user", func(t *testing.T) {
		h := newHarness(t, func(cfg *telemetry.Config) { cfg.ReportsPerUser = 3 })
		for i := range 3 {
			if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
				t.Fatalf("report %d = %d", i+1, recorder.Code)
			}
		}
		h.clock.advance(20 * time.Second)
		recorder := h.post(&webUser, mustJSON(t, baseReport()))
		if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "40" {
			t.Fatalf("fourth report = %d, Retry-After %q; want 429 and 40", recorder.Code, recorder.Header().Get("Retry-After"))
		}
		// Another user is not limited by this one.
		other := webUser
		other.ID, other.UserID = "00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000008"
		if recorder := h.post(&other, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
			t.Fatalf("another user = %d", recorder.Code)
		}
		h.clock.advance(41 * time.Second)
		if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
			t.Fatalf("after the window = %d", recorder.Code)
		}
		if h.handler.Stats().Refused[telemetry.RefuseRateLimited] != 1 || len(h.sink.all()) != 5 {
			t.Fatalf("stats = %+v, sink %d", h.handler.Stats(), len(h.sink.all()))
		}
	})
	t.Run("per client address", func(t *testing.T) {
		h := newHarness(t, func(cfg *telemetry.Config) {
			cfg.ReportsPerUser = 100
			cfg.ReportsPerAddress = 2
			cfg.Addresses = fixedAddress("203.0.113.7")
		})
		users := []auth.User{webUser, webUser, webUser}
		users[1].ID, users[1].UserID = "00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000008"
		users[2].ID, users[2].UserID = "00000000-0000-0000-0000-000000000009", "00000000-0000-0000-0000-000000000009"
		for i := range 2 {
			if recorder := h.post(&users[i], mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
				t.Fatalf("report %d = %d", i+1, recorder.Code)
			}
		}
		recorder := h.post(&users[2], mustJSON(t, baseReport()))
		if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "60" {
			t.Fatalf("third report from the address = %d, Retry-After %q", recorder.Code, recorder.Header().Get("Retry-After"))
		}
	})
}

func TestTheAnswerAndTheSinkNeverEchoTheBody(t *testing.T) {
	h := newHarness(t)
	secret := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl"
	recorder := h.post(&webUser, mustJSON(t, with(baseReport(), "message", "failed "+secret)))
	if strings.Contains(recorder.Body.String(), secret) {
		t.Fatal("the answer echoes the report")
	}
	raw, _ := json.Marshal(h.sink.last(t))
	if strings.Contains(string(raw), secret) {
		t.Fatal("the sink received the token")
	}
}
