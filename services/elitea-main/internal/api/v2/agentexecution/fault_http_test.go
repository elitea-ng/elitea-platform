package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestStartRoute_NormalizesHTTPErrorsWithSupportRefAndHidesSecrets(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(logx.New(&logs, logx.Options{Level: slog.LevelDebug}))
	t.Cleanup(func() { slog.SetDefault(prev) })

	const dbSecret = "postgres://centry:supersecretpass@10.0.0.5:5432/db"
	useCase := &currentStartUseCaseStub{err: errors.New(dbSecret)}
	permissions := currentStartPermissionResolverFunc(func(
		_ context.Context, _ auth.User, _, _ string,
	) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: 11, Permissions: []string{CurrentApplicationStartPermission}}, nil
	})
	route := apimw.SupportRef(newCurrentStartRoute(t, useCase, permissions))

	req := currentStartRequest(validCurrentStartBody())
	// Client tries to spoof X-Elitea-Support-Ref; middleware must ignore it.
	req.Header.Set(httperr.SupportRefHeader, "sr-forged-client-0000")
	rec := httptest.NewRecorder()
	route.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500, body = %s", rec.Code, rec.Body.String())
	}
	ref := rec.Header().Get(httperr.SupportRefHeader)
	if ref == "" || ref == "sr-forged-client-0000" || !strings.HasPrefix(ref, "sr-") {
		t.Fatalf("header %s = %q, want fresh server sr-*", httperr.SupportRefHeader, ref)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body %q: %v", rec.Body.String(), err)
	}
	if body["code"] != faults.ExecutionLaunchFailed.String() {
		t.Fatalf("body code = %v, want %s", body["code"], faults.ExecutionLaunchFailed)
	}
	if body["support_ref"] != ref {
		t.Fatalf("body support_ref = %v, want %q", body["support_ref"], ref)
	}
	if strings.Contains(rec.Body.String(), dbSecret) || strings.Contains(rec.Body.String(), "supersecretpass") {
		t.Fatalf("HTTP response leaked internal DB credentials: %s", rec.Body.String())
	}

	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
		t.Fatalf("unmarshal log %q: %v", logs.String(), err)
	}
	if line["code"] != faults.ExecutionLaunchFailed.String() || line["support_ref"] != ref {
		t.Fatalf("log mismatch: %v (want code=%s support_ref=%s)", line, faults.ExecutionLaunchFailed, ref)
	}
}

func TestStartRoute_BadRequestPreservesLegacyErrorMessageWithSupportRef(t *testing.T) {
	permissions := currentStartPermissionResolverFunc(func(
		_ context.Context, _ auth.User, _, _ string,
	) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: 11, Permissions: []string{CurrentApplicationStartPermission}}, nil
	})

	cases := []struct {
		name string
		req  func() *http.Request
		err  error
	}{
		{
			name: "malformed JSON",
			req: func() *http.Request {
				return currentStartRequest(`{"project_id":`)
			},
		},
		{
			name: "invalid start admission",
			req: func() *http.Request {
				return currentStartRequest(validCurrentStartBody())
			},
			err: fmt.Errorf("%w: token=secret-admission-sentinel", agentexecutionapp.ErrInvalidCurrentAgentStart),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(logx.New(&logs, logx.Options{Level: slog.LevelDebug}))
			t.Cleanup(func() { slog.SetDefault(prev) })

			route := apimw.SupportRef(newCurrentStartRoute(t, &currentStartUseCaseStub{err: tc.err}, permissions))
			req := tc.req()
			req.Header.Set(httperr.SupportRefHeader, "sr-forged-client-0000")
			rec := httptest.NewRecorder()
			route.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
			}
			ref := rec.Header().Get(httperr.SupportRefHeader)
			if ref == "" || ref == "sr-forged-client-0000" || !strings.HasPrefix(ref, "sr-") {
				t.Fatalf("header %s = %q, want fresh server sr-*", httperr.SupportRefHeader, ref)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}

			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("unmarshal body %q: %v", rec.Body.String(), err)
			}
			if body["error"] != "Invalid agent execution request" {
				t.Fatalf("body error = %v, want Invalid agent execution request", body["error"])
			}
			if body["code"] != faults.ApiInvalidRequest.String() {
				t.Fatalf("body code = %v, want %s", body["code"], faults.ApiInvalidRequest)
			}
			if body["support_ref"] != ref {
				t.Fatalf("body support_ref = %v, want %q", body["support_ref"], ref)
			}
			if strings.Contains(rec.Body.String(), "secret-admission-sentinel") {
				t.Fatalf("HTTP 400 response leaked internal cause: %s", rec.Body.String())
			}

			var line map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
				t.Fatalf("unmarshal log %q: %v", logs.String(), err)
			}
			if line["code"] != faults.ApiInvalidRequest.String() || line["support_ref"] != ref {
				t.Fatalf("log mismatch: %v (want code=%s support_ref=%s)", line, faults.ApiInvalidRequest, ref)
			}
		})
	}
}

