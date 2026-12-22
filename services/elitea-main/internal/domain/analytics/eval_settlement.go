package analytics

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// The settled cost of an evaluation run (issue 4142) and its usage per agent
// (issue 4163).
//
// Every other figure of a run is an ESTIMATE from the gateway request log and
// the price catalogue. The settled cost is what the gateway BILLED: the rows of
// the usage ledger. The ledger is written after the call, by another process,
// so a run that has just ended can have calls the ledger does not hold yet.
//
// The state is computed on every read from the rows that exist, and never
// stored: rows that arrive late settle the run on the next read.
//
//   - Settled: the run ended at least SettlementGrace ago, and every logged
//     model call that was not refused and is not free has its ledger row.
//   - Settling: the run has not ended, or rows are missing and the run ended
//     less than SettlementDeadline ago.
//   - Unknown: rows are still missing after SettlementDeadline, a call has no
//     price, there is no ledger, or a recorded step used
//     tokens in a call the request log does not hold. The log is best effort: a
//     run that used tokens and has no logged call did not cost zero.
//
// Only a settled scope carries a cost. Missing rows are counted and never read
// as a cost of zero.

const (
	// SettlementGrace covers the request log's own flush, so that a call of the
	// last second is seen as missing and not as absent.
	SettlementGrace = 10 * time.Second
	// SettlementDeadline is how long missing ledger rows read as late.
	SettlementDeadline = 15 * time.Minute
)

// EvaluationSettlement is the billed cost of one scope of an evaluation run.
type EvaluationSettlement struct {
	// State is evaluation.cost_settling, evaluation.cost_settled or
	// evaluation.cost_unknown. Reason is set with the last one.
	State  faults.Code `json:"state"`
	Reason faults.Code `json:"reason,omitempty"`
	// BilledNanoUSD is the sum of the scope's ledger rows in billionths of a
	// US dollar. It is absent unless State is evaluation.cost_settled.
	BilledNanoUSD *int64 `json:"billed_nano_usd,omitempty"`
	// ExpectedCalls are the calls that must have a ledger row, BilledCalls the
	// ones that have it.
	ExpectedCalls int64 `json:"expected_calls"`
	BilledCalls   int64 `json:"billed_calls"`
}

