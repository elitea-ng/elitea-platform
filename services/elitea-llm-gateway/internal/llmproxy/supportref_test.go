package llmproxy

// ADR-0058 E8.4 (#2437): the support reference of a /llm request.

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
)

var supportRefForm = regexp.MustCompile(`^sr-[0-9a-f]{16}$`)

// refusingChat is a handler whose Chat refuses the request with a model
// allowlist refusal (403) and logs it.
func refusingChat(t *testing.T, logger *slog.Logger) http.Handler {
	t.Helper()
	snap := snapshotOf(t, govRow(policy.TypeModelConfig, "openai-only", map[string]any{
		"scope": map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}, "providers": []any{"openai"}},
	}))
	h := newTestHandler(&trackingRouter{}, logger, nil,
		WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
		WithGovernancePolicy(fixedPolicy{snap}, nil, nil))
	return http.HandlerFunc(h.Chat)
}

func refusedChatRequest() *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
		strings.NewReader(`{"model":"bare-model","messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
	return req
}

type supportRefErrorBody struct {
	Error struct {
		Type       string `json:"type"`
		Code       string `json:"code"`
		SupportRef string `json:"support_ref"`
	} `json:"error"`
}

func decodeErrorBody(t *testing.T, rec *httptest.ResponseRecorder) supportRefErrorBody {
	t.Helper()
	var body supportRefErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, rec.Body.String())
	}
	return body
}

// TestErrorBodyHeaderAndLogsCarryOneSupportRef: the error body, the
// response header and every log line of the request carry the same
// server-generated reference; a client-supplied header is ignored; the
// body's code and type do not change.
func TestErrorBodyHeaderAndLogsCarryOneSupportRef(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))

	handler := SupportRefScope(refusingChat(t, logger))
	// Only the lines of the request: building the handler logs start-up
	// warnings (for example the empty identity secret), which belong to no
	// request and carry no reference.
	logBuf.Reset()

	req := refusedChatRequest()
	req.Header.Set(SupportRefHeader, "sr-0000000000c11e47")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	ref := rec.Header().Get(SupportRefHeader)
	if !supportRefForm.MatchString(ref) {
		t.Fatalf("response header %s = %q, want sr-<16 hex>", SupportRefHeader, ref)
	}
	if ref == "sr-0000000000c11e47" {
		t.Fatal("the client-supplied support reference was used")
	}
	body := decodeErrorBody(t, rec)
	if body.Error.SupportRef != ref {
		t.Fatalf("error.support_ref = %q, want the header value %q", body.Error.SupportRef, ref)
	}

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatal("the refusal wrote no log line")
	}
	for _, raw := range lines {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("decode log line: %v (%s)", err, raw)
		}
		if line["support_ref"] != ref {
			t.Errorf("log line support_ref = %v, want %q: %s", line["support_ref"], ref, raw)
		}
	}
	if strings.Contains(logBuf.String(), "sr-0000000000c11e47") {
		t.Fatal("the client-supplied support reference reached a log line")
	}

	// The same refusal with no scope: code and type are unchanged.
	plain := httptest.NewRecorder()
	refusingChat(t, slog.New(slog.DiscardHandler)).ServeHTTP(plain, refusedChatRequest())
	want := decodeErrorBody(t, plain)
	if want.Error.SupportRef != "" {
		t.Fatalf("a body with no scope carries support_ref %q", want.Error.SupportRef)
	}
	if body.Error.Code != want.Error.Code || body.Error.Type != want.Error.Type {
		t.Fatalf("code/type = %q/%q, want %q/%q (unchanged)", body.Error.Code, body.Error.Type, want.Error.Code, want.Error.Type)
	}
}

// TestSupportRefScopeKeepsTheListenerReference: the reference the gRPC
// listener put on the context is kept; a malformed one is replaced.
func TestSupportRefScopeKeepsTheListenerReference(t *testing.T) {
	cases := []struct {
		name string
		ctx  string
		keep bool
	}{
		{"listener reference", "sr-0123456789abcdef", true},
		{"malformed", "bad ref\n", false},
		{"none", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen string
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = faults.SupportRef(r.Context())
				if r.Header.Get(SupportRefHeader) != seen {
					t.Errorf("request header = %q, context = %q", r.Header.Get(SupportRefHeader), seen)
				}
				writeError(w, http.StatusBadRequest, "invalid_request_error", "bad", "")
			})
			req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
			if tc.ctx != "" {
				req = req.WithContext(faults.WithSupportRef(req.Context(), tc.ctx))
			}
			rec := httptest.NewRecorder()
			SupportRefScope(next).ServeHTTP(rec, req)

			if tc.keep && seen != tc.ctx {
				t.Fatalf("reference = %q, want the listener's %q", seen, tc.ctx)
			}
			if !tc.keep && !supportRefForm.MatchString(seen) {
				t.Fatalf("reference = %q, want a fresh sr-<16 hex>", seen)
			}
			if got := rec.Header().Get(SupportRefHeader); got != seen {
				t.Fatalf("header = %q, want %q", got, seen)
			}
			if body := decodeErrorBody(t, rec); body.Error.SupportRef != seen {
				t.Fatalf("error.support_ref = %q, want %q", body.Error.SupportRef, seen)
			}
		})
	}
}
