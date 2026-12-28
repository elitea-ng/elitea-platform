package analytics

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

var settleNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func settleCall(execution string, prompt, completion int64) EvaluationCall {
	return EvaluationCall{ExecutionID: execution, Provider: "p", Model: "m", PromptTokens: prompt, CompletionTokens: completion}
}

func settleBill(execution string, prompt, completion, nano int64) EvaluationBill {
	return EvaluationBill{ExecutionID: execution, Provider: "p", Model: "m", PromptTokens: prompt, CompletionTokens: completion, NanoUSD: nano}
}

func endedAgo(ago time.Duration) *time.Time {
	at := settleNow.Add(-ago)
	return &at
}

func TestSettlementStates(t *testing.T) {
	t.Parallel()

	const agent = "eval:1:case:21"
	call := settleCall(agent, 100, 50)
	paid := settleBill(agent, 100, 50, 1500)
	unpriced, free, refused, silent := call, call, settleCall(agent, 0, 0), settleCall(agent, 0, 0)
	unpriced.Unpriced, free.Free, refused.Failed = true, true, true

	for name, test := range map[string]struct {
		calls  []EvaluationCall
		bills  []EvaluationBill
		ended  *time.Time
		ledger bool
		state  faults.Code
		reason faults.Code
		nano   int64
	}{
		"every row is there":           {[]EvaluationCall{call}, []EvaluationBill{paid}, endedAgo(time.Minute), true, faults.EvaluationCostSettled, "", 1500},
		"the run goes on":              {[]EvaluationCall{call}, []EvaluationBill{paid}, nil, true, faults.EvaluationCostSettling, "", 0},
		"the run has just ended":       {[]EvaluationCall{call}, []EvaluationBill{paid}, endedAgo(time.Second), true, faults.EvaluationCostSettling, "", 0},
		"a row is late":                {[]EvaluationCall{call, call}, []EvaluationBill{paid}, endedAgo(time.Minute), true, faults.EvaluationCostSettling, "", 0},
		"a row never came":             {[]EvaluationCall{call, call}, []EvaluationBill{paid}, endedAgo(time.Hour), true, faults.EvaluationCostUnknown, faults.EvaluationCostRowsMissing, 0},
		"no row came":                  {[]EvaluationCall{call}, nil, endedAgo(time.Hour), true, faults.EvaluationCostUnknown, faults.EvaluationCostRowsMissing, 0},
		"a row of another count":       {[]EvaluationCall{call}, []EvaluationBill{settleBill(agent, 1, 1, 9)}, endedAgo(time.Hour), true, faults.EvaluationCostUnknown, faults.EvaluationCostRowsMissing, 0},
		"a billed call has no price":   {[]EvaluationCall{unpriced}, []EvaluationBill{paid}, endedAgo(time.Minute), true, faults.EvaluationCostUnknown, faults.EvaluationCostUnpriced, 0},
		"a ledger row of zero":         {[]EvaluationCall{call}, []EvaluationBill{settleBill(agent, 100, 50, 0)}, endedAgo(time.Minute), true, faults.EvaluationCostUnknown, faults.EvaluationCostUnpriced, 0},
		"no count, a row may come":     {[]EvaluationCall{silent}, nil, endedAgo(time.Minute), true, faults.EvaluationCostSettling, "", 0},
		"no count and no row":          {[]EvaluationCall{silent}, nil, endedAgo(time.Hour), true, faults.EvaluationCostUnknown, faults.EvaluationCostUnpriced, 0},
		"a cut stream was billed":      {[]EvaluationCall{silent, call}, []EvaluationBill{paid, settleBill(agent, 80, 9, 700)}, endedAgo(time.Minute), true, faults.EvaluationCostSettled, "", 2200},
		"a cut stream of zero cost":    {[]EvaluationCall{silent}, []EvaluationBill{settleBill(agent, 80, 9, 0)}, endedAgo(time.Minute), true, faults.EvaluationCostUnknown, faults.EvaluationCostUnpriced, 0},
		"two cut streams, one row":     {[]EvaluationCall{silent, silent}, []EvaluationBill{settleBill(agent, 80, 9, 700)}, endedAgo(time.Hour), true, faults.EvaluationCostUnknown, faults.EvaluationCostUnpriced, 0},
		"a row of another case":        {[]EvaluationCall{silent}, []EvaluationBill{settleBill("eval:1:case:22", 80, 9, 700)}, endedAgo(time.Hour), true, faults.EvaluationCostUnknown, faults.EvaluationCostUnpriced, 0},
		"a refused call costs nothing": {[]EvaluationCall{call, refused}, []EvaluationBill{paid}, endedAgo(time.Minute), true, faults.EvaluationCostSettled, "", 1500},
		"a model priced at zero":       {[]EvaluationCall{free}, nil, endedAgo(time.Minute), true, faults.EvaluationCostSettled, "", 0},
		"a call the log lost":          {[]EvaluationCall{call}, []EvaluationBill{paid, settleBill(agent, 7, 7, 40)}, endedAgo(time.Minute), true, faults.EvaluationCostSettled, "", 1540},
		"no ledger":                    {[]EvaluationCall{call}, nil, endedAgo(time.Minute), false, faults.EvaluationCostUnknown, faults.EvaluationCostLedgerUnavailable, 0},
	} {
		got := SettleEvaluation(EvaluationRows{
			Calls: test.calls, Bills: test.bills, FinishedAt: test.ended, Now: settleNow, LedgerMissing: !test.ledger,
		}).Total
		if got.State != test.state || got.Reason != test.reason {
			t.Errorf("%s: %s / %s", name, got.State, got.Reason)
			continue
		}
		if (got.BilledNanoUSD != nil) != (test.state == faults.EvaluationCostSettled) {
			t.Errorf("%s: a cost is present only when settled: %v", name, got.BilledNanoUSD)
		}
		if got.BilledNanoUSD != nil && *got.BilledNanoUSD != test.nano {
			t.Errorf("%s: billed %d, want %d", name, *got.BilledNanoUSD, test.nano)
		}
	}
}