// EvaluationAgentFigures is one agent's part of a case's agent usage.
type EvaluationAgentFigures struct {
	// AgentDepth is 0 for the run's own agent, 1 for its sub-agent, and so on.
	// It is absent on the row of the calls that no step names: that row keeps
	// the parts equal to the case's agent usage.
	AgentDepth *int `json:"agent_depth,omitempty"`
	// AgentName is the sub-agent's name; absent for the run's own agent.
	AgentName        string   `json:"agent_name,omitempty"`
	Models           []string `json:"models"`
	LLMCalls         int64    `json:"llm_calls"`
	ToolCalls        int64    `json:"tool_calls"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	// BilledNanoUSD is present only when the case's agent usage is settled.
	BilledNanoUSD *int64 `json:"billed_nano_usd,omitempty"`
}

// EvaluationCall is one model call of a run, from the request log.
type EvaluationCall struct {
	ExecutionID, Provider, Model string
	// UserID is the caller the log names, "" for none.
	UserID                         string
	PromptTokens, CompletionTokens int64
	// Failed is a call the gateway or the provider refused.
	Failed bool
	// Unpriced: the catalogue has no price for the model.
	Unpriced bool
	// Free: the catalogue price of the call is zero, so the gateway writes no
	// ledger row for it.
	Free bool
}

// EvaluationBill is one ledger row of a run.
type EvaluationBill struct {
	ExecutionID, Provider, Model   string
	UserID                         string
	PromptTokens, CompletionTokens int64
	NanoUSD                        int64
}

// EvaluationStep is one model or tool step of a case's agent run.
type EvaluationStep struct {
	ExecutionID string
	Model       bool
	// AgentDepth is nil for a step of a worker that does not name the agent.
	AgentDepth                     *int
	AgentName                      string
	PromptTokens, CompletionTokens int64
}

// EvaluationRows is what SettleEvaluation reads: the rows of one run, the calls
// and the steps oldest first.
type EvaluationRows struct {
	Calls []EvaluationCall
	Bills []EvaluationBill
	Steps []EvaluationStep
	// Cases maps the execution id of an agent run to its case.
	Cases map[string]string
	// LedgerMissing: this database has no usage ledger.
	LedgerMissing bool
	// FinishedAt is when the run ended; nil while it runs.
	FinishedAt *time.Time
	Now        time.Time
}

// EvaluationCaseDetail is the settlement of one case and its agents.
type EvaluationCaseDetail struct {
	Agent, Judge EvaluationSettlement
	// ByAgent is nil when no step of the case names its agent.
	ByAgent []EvaluationAgentFigures
}

// EvaluationDetail is the settlement of a run, its roles and its cases.
type EvaluationDetail struct {
	Total, Agent, Judge EvaluationSettlement
	ByCase              map[string]EvaluationCaseDetail
	// ByModel and ByUser split Total by the model and by the caller (issue
	// 4144). Each split covers every call and every ledger row of the run, so
	// its billed costs add up to Total's. The key of the rows that name no
	// model or no user is the zero value.
	ByModel map[ModelRef]EvaluationSettlement
	ByUser  map[string]EvaluationSettlement
}

// ModelRef names one model of one provider.
type ModelRef struct{ Provider, Model string }

type callKey struct {
	execution, provider, model string
	prompt, completion         int64
}

// modelKey is what a call with no token count is matched on.
type modelKey struct {
	execution, provider, model string
}

type stepKey struct {
	execution          string
	prompt, completion int64
}

type agentKey struct {
	named bool
	depth int
	name  string
}

type bill struct {
	expected, billed, nano int64
	unpriced, unlogged     bool
	// uncounted: a call with no token count has no ledger row.
	uncounted bool
}

func (b *bill) add(other bill) {
	b.expected += other.expected
	b.billed += other.billed
	b.nano += other.nano
	b.unpriced = b.unpriced || other.unpriced
	b.unlogged = b.unlogged || other.unlogged
	b.uncounted = b.uncounted || other.uncounted
}

// bills are the sums of a split, by its key.
type bills[K comparable] map[K]*bill

func (b bills[K]) add(key K, part bill) {
	if b[key] == nil {
		b[key] = &bill{}
	}
	b[key].add(part)
}

func settleSplit[K comparable](rows EvaluationRows, split bills[K]) map[K]EvaluationSettlement {
	out := make(map[K]EvaluationSettlement, len(split))
	for key, sums := range split {
		out[key] = rows.settle(*sums)
	}
	return out
}

type agentTally struct {
	figures EvaluationAgentFigures
	models  map[string]bool
	nano    int64
}

type caseTally struct {
	agent, judge bill
	agents       map[agentKey]*agentTally
	named        bool
}

func (c *caseTally) of(key agentKey) *agentTally {
	tally := c.agents[key]
	if tally == nil {
		tally = &agentTally{models: map[string]bool{}}
		if key.named {
			depth := key.depth
			tally.figures.AgentDepth, tally.figures.AgentName = &depth, key.name
		}
		c.agents[key] = tally
	}
	return tally
}

// SettleEvaluation matches a run's calls to its ledger rows and to the steps
// that name an agent.
//
// The log and the ledger share no id, but the gateway writes the same execution
// id, provider, model and token counts to both, so rows are matched on those,
// one to one. Two identical calls are interchangeable: the sums are the same
// whichever is matched. A ledger row that no logged call matches is still money
// that was billed, so it is part of the cost.
//
// A stream the caller cut (a case that reached its time limit) is logged when
// the caller leaves, with no token count, and billed after that. Such a call
// takes a ledger row of its execution, provider and model that no other call
// and no unlogged step explains.
func SettleEvaluation(rows EvaluationRows) EvaluationDetail {
	var total, agent, judge bill
	cases := map[string]*caseTally{}
	models, users := bills[ModelRef]{}, bills[string]{}
	at := func(executionID string) (*caseTally, bool) {
		caseID, isJudge := evaluationCaseOf(executionID, rows.Cases)
		tally := cases[caseID]
		if tally == nil {
			tally = &caseTally{agents: map[agentKey]*agentTally{}}
			cases[caseID] = tally
		}
		return tally, isJudge
	}
	charge := func(executionID string, part bill) *caseTally {
		tally, isJudge := at(executionID)
		total.add(part)
		if isJudge {
			judge.add(part)
			tally.judge.add(part)
			return nil
		}
		agent.add(part)
		tally.agent.add(part)
		return tally
	}

	// The agent of each model step that used tokens, by what its call is matched
	// on. A step that names no agent is matched too: its call must be logged.
	steps := map[stepKey][]agentKey{}
	for _, step := range rows.Steps {
		var key agentKey
		if step.AgentDepth != nil {
			key = agentKey{named: true, depth: *step.AgentDepth, name: step.AgentName}
			tally, _ := at(step.ExecutionID)
			tally.named = true
			figures := tally.of(key)
			if !step.Model {
				figures.figures.ToolCalls++
			}
		}
		if !step.Model {
			continue
		}
		if step.PromptTokens+step.CompletionTokens > 0 {
			match := stepKey{step.ExecutionID, step.PromptTokens, step.CompletionTokens}
			steps[match] = append(steps[match], key)
		}
	}
	ledger := map[callKey][]EvaluationBill{}
	for _, row := range rows.Bills {
		key := callKey{row.ExecutionID, row.Provider, row.Model, row.PromptTokens, row.CompletionTokens}
		ledger[key] = append(ledger[key], row)
	}

	record := func(call EvaluationCall, part bill) {
		models.add(ModelRef{call.Provider, call.Model}, part)
		users.add(call.UserID, part)
		tally := charge(call.ExecutionID, part)
		if tally == nil {
			return
		}
		var who agentKey
		match := stepKey{call.ExecutionID, call.PromptTokens, call.CompletionTokens}
		if waiting := steps[match]; len(waiting) > 0 {
			who, steps[match] = waiting[0], waiting[1:]
		}
		row := tally.of(who)
		row.figures.LLMCalls++
		row.figures.PromptTokens += call.PromptTokens
		row.figures.CompletionTokens += call.CompletionTokens
		row.nano += part.nano
		if call.Model != "" {
			row.models[call.Model] = true
		}
	}

	var uncounted []EvaluationCall
	for _, call := range rows.Calls {
		if call.PromptTokens+call.CompletionTokens == 0 {
			if call.Failed {
				record(call, bill{})
			} else {
				uncounted = append(uncounted, call)
			}
			continue
		}
		// A call the catalogue does not price is billed at a fallback rate.
		part := bill{unpriced: call.Unpriced}
		key := callKey{call.ExecutionID, call.Provider, call.Model, call.PromptTokens, call.CompletionTokens}
		if waiting := ledger[key]; len(waiting) > 0 {
			ledger[key] = waiting[1:]
			part.billed, part.expected, part.nano = 1, 1, waiting[0].NanoUSD
			// A ledger row of zero for a call that has a price is not a cost
			// of zero that anyone can check.
			part.unpriced = part.unpriced || (part.nano <= 0 && !call.Free)
		} else if !call.Free {
			part.expected = 1
		}
		record(call, part)
	}
	for _, call := range uncounted {
		part := bill{expected: 1}
		if nano, found := takeSpareBill(ledger, steps, modelKey{call.ExecutionID, call.Provider, call.Model}); found {
			part.billed, part.nano, part.unpriced = 1, nano, call.Unpriced || nano <= 0
		} else {
			part.uncounted = true
		}
		record(call, part)
	}
	for key, waiting := range ledger {
		for _, row := range waiting {
			part := bill{nano: row.NanoUSD}
			models.add(ModelRef{row.Provider, row.Model}, part)
			users.add(row.UserID, part)
			if tally := charge(key.execution, part); tally != nil {
				tally.of(agentKey{}).nano += row.NanoUSD
			}
		}
	}
	for key, waiting := range steps {
		if len(waiting) > 0 {
			charge(key.execution, bill{unlogged: true})
		}
	}
	if total.unlogged {
		// Nothing says which model or person the lost call belongs to, so no
		// row of these splits can claim to be complete.
		for _, sums := range models {
			sums.unlogged = true
		}
		for _, sums := range users {
			sums.unlogged = true
		}
	}

	detail := EvaluationDetail{
		Total: rows.settle(total), Agent: rows.settle(agent), Judge: rows.settle(judge),
		ByCase:  make(map[string]EvaluationCaseDetail, len(cases)),
		ByModel: settleSplit(rows, models), ByUser: settleSplit(rows, users),
	}
	for caseID, tally := range cases {
		entry := EvaluationCaseDetail{Agent: rows.settle(tally.agent), Judge: rows.settle(tally.judge)}
		if tally.named {
			entry.ByAgent = agentRows(tally.agents, entry.Agent.State == faults.EvaluationCostSettled)
		}
		detail.ByCase[caseID] = entry
	}
	return detail
}

// takeSpareBill takes the smallest ledger row of an execution and model that no
// logged call matched. A row that a step with the same token counts still waits
// for is that step's: its call was not logged, and the row stays.
func takeSpareBill(ledger map[callKey][]EvaluationBill, steps map[stepKey][]agentKey, of modelKey) (int64, bool) {
	var (
		best  callKey
		at    int
		found bool
	)
	for key, waiting := range ledger {
		if (modelKey{key.execution, key.provider, key.model}) != of ||
			len(waiting) <= len(steps[stepKey{key.execution, key.prompt, key.completion}]) {
			continue
		}
		for index, row := range waiting {
			if !found || row.NanoUSD < ledger[best][at].NanoUSD {
				best, at, found = key, index, true
			}
		}
	}
	if !found {
		return 0, false
	}
	nano := ledger[best][at].NanoUSD
	ledger[best] = slices.Concat(ledger[best][:at], ledger[best][at+1:])
	return nano, true
}

// settle gives a scope's sums their state.
func (rows EvaluationRows) settle(sums bill) EvaluationSettlement {
	out := EvaluationSettlement{ExpectedCalls: sums.expected, BilledCalls: sums.billed}
	unknown := func(reason faults.Code) EvaluationSettlement {
		out.State, out.Reason = faults.EvaluationCostUnknown, reason
		return out
	}
	missing := sums.expected > sums.billed
	switch {
	case rows.LedgerMissing:
		return unknown(faults.EvaluationCostLedgerUnavailable)
	case rows.FinishedAt == nil || rows.Now.Before(rows.FinishedAt.Add(SettlementGrace)):
		out.State = faults.EvaluationCostSettling
	case sums.unlogged:
		return unknown(faults.EvaluationCostCallsMissing)
	case sums.unpriced:
		return unknown(faults.EvaluationCostUnpriced)
	case missing && rows.Now.Before(rows.FinishedAt.Add(SettlementDeadline)):
		out.State = faults.EvaluationCostSettling
	case sums.uncounted:
		return unknown(faults.EvaluationCostUnpriced)
	case missing:
		return unknown(faults.EvaluationCostRowsMissing)
	default:
		nano := sums.nano
		out.State, out.BilledNanoUSD = faults.EvaluationCostSettled, &nano
	}
	return out
}

// agentRows lists the run's own agent first, then its sub-agents by depth and
// name, and the calls no step names last.
func agentRows(agents map[agentKey]*agentTally, settled bool) []EvaluationAgentFigures {
	keys := make([]agentKey, 0, len(agents))
	for key := range agents {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		switch {
		case a.named != b.named:
			return a.named
		case a.depth != b.depth:
			return a.depth < b.depth
		}
		return a.name < b.name
	})
	out := make([]EvaluationAgentFigures, 0, len(keys))
	for _, key := range keys {
		tally := agents[key]
		row := tally.figures
		row.TotalTokens = row.PromptTokens + row.CompletionTokens
		row.Models = make([]string, 0, len(tally.models))
		for model := range tally.models {
			row.Models = append(row.Models, model)
		}
		sort.Strings(row.Models)
		if settled {
			nano := tally.nano
			row.BilledNanoUSD = &nano
		}
		out = append(out, row)
	}
	return out
}

// evaluationCaseOf names the case of a call, and whether it is a judge call,
// from its execution id: an agent run's own id, or `eval:<run>:<role>:<case>`.
func evaluationCaseOf(executionID string, cases map[string]string) (string, bool) {
	if caseID, found := cases[executionID]; found {
		return caseID, false
	}
	parts := strings.SplitN(executionID, ":", 4)
	if len(parts) < 4 {
		return "", false
	}
	return parts[3], parts[2] == "judge"
}
