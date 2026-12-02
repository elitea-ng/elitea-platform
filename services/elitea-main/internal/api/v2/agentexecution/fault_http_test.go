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