func TestSettlementPartsAddUpAtEveryLevel(t *testing.T) {
	t.Parallel()

	level := func(value int) *int { return &value }
	step := func(depth int, name string, prompt, completion int64) EvaluationStep {
		return EvaluationStep{ExecutionID: "exec-a", Model: true, AgentDepth: level(depth), AgentName: name, PromptTokens: prompt, CompletionTokens: completion}
	}
	detail := SettleEvaluation(EvaluationRows{
		Calls: []EvaluationCall{
			settleCall("exec-a", 100, 10), settleCall("exec-a", 40, 4), settleCall("exec-a", 40, 4),
			settleCall("exec-a", 9, 1), // no step names it
			settleCall("eval:1:judge:21", 30, 3), settleCall("eval:1:case:22", 200, 20),
		},
		Bills: []EvaluationBill{
			settleBill("exec-a", 100, 10, 1000), settleBill("exec-a", 40, 4, 400), settleBill("exec-a", 40, 4, 400),
			settleBill("exec-a", 9, 1, 90), settleBill("exec-a", 5, 5, 7), // the log lost this one
			settleBill("eval:1:judge:21", 30, 3, 300), settleBill("eval:1:case:22", 200, 20, 2000),
		},
		Steps: []EvaluationStep{
			step(0, "", 100, 10), step(1, "Researcher", 40, 4), step(1, "Researcher", 40, 4),
			{ExecutionID: "exec-a", AgentDepth: level(1), AgentName: "Researcher"},
		},
		Cases:      map[string]string{"exec-a": "21"},
		FinishedAt: endedAgo(time.Minute), Now: settleNow,
	})

	billed := func(s EvaluationSettlement) int64 {
		t.Helper()
		if s.BilledNanoUSD == nil {
			t.Fatalf("not settled: %+v", s)
		}
		return *s.BilledNanoUSD
	}
	if total := billed(detail.Total); total != 4197 || total != billed(detail.Agent)+billed(detail.Judge) {
		t.Errorf("total %d, agent %d, judge %d", total, billed(detail.Agent), billed(detail.Judge))
	}
	var cases int64
	for _, entry := range detail.ByCase {
		cases += billed(entry.Agent) + billed(entry.Judge)
	}
	if cases != billed(detail.Total) {
		t.Errorf("the cases add up to %d, the run is %d", cases, billed(detail.Total))
	}

	agents := detail.ByCase["21"].ByAgent
	if len(agents) != 3 || agents[1].AgentName != "Researcher" || agents[1].LLMCalls != 2 || agents[1].ToolCalls != 1 ||
		agents[2].AgentDepth != nil || agents[2].LLMCalls != 1 {
		t.Fatalf("agents = %+v", agents)
	}
	var calls, tokens, nano int64
	for _, row := range agents {
		calls, tokens, nano = calls+row.LLMCalls, tokens+row.TotalTokens, nano+*row.BilledNanoUSD
	}
	if calls != 4 || tokens != 208 || nano != billed(detail.ByCase["21"].Agent) {
		t.Errorf("agents add up to %d calls, %d tokens, %d nano", calls, tokens, nano)
	}
	if detail.ByCase["22"].ByAgent != nil {
		t.Error("a case with no named step has agents")
	}
}

