package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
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
