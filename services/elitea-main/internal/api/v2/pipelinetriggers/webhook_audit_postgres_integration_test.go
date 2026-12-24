package pipelinetriggers_test

// The audit row of a webhook route names the action and the webhook, which the
// route pattern cannot (it has no id). The rows of the old trigger and
// schedule routes keep what they had.

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// annotated serves one request through the harness router with an annotation
// slot on its context, as the audit middleware does, and returns what the
// handler wrote there.
func (h *harness) annotated(t *testing.T, method, target, body string) audit.Annotation {
	t.Helper()
	inner := h.router
	var slot *audit.AnnotationSlot
	defer func() { h.router = inner }()
	outer := chi.NewRouter()
	outer.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, s := audit.ContextWithAnnotationSlot(r.Context())
			slot = s
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	outer.Handle("/*", inner)
	h.router = outer
	response := h.do(t, method, target, body, nil)
	if response.Code >= http.StatusBadRequest {
		t.Fatalf("%s %s = %d, body = %s", method, target, response.Code, response.Body.String())
	}
	annotation, ok := slot.Read()
	if !ok {
		t.Fatalf("%s %s wrote no annotation", method, target)
	}
	return annotation
}

func TestEveryWebhookRouteNamesTheActionAndTheWebhookInItsAuditRow(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	other := h.seedSecondVersion(t, version)

	create := h.annotated(t, http.MethodPost, versionHooksPath(version), `{"name":"Alerts"}`)
	var hookID string
	if err := h.pool.QueryRow(t.Context(), fmt.Sprintf(`SELECT id::text FROM %s.inbound_webhooks`, homeSchema)).Scan(&hookID); err != nil {
		t.Fatal(err)
	}
	if _, err := uuid.Parse(hookID); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name, action string
		got          audit.Annotation
	}{
		{"create", "inbound_webhook.create", create},
		{"change", "inbound_webhook.change", h.annotated(t, http.MethodPatch, hookPath(hookID), `{"name":"Alerts 2"}`)},
		{"pause", "inbound_webhook.pause", h.annotated(t, http.MethodPost, hookPath(hookID)+":pause", "")},
		{"resume", "inbound_webhook.resume", h.annotated(t, http.MethodPost, hookPath(hookID)+":resume", "")},
		{"rotate", "inbound_webhook.rotate", h.annotated(t, http.MethodPost, hookPath(hookID)+":rotate", `{}`)},
		{"regenerate", "inbound_webhook.regenerate", h.annotated(t, http.MethodPost, hookPath(hookID)+":regenerate", `{}`)},
		{"move", "inbound_webhook.move", h.annotated(t, http.MethodPost, hookPath(hookID)+":move_to_version",
			fmt.Sprintf(`{"version_id":%d}`, other))},
		{"revoke", "inbound_webhook.revoke", h.annotated(t, http.MethodDelete, hookPath(hookID), "")},
	}
	for _, step := range steps {
		if step.got.Action != step.action {
			t.Errorf("%s: action = %q, want %q", step.name, step.got.Action, step.action)
		}
		if step.got.EntityName != hookID {
			t.Errorf("%s: entity name = %q, want the webhook id %q", step.name, step.got.EntityName, hookID)
		}
	}
}

func TestTheAuditRowsOfTheOldTriggerRoutesKeepTheirEntries(t *testing.T) {
	h := newHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	target := fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%d", homeProject, version)
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		got := h.annotated(t, method, target, "")
		if got.Action != "" {
			t.Errorf("%s: the old route sets the action %q; the middleware's route label is its entry", method, got.Action)
		}
		if _, err := uuid.Parse(got.EntityName); err == nil {
			t.Errorf("%s: entity name = %q, an old route must not carry a webhook id", method, got.EntityName)
		}
	}
}

// Both lists stop at 500 rows and say so.
func TestTheWebhookListsSayWhenTheyStoppedAt500(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	var last seededWebhook
	for i := range 501 {
		last = h.seedWebhook(t, webhookSeed{name: fmt.Sprintf("hook %d", i), version: version})
	}
	lists := []string{
		"/api/v2/projects/" + homeProject + "/inbound_webhooks",
		versionHooksPath(version),
	}
	for _, target := range lists {
		answer := decode(t, h.do(t, http.MethodGet, target, "", nil))
		if got := len(answer["items"].([]any)); got != 500 || answer["truncated"] != true {
			t.Errorf("%s with 501 webhooks: %d items, truncated = %v; want 500 and true", target, got, answer["truncated"])
		}
	}
	// Exactly 500 is not a truncated list.
	if code := h.do(t, http.MethodDelete, hookPath(last.id), "", nil).Code; code != http.StatusOK {
		t.Fatalf("revoke = %d", code)
	}
	for _, target := range lists {
		answer := decode(t, h.do(t, http.MethodGet, target, "", nil))
		if got := len(answer["items"].([]any)); got != 500 || answer["truncated"] != false {
			t.Errorf("%s with 500 webhooks: %d items, truncated = %v; want 500 and false", target, got, answer["truncated"])
		}
	}
}