func TestOneLateCaseDoesNotHideTheSettledOnes(t *testing.T) {
	t.Parallel()

	detail := SettleEvaluation(EvaluationRows{
		Calls:      []EvaluationCall{settleCall("eval:1:case:1", 5, 5), settleCall("eval:1:case:2", 6, 6)},
		Bills:      []EvaluationBill{settleBill("eval:1:case:1", 5, 5, 50)},
		FinishedAt: endedAgo(time.Minute), Now: settleNow,
	})
	if detail.ByCase["1"].Agent.State != faults.EvaluationCostSettled ||
		detail.ByCase["2"].Agent.State != faults.EvaluationCostSettling || detail.Total.State != faults.EvaluationCostSettling {
		t.Errorf("states: %+v", detail)
	}
}

func TestAStepOfAnOlderWorkerNamesNoAgent(t *testing.T) {
	t.Parallel()

	detail := SettleEvaluation(EvaluationRows{
		Calls: []EvaluationCall{settleCall("exec-a", 5, 5)},
		Steps: []EvaluationStep{{ExecutionID: "exec-a", Model: true, PromptTokens: 5, CompletionTokens: 5}},
		Cases: map[string]string{"exec-a": "1"}, Now: settleNow,
	})
	if rows := detail.ByCase["1"].ByAgent; rows != nil {
		t.Errorf("agents were invented: %+v", rows)
	}
}

// The request log is best effort. A step that used tokens in a call the log does
// not hold means the cost is unknown, whatever the ledger says.
func TestARunWithUnloggedCallsIsUnknownAndNeverSettled(t *testing.T) {
	t.Parallel()

	step := EvaluationStep{ExecutionID: "exec-a", Model: true, PromptTokens: 100, CompletionTokens: 50}
	named := step
	level := 0
	named.AgentDepth = &level
	idle := EvaluationStep{ExecutionID: "exec-a", Model: true}
	for name, test := range map[string]struct {
		calls  []EvaluationCall
		bills  []EvaluationBill
		steps  []EvaluationStep
		state  faults.Code
		reason faults.Code
	}{
		"no call is logged":                 {nil, nil, []EvaluationStep{named}, faults.EvaluationCostUnknown, faults.EvaluationCostCallsMissing},
		"no call is logged, older worker":   {nil, nil, []EvaluationStep{step}, faults.EvaluationCostUnknown, faults.EvaluationCostCallsMissing},
		"one of two calls is logged":        {[]EvaluationCall{settleCall("exec-a", 100, 50)}, []EvaluationBill{settleBill("exec-a", 100, 50, 9)}, []EvaluationStep{step, step}, faults.EvaluationCostUnknown, faults.EvaluationCostCallsMissing},
		"billed, but not logged":            {nil, []EvaluationBill{settleBill("exec-a", 100, 50, 9)}, []EvaluationStep{step}, faults.EvaluationCostUnknown, faults.EvaluationCostCallsMissing},
		"every step has its call":           {[]EvaluationCall{settleCall("exec-a", 100, 50)}, []EvaluationBill{settleBill("exec-a", 100, 50, 9)}, []EvaluationStep{step}, faults.EvaluationCostSettled, ""},
		"a step that used no tokens at all": {nil, nil, []EvaluationStep{idle}, faults.EvaluationCostSettled, ""},
	} {
		detail := SettleEvaluation(EvaluationRows{
			Calls: test.calls, Bills: test.bills, Steps: test.steps, Cases: map[string]string{"exec-a": "21"},
			FinishedAt: endedAgo(time.Minute), Now: settleNow,
		})
		for scope, got := range map[string]EvaluationSettlement{"run": detail.Total, "agent": detail.Agent} {
			if got.State != test.state || got.Reason != test.reason || (got.State != faults.EvaluationCostSettled && got.BilledNanoUSD != nil) {
				t.Errorf("%s, %s: %+v", name, scope, got)
			}
		}
	}
}

