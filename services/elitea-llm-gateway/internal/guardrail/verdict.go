package guardrail

import (
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// Outcomes of one detector run: the shared vocabulary
// (libs/go/guardrailoutcome, issue 2487), which the SQL CHECK of
// gateway.guardrail_verdicts and every reader in elitea-main also use.
const (
	OutcomePass        = guardrailoutcome.Pass
	OutcomeFlagged     = guardrailoutcome.Flagged
	OutcomeWarned      = guardrailoutcome.Warned
	OutcomeMasked      = guardrailoutcome.Masked
	OutcomeBlocked     = guardrailoutcome.Blocked
	OutcomeErrorOpen   = guardrailoutcome.ErrorOpen
	OutcomeErrorClosed = guardrailoutcome.ErrorClosed
)

// LabelDetectorError is the label of a verdict whose detector failed.
const LabelDetectorError = "detector_error"

// LabelAgentUnresolved is the label of a verdict for an agent-scoped row
// that the gateway could not evaluate: the request names a run, and the agent
// of that run could not be read.
const LabelAgentUnresolved = "agent_unresolved"

// DetectorAgentScope is the detector name and type of such a verdict.
const DetectorAgentScope = "agent_scope"

// RecordScopeUnresolved records that row could not be evaluated because the
// agent of the request is not known, and returns the verdict. The row's fail
// mode decides: closed refuses (OutcomeErrorClosed), open proceeds without
// the row (OutcomeErrorOpen). The action is the row's strongest action.
func RecordScopeUnresolved(c *Collector, stage string, row *Row) *Verdict {
	v := Verdict{
		Stage: stage, Row: row.Name, Detector: DetectorAgentScope, DetectorType: DetectorAgentScope,
		Action: strongestAction(row), FailMode: row.FailMode, Labels: []string{LabelAgentUnresolved},
		Outcome: OutcomeErrorOpen,
	}
	if row.FailMode == FailClosed {
		v.Outcome = OutcomeErrorClosed
	}
	c.add(v, 0)
	return &v
}

func strongestAction(row *Row) string {
	action := ActionFlag
	for _, d := range row.Detectors {
		switch d.Action {
		case ActionBlock:
			return ActionBlock
		case ActionMask:
			action = ActionMask
		case ActionWarn:
			if action == ActionFlag {
				action = ActionWarn
			}
		}
	}
	return action
}

// Verdict is the record of one detector on one request. It is the step record
// of ADR-0042 for a guardrail: it names the detector, the labels and the
// action, and has no field that the inspected content can reach.
type Verdict struct {
	Stage        string   `json:"stage"`
	Row          string   `json:"row"`
	Detector     string   `json:"detector"`
	DetectorType string   `json:"detector_type"`
	Action       string   `json:"action"`
	Outcome      string   `json:"outcome"`
	FailMode     string   `json:"fail_mode"`
	Labels       []string `json:"labels"`
	// Slot names the detector slot (slot.go), for example prompt_injection.
	// The labels also carry it as slot:<name>.
	Slot      string  `json:"slot,omitempty"`
	Findings  int     `json:"findings"`
	MaxScore  float64 `json:"max_score"`
	LatencyMS int64   `json:"latency_ms"`
	// Runs counts the detector runs merged into this verdict: one for a
	// request body, one per evaluated window for a streamed answer.
	Runs int `json:"runs"`
	// EventID is the verdict's event id (ADR-0058 section 4, E1.1): minted
	// when the collector first sees the (stage, row, detector) key, kept by
	// every later merge, so one verdict row is one future signal. It is the
	// Nats-Msg-Id of that signal and the event_id column of
	// gateway.guardrail_verdicts. Never serialised to a caller.
	EventID uuid.UUID `json:"-"`
	// RequestEventID is the event id of the request-log row of the same
	// request (request_event_id), stamped by requestlog when the handler
	// records the verdicts. uuid.Nil when the request is not logged.
	RequestEventID uuid.UUID `json:"-"`
}

func outcomeRank(o string) int {
	switch o {
	case OutcomeFlagged:
		return 1
	case OutcomeWarned:
		return 2
	case OutcomeErrorOpen:
		return 3
	case OutcomeMasked:
		return 4
	case OutcomeBlocked:
		return 5
	case OutcomeErrorClosed:
		return 6
	}
	return 0
}

// maxVerdictLabels bounds the labels one merged verdict keeps.
const maxVerdictLabels = MaxLabels

// Collector merges the verdicts of one request: one verdict per (stage, row,
// detector), however many windows a stream evaluated. It is safe for
// concurrent use.
type Collector struct {
	mu    sync.Mutex
	order []string
	byKey map[string]*Verdict
}

// NewCollector returns an empty collector.
func NewCollector() *Collector { return &Collector{byKey: map[string]*Verdict{}} }

func (c *Collector) add(v Verdict, latency time.Duration) {
	if c == nil {
		return
	}
	v.Labels = withSlotLabel(v)
	c.mu.Lock()
	defer c.mu.Unlock()
	key := v.Stage + "\x00" + v.Row + "\x00" + v.Detector
	cur, ok := c.byKey[key]
	if !ok {
		v.LatencyMS = latency.Milliseconds()
		v.Runs = 1
		v.EventID = uuid.New()
		v.Labels = boundLabels(dedupe(v.Labels))
		c.byKey[key] = &v
		c.order = append(c.order, key)
		return
	}
	cur.Runs++
	cur.LatencyMS += latency.Milliseconds()
	cur.Findings += v.Findings
	if v.MaxScore > cur.MaxScore {
		cur.MaxScore = v.MaxScore
	}
	if outcomeRank(v.Outcome) > outcomeRank(cur.Outcome) {
		cur.Outcome = v.Outcome
	}
	cur.Labels = boundLabels(dedupe(append(cur.Labels, v.Labels...)))
}

// Verdicts returns the merged verdicts in first-seen order.
func (c *Collector) Verdicts() []Verdict {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Verdict, 0, len(c.order))
	for _, k := range c.order {
		v := *c.byKey[k]
		v.Labels = append([]string(nil), v.Labels...)
		out = append(out, v)
	}
	return out
}

func dedupe(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func boundLabels(in []string) []string {
	if len(in) > maxVerdictLabels {
		return in[:maxVerdictLabels]
	}
	return in
}
