package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	v2evaluation "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	predictapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
)

type captureCompleter struct {
	requests []predictapi.CompletionRequest
	err      error
}

func (c *captureCompleter) Complete(_ context.Context, req predictapi.CompletionRequest) (string, error) {
	c.requests = append(c.requests, req)
	return `{"score": 80}`, c.err
}

// The judge's call is made for the watched project as the actor of the run,
// and a call with nobody to charge is never made.
func TestTheJudgeChargesTheWatchedProjectAndNeverCallsWithoutOne(t *testing.T) {
	completer := &captureCompleter{}
	judge := monitoringJudge{completer: completer}
	ctx := agentmonitoring.ContextWithBilling(t.Context(), agentmonitoring.Billing{ProjectID: objectids.ProjectIDFromTestNumber(12), Actor: objectids.UserIDFromTestNumber(7)})
	if _, err := judge.Complete(ctx, "score this"); err != nil {
		t.Fatal(err)
	}
	got := completer.requests[0]
	if got.ProjectID != objectids.ProjectIDFromTestNumber(12).String() || got.UserID != "00000000-0000-0000-0000-000000000007" || got.Messages[0].Content != "score this" || got.Model != "" {
		t.Fatalf("request = %+v", got)
	}
	// The gateway's request log keeps the attribution id and no content: the id
	// is a constant that is a valid header value and never a piece of the prompt.
	if got.AttributionID != "monitoring:judge" || !predictapi.ValidAttributionID(got.AttributionID) || strings.Contains(got.AttributionID, "score") {
		t.Fatalf("attribution = %q", got.AttributionID)
	}
	if _, err := judge.Complete(t.Context(), "score this"); err == nil || len(completer.requests) != 1 {
		t.Fatalf("a call without a billing target was made: err = %v calls = %d", err, len(completer.requests))
	}
	partial := agentmonitoring.ContextWithBilling(t.Context(), agentmonitoring.Billing{ProjectID: objectids.ProjectIDFromTestNumber(12)})
	if _, err := judge.Complete(partial, "x"); err == nil || len(completer.requests) != 1 {
		t.Fatalf("a call without an actor was made: err = %v", err)
	}
}

// A budget refusal ends the run's judging and a guardrail block skips the turn;
// both are told apart from any other failure.
func TestTheJudgeMapsABudgetRefusalAndAGuardrailBlock(t *testing.T) {
	ctx := agentmonitoring.ContextWithBilling(t.Context(), agentmonitoring.Billing{ProjectID: objectids.ProjectIDFromTestNumber(12), Actor: objectids.UserIDFromTestNumber(7)})
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"budget", &predictapi.GatewayStatusError{Status: http.StatusPaymentRequired, Code: "budget_exceeded"}, agentmonitoring.ErrBudgetExhausted},
		{"member budget", &predictapi.GatewayStatusError{Status: http.StatusPaymentRequired, Code: "member_budget_exceeded"}, agentmonitoring.ErrBudgetExhausted},
		{"guardrail", &predictapi.GatewayStatusError{Status: http.StatusBadRequest, Code: "guardrail_blocked"}, agentmonitoring.ErrGuardrailBlocked},
	}
	for _, c := range cases {
		_, err := monitoringJudge{completer: &captureCompleter{err: c.err}}.Complete(ctx, "x")
		if !errors.Is(err, c.want) {
			t.Fatalf("%s: err = %v", c.name, err)
		}
	}
	other := &predictapi.GatewayStatusError{Status: http.StatusBadRequest, Code: "invalid_request"}
	if _, err := (monitoringJudge{completer: &captureCompleter{err: other}}).Complete(ctx, "x"); errors.Is(err, agentmonitoring.ErrGuardrailBlocked) || errors.Is(err, agentmonitoring.ErrBudgetExhausted) {
		t.Fatalf("an ordinary 400 was read as a block: %v", err)
	}
}

func TestOnlyScorableDimensionsAreUsedAndTargetsAreMovedOntoTheJudgesScale(t *testing.T) {
	target := 4.0
	dimension := v2evaluation.Dimension{ID: objectids.ObjectIDFromTestNumber(7).String(), Name: "Helpful", Description: "r", AllowedEngines: []string{v2evaluation.EngineAI},
		Polarity: v2evaluation.PolarityHigherBetter, ScaleMin: 1, ScaleMax: 5}
	run, ok := monitoringDimension(dimension, normalizedTarget(dimension, target))
	if !ok || run.ID != objectids.ObjectIDFromTestNumber(7) || run.Target != 75 || run.Rubric != "r" {
		t.Fatalf("run = %+v ok = %v", run, ok)
	}
	for name, mutate := range map[string]func(*v2evaluation.Dimension){
		"lower is better": func(d *v2evaluation.Dimension) { d.Polarity = v2evaluation.PolarityLowerBetter },
		"code engine":     func(d *v2evaluation.Dimension) { d.AllowedEngines = []string{v2evaluation.EngineCode} },
		"no scale":        func(d *v2evaluation.Dimension) { d.ScaleMax = d.ScaleMin },
		"not numeric id":  func(d *v2evaluation.Dimension) { d.ID = "abc" },
	} {
		d := dimension
		mutate(&d)
		if _, ok := monitoringDimension(d, 50); ok {
			t.Fatalf("%s: the dimension was used", name)
		}
	}
}
