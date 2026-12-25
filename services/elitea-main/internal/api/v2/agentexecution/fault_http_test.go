package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{CurrentApplicationStartPermission}}, nil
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
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{CurrentApplicationStartPermission}}, nil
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
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{CurrentApplicationStartPermission}}, nil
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

// The caller-trace rule of ADR-0058 section 11 / E8.1 (owner decision
// 2026-12-06 on #3276, replacing #3214's rule that no public caller ever
// parents a trace, signed in or not):
//
//   - an anonymous caller, or one whose credential is refused, never parents
//     the start route or the trace context the outbox carries (its
//     traceparent is at most a link on a new root);
//   - a signed-in caller continues its own trace: its trace id reaches the
//     route and the outbox carrier, so its sampled flag is followed down to
//     the outbox and the worker;
//   - tracestate from a public caller is never carried, in either case.
const forgedTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"

func startRouteTraceProvider(t *testing.T) {
	t.Helper()
	prevTP := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
	})
}

func withCallerTraceparent(req *http.Request) *http.Request {
	req.RemoteAddr = "198.51.100.44:54321"
	req.Header.Set("traceparent", "00-"+forgedTraceHex+"-00f067aa0ba902b7-01")
	req.Header.Set("tracestate", "attacker=forged")
	return req
}

func outboxCarrier(ctx context.Context) propagation.MapCarrier {
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier
}

func TestStartRoute_UntrustedTraceparentDoesNotParentOutboxTrace(t *testing.T) {
	for name, prepare := range map[string]func(*http.Request){
		"anonymous": func(*http.Request) {},
		"refused credential": func(req *http.Request) {
			req.Header.Set("Authorization", "Bearer not-a-valid-token")
		},
	} {
		t.Run(name, func(t *testing.T) {
			startRouteTraceProvider(t)
			useCase := &currentStartUseCaseStub{}
			reachedPermissions := false
			permissions := currentStartPermissionResolverFunc(func(
				context.Context, auth.User, string, string,
			) (auth.PermissionResolution, error) {
				reachedPermissions = true
				return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{CurrentApplicationStartPermission}}, nil
			})
			// What the route's own Auth receives: the request span's context.
			var routeCtx context.Context
			route := newCurrentStartRoute(t, useCase, permissions)
			capture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				routeCtx = r.Context()
				route.ServeHTTP(w, r)
			})
			req := httptest.NewRequest(http.MethodPost,
				"/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000007/8bc66e50-46c4-4e2c-94ec-daec6c596ac0?execution_contract="+CurrentApplicationStartContract,
				strings.NewReader(validCurrentStartBody()))
			req.Header.Set("Content-Type", "application/json")
			prepare(req)
			rec := httptest.NewRecorder()
			apimw.OtelMiddleware(apimw.SupportRef(capture)).ServeHTTP(rec, withCallerTraceparent(req))

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401, body = %s", rec.Code, rec.Body.String())
			}
			if useCase.calls != 0 || reachedPermissions {
				t.Fatal("an unauthenticated start reached the use case or the permission check")
			}
			sc := trace.SpanContextFromContext(routeCtx)
			if !sc.IsValid() || sc.TraceID().String() == forgedTraceHex {
				t.Fatalf("route trace = %s, want a new root, never the caller's %s", sc.TraceID(), forgedTraceHex)
			}
			carrier := outboxCarrier(routeCtx)
			if strings.Contains(carrier.Get("traceparent"), forgedTraceHex) || carrier.Get("tracestate") != "" {
				t.Fatalf("the caller's trace context reached the carrier: %v", carrier)
			}
		})
	}
}

func TestStartRoute_SignedInTraceparentContinuesToTheOutboxWithoutTracestate(t *testing.T) {
	startRouteTraceProvider(t)
	useCase := &currentStartUseCaseStub{
		outcome: agentexecutionapp.CurrentApplicationStartOutcome{
			ExecutionID:       "exec-http-signed-in-trace",
			CommandID:         "cmd-http-signed-in-trace",
			ResponseMessageID: "10000000-0000-4000-8000-000000000101",
			Created:           true,
		},
	}
	var seenCtx context.Context
	permissions := currentStartPermissionResolverFunc(func(
		ctx context.Context, _ auth.User, _, _ string,
	) (auth.PermissionResolution, error) {
		seenCtx = ctx
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{CurrentApplicationStartPermission}}, nil
	})
	route := apimw.OtelMiddleware(apimw.SupportRef(newCurrentStartRoute(t, useCase, permissions)))
	rec := httptest.NewRecorder()
	route.ServeHTTP(rec, withCallerTraceparent(currentStartRequest(validCurrentStartBody())))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	if seenCtx == nil {
		t.Fatal("permission check never received request context")
	}
	if sc := trace.SpanContextFromContext(seenCtx); sc.TraceID().String() != forgedTraceHex || !sc.IsSampled() {
		t.Fatalf("start route trace = %s (sampled %v), want the signed-in caller's %s, sampled as it asked", sc.TraceID(), sc.IsSampled(), forgedTraceHex)
	}
	carrier := outboxCarrier(seenCtx)
	if !strings.Contains(carrier.Get("traceparent"), forgedTraceHex) {
		t.Fatalf("the outbox carrier lacks the signed-in caller's trace: %q", carrier.Get("traceparent"))
	}
	if carrier.Get("tracestate") != "" {
		t.Fatalf("a public caller's tracestate reached the carrier: %q", carrier.Get("tracestate"))
	}
	// The admission itself runs in that trace: the context the use case
	// receives is the one the command outbox INSERT takes its traceparent
	// from (ADR-0058 E8.2), so the worker continues the caller's trace.
	if useCase.startCtx == nil {
		t.Fatal("the use case never received the request context")
	}
	admission := outboxCarrier(useCase.startCtx)
	if !strings.Contains(admission.Get("traceparent"), forgedTraceHex) || admission.Get("tracestate") != "" {
		t.Fatalf("the admission context's trace = %v, want the signed-in caller's %s without tracestate", admission, forgedTraceHex)
	}
}
