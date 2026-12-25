package llmproxy

// ADR-0058 E1.10a (#2351): the guardrail outcome and refusal counters move
// at the request log's seal, for a detector that fails open and one that
// fails closed.

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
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
	resp, _ := serveLogged(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false))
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
	resp, _ := serveLogged(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false))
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

// Every signal type the gateway publishes has its own value on
// gateway_security_signal_publish_failed_total{type,stream}: a new producer type
// without a row would be counted as other.
func TestPublishedSignalTypesHaveAMetricValue(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile(`"((?:content|resource|access|egress)\.[a-z][a-z0-9_]*)"`)
	found := map[string]bool{
		guardrailoutcome.SignalSecret: true, guardrailoutcome.SignalPII: true,
		guardrailoutcome.SignalPolicyViolation: true, guardrailoutcome.SignalGuardrailUnavailable: true,
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range literal.FindAllStringSubmatch(string(src), -1) {
			found[m[1]] = true
		}
	}
	for _, typ := range []string{signalRateLimited, signalBudgetExceeded, signalProviderRefusal} {
		found[typ] = true
	}
	for typ := range found {
		if !slices.Contains(metrics.SignalTypes, typ) {
			t.Errorf("the gateway publishes %q, which has no value in metrics.SignalTypes", typ)
		}
	}
}