// The rows by model and by user add up to the run, with the calls that name no
// user, the refused calls that name no model and a ledger row the log lost.
func TestSplitsByModelAndUserAddUpToTheRun(t *testing.T) {
	t.Parallel()

	call := func(model, user string, prompt int64) EvaluationCall {
		return EvaluationCall{ExecutionID: "eval:1:case:21", Provider: "p", Model: model, UserID: user, PromptTokens: prompt}
	}
	paid := func(model, user string, prompt, nano int64) EvaluationBill {
		return EvaluationBill{ExecutionID: "eval:1:case:21", Provider: "p", Model: model, UserID: user, PromptTokens: prompt, NanoUSD: nano}
	}
	refused := EvaluationCall{ExecutionID: "eval:1:case:21", UserID: "00000000-0000-0000-0000-000000000007", Failed: true}
	settle := func(calls []EvaluationCall, bills []EvaluationBill, steps ...EvaluationStep) EvaluationDetail {
		return SettleEvaluation(EvaluationRows{Calls: calls, Bills: bills, Steps: steps, FinishedAt: endedAgo(time.Hour), Now: settleNow})
	}

	calls := []EvaluationCall{call("m", "00000000-0000-0000-0000-000000000007", 10), call("m", "", 20), call("n", "00000000-0000-0000-0000-000000000008", 30), refused}
	bills := []EvaluationBill{paid("m", "00000000-0000-0000-0000-000000000007", 10, 100), paid("m", "", 20, 200), paid("n", "00000000-0000-0000-0000-000000000008", 30, 300), paid("lost", "00000000-0000-0000-0000-000000000009", 5, 50)}
	detail := settle(calls, bills)
	var models, users int64
	for ref, row := range detail.ByModel {
		if row.BilledNanoUSD == nil {
			t.Fatalf("%v is not settled: %+v", ref, row)
		}
		models += *row.BilledNanoUSD
	}
	for id, row := range detail.ByUser {
		if row.BilledNanoUSD == nil {
			t.Fatalf("user %q is not settled: %+v", id, row)
		}
		users += *row.BilledNanoUSD
	}
	if models != 650 || users != 650 || *detail.Total.BilledNanoUSD != 650 {
		t.Errorf("models %d, users %d, run %d", models, users, *detail.Total.BilledNanoUSD)
	}
	if len(detail.ByModel) != 4 || len(detail.ByUser) != 4 {
		t.Errorf("rows: %v, %v", detail.ByModel, detail.ByUser)
	}

	// Only the model with no price is unknown; it never reads as zero.
	calls[2].Unpriced = true
	detail = settle(calls, bills)
	unknown := detail.ByModel[ModelRef{"p", "n"}]
	if unknown.State != faults.EvaluationCostUnknown || unknown.BilledNanoUSD != nil ||
		detail.ByModel[ModelRef{"p", "m"}].State != faults.EvaluationCostSettled || detail.ByUser["00000000-0000-0000-0000-000000000008"].BilledNanoUSD != nil {
		t.Errorf("unpriced: %+v, %+v", detail.ByModel, detail.ByUser)
	}
	calls[2].Unpriced = false

	// The late row of a call the caller cut belongs to that call's model and
	// user, and until it arrives only their rows wait for it.
	cut := []EvaluationCall{call("m", "00000000-0000-0000-0000-000000000007", 10), call("n", "00000000-0000-0000-0000-000000000008", 0)}
	late := []EvaluationBill{paid("m", "00000000-0000-0000-0000-000000000007", 10, 100), paid("n", "00000000-0000-0000-0000-000000000008", 40, 400)}
	detail = settle(cut, late)
	if got := detail.ByUser["00000000-0000-0000-0000-000000000008"].BilledNanoUSD; got == nil || *got != 400 || len(detail.ByUser) != 2 || len(detail.ByModel) != 2 {
		t.Errorf("late row: %+v, %+v", detail.ByModel, detail.ByUser)
	}
	detail = SettleEvaluation(EvaluationRows{Calls: cut, Bills: late[:1], FinishedAt: endedAgo(time.Minute), Now: settleNow})
	if detail.ByModel[ModelRef{"p", "n"}].State != faults.EvaluationCostSettling || detail.ByUser["00000000-0000-0000-0000-000000000007"].State != faults.EvaluationCostSettled {
		t.Errorf("waiting for the late row: %+v, %+v", detail.ByModel, detail.ByUser)
	}

	// A lost call belongs to no known row, so every row is unknown.
	detail = settle(calls, bills, EvaluationStep{ExecutionID: "exec-a", Model: true, PromptTokens: 1})
	for ref, row := range detail.ByModel {
		if row.State != faults.EvaluationCostUnknown || row.Reason != faults.EvaluationCostCallsMissing {
			t.Errorf("%v: %+v", ref, row)
		}
	}
	for id, row := range detail.ByUser {
		if row.State != faults.EvaluationCostUnknown {
			t.Errorf("user %q: %+v", id, row)
		}
	}
}

// A row that explains an unlogged step is not the row of a stream that was cut:
// the run keeps reading Unknown because a call is not logged.
func TestACutStreamDoesNotTakeTheRowOfAnUnloggedStep(t *testing.T) {
	t.Parallel()

	got := SettleEvaluation(EvaluationRows{
		Calls:      []EvaluationCall{settleCall("exec-a", 0, 0)},
		Bills:      []EvaluationBill{settleBill("exec-a", 40, 4, 400)},
		Steps:      []EvaluationStep{{ExecutionID: "exec-a", Model: true, PromptTokens: 40, CompletionTokens: 4}},
		Cases:      map[string]string{"exec-a": "21"},
		FinishedAt: endedAgo(time.Hour), Now: settleNow,
	}).Total
	if got.State != faults.EvaluationCostUnknown || got.BilledCalls != 0 || got.ExpectedCalls != 1 {
		t.Errorf("the cut stream took the step's row: %+v", got)
	}
}