func TestStartRoute_LogsNarrativeActionContextWithoutLeakingPrompt(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(logx.New(&logs, logx.Options{Level: slog.LevelInfo}))
	t.Cleanup(func() { slog.SetDefault(prev) })

	useCase := &currentStartUseCaseStub{
		outcome: agentexecutionapp.CurrentApplicationStartOutcome{
			ExecutionID:       "exec-http-123",
			CommandID:         "cmd-http-123",
			ResponseMessageID: "10000000-0000-4000-8000-000000000099",
			Created:           true,
		},
	}
	permissions := currentStartPermissionResolverFunc(func(
		_ context.Context, _ auth.User, _, _ string,
	) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: 11, Permissions: []string{CurrentApplicationStartPermission}}, nil
	})
	route := apimw.SupportRef(newCurrentStartRoute(t, useCase, permissions))

	const secretPrompt = "PRIVATE_USER_PROMPT_ROUTE_SECRET"
	body := strings.Replace(validCurrentStartBody(), `"user_input":"hello"`, `"user_input":"`+secretPrompt+`"`, 1)
	req := currentStartRequest(body)
	rec := httptest.NewRecorder()
	route.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(logs.String(), secretPrompt) {
		t.Fatalf("route log leaked user prompt: %s", logs.String())
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
		t.Fatalf("unmarshal log %q: %v", logs.String(), err)
	}
	if line["msg"] != "Accepted agent execution start request" ||
		line["execution_id"] != "exec-http-123" ||
		line["support_ref"] == "" {
		t.Fatalf("unexpected route narrative log: %v", line)
	}
}

func TestStartRoute_UntrustedTraceparentDoesNotParentOutboxTrace(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
	})

	useCase := &currentStartUseCaseStub{
		outcome: agentexecutionapp.CurrentApplicationStartOutcome{
			ExecutionID:       "exec-http-untrusted-trace",
			CommandID:         "cmd-http-untrusted-trace",
			ResponseMessageID: "10000000-0000-4000-8000-000000000101",
			Created:           true,
		},
	}
	var seenCtx context.Context
	permissions := currentStartPermissionResolverFunc(func(
		ctx context.Context, _ auth.User, _, _ string,
	) (auth.PermissionResolution, error) {
		seenCtx = ctx
		return auth.PermissionResolution{UserID: 11, Permissions: []string{CurrentApplicationStartPermission}}, nil
	})
	route := apimw.OtelMiddleware(apimw.SupportRef(newCurrentStartRoute(t, useCase, permissions)))

	const forgedTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"
	req := currentStartRequest(validCurrentStartBody())
	req.RemoteAddr = "198.51.100.44:54321"
	req.Header.Set("traceparent", "00-"+forgedTraceHex+"-00f067aa0ba902b7-01")
	req.Header.Set("tracestate", "attacker=forged")
	rec := httptest.NewRecorder()
	route.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	if seenCtx == nil {
		t.Fatal("permission check never received request context")
	}
	sc := trace.SpanContextFromContext(seenCtx)
	if !sc.IsValid() {
		t.Fatal("expected valid root span context on start route")
	}
	if sc.TraceID().String() == forgedTraceHex {
		t.Fatalf("untrusted caller trace_id %s propagated into start route", forgedTraceHex)
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(seenCtx, carrier)
	if strings.Contains(carrier.Get("traceparent"), forgedTraceHex) {
		t.Fatalf("forged traceparent propagated to carrier: %q", carrier.Get("traceparent"))
	}
	if carrier.Get("tracestate") != "" {
		t.Fatalf("untrusted tracestate propagated to carrier: %q", carrier.Get("tracestate"))
	}
}
