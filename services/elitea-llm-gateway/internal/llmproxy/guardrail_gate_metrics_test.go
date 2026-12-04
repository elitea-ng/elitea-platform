package llmproxy

// ADR-0058 E1.10a (#2351): the guardrail outcome and refusal counters move
// at the request log's seal, for a detector that fails open and one that
// fails closed.

import (
	"net/http"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

func TestGuardrailFailOpenCountsErrorOpen(t *testing.T) {
	srv := slowClassifier(t)
	router := &trackingRouter{}
	router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
	h := guardHandler(t, router, adapterGuardRow(srv.URL, guardrail.FailOpen))
	before := metrics.GuardrailOutcomes.Value(guardrail.StageInput, guardrail.OutcomeErrorOpen)
	refusals := metrics.Refusals.Value(metrics.Other)
	resp, _ := serveLogged(t, h.Chat, chatReqWithProject(t, "42", false))
	if resp.Code != http.StatusOK {
		t.Fatalf("open timeout = %d %s", resp.Code, resp.Body.String())
	}
	if got := metrics.GuardrailOutcomes.Value(guardrail.StageInput, guardrail.OutcomeErrorOpen) - before; got != 1 {
		t.Fatalf(`gateway_guardrail_outcomes_total{stage="input",outcome="error_open"} moved by %d, want 1`, got)
	}
	if got := metrics.Refusals.Value(metrics.Other) - refusals; got != 0 {
		t.Fatalf("an admitted request moved the refusals by %d", got)
	}
}

func TestGuardrailFailClosedCountsARefusal(t *testing.T) {
	srv := slowClassifier(t)
	h := guardHandler(t, &trackingRouter{}, adapterGuardRow(srv.URL, guardrail.FailClosed))
	closed := metrics.GuardrailOutcomes.Value(guardrail.StageInput, guardrail.OutcomeErrorClosed)
	refused := metrics.Refusals.Value("guardrail_unavailable")
	resp, _ := serveLogged(t, h.Chat, chatReqWithProject(t, "42", false))
	if resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed timeout = %d", resp.Code)
	}
	if got := metrics.GuardrailOutcomes.Value(guardrail.StageInput, guardrail.OutcomeErrorClosed) - closed; got != 1 {
		t.Fatalf("error_closed moved by %d, want 1", got)
	}
	if got := metrics.Refusals.Value("guardrail_unavailable") - refused; got != 1 {
		t.Fatalf(`gateway_refusals_total{reason="guardrail_unavailable"} moved by %d, want 1`, got)
	}
}
