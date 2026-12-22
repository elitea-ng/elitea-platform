package evaluation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The expected tool path of a case (issue 4135).
//
// JUDGED BY CODE, never by a model, on EVERY step of the case's agent run. The
// stored step list of a result keeps only the first maxTrajectoryItems steps
// (BuildTrajectory); the rules are judged on the full list before it is cut, so
// a call at step 61 counts, a forbidden tool at step 200 is caught and the
// call budget is counted over every call.

// Bounds on the rules of one case, so a body always fits the column and a typo
// is refused instead of stored.
const (
	MaxRequiredCalls   = 20
	MaxForbiddenTools  = 50
	MaxPathToolName    = 128
	MaxToolCallsBudget = 1000
	// MaxExpectedArgumentsBytes bounds the JSON of one required call's
	// arguments.
	MaxExpectedArgumentsBytes = 4 << 10
	// MaxRuleArgumentReads bounds how many stored inputs past the kept list
	// one case reads to judge its rules (see AgentRunRequest.RuleTools).
	MaxRuleArgumentReads = 200
)

// The rule names a result and its evidence use.
const (
	PathRuleRequiredCall      = "required_call"
	PathRuleRequiredArguments = "required_call_arguments"
	PathRuleForbiddenTool     = "forbidden_tool"
	PathRuleMaxToolCalls      = "max_tool_calls"
)

// ExpectedCall is one tool the agent must call at least once, optionally with
// arguments (a subset of the call's masked arguments).
type ExpectedCall struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// ExpectedPath is the rules of one case. Every part is optional.
type ExpectedPath struct {
	RequiredCalls  []ExpectedCall `json:"required_calls,omitempty"`
	ForbiddenTools []string       `json:"forbidden_tools,omitempty"`
	MaxToolCalls   *int           `json:"max_tool_calls,omitempty"`
}

// IsEmpty reports whether the case has no rule at all.
func (p *ExpectedPath) IsEmpty() bool {
	return p == nil || (len(p.RequiredCalls) == 0 && len(p.ForbiddenTools) == 0 && p.MaxToolCalls == nil)
}

// Normalize trims tool names and drops empty entries and repeats.
func (p *ExpectedPath) Normalize() {
	if p == nil {
		return
	}
	seen := map[string]bool{}
	forbidden := make([]string, 0, len(p.ForbiddenTools))
	for _, name := range p.ForbiddenTools {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		forbidden = append(forbidden, name)
	}
	p.ForbiddenTools = forbidden
	for index := range p.RequiredCalls {
		p.RequiredCalls[index].Tool = strings.TrimSpace(p.RequiredCalls[index].Tool)
		if len(p.RequiredCalls[index].Arguments) == 0 {
			p.RequiredCalls[index].Arguments = nil
		}
	}
}

// Validate refuses rules that cannot be judged or do not fit their column.
func (p *ExpectedPath) Validate() error {
	if p == nil {
		return nil
	}
	if len(p.RequiredCalls) > MaxRequiredCalls {
		return apierr.BadRequest(fmt.Sprintf("expected_path.required_calls holds at most %d calls", MaxRequiredCalls))
	}
	if len(p.ForbiddenTools) > MaxForbiddenTools {
		return apierr.BadRequest(fmt.Sprintf("expected_path.forbidden_tools holds at most %d tools", MaxForbiddenTools))
	}
	for _, call := range p.RequiredCalls {
		if call.Tool == "" {
			return apierr.BadRequest("expected_path.required_calls: every call names a tool")
		}
		if len(call.Tool) > MaxPathToolName {
			return apierr.BadRequest(fmt.Sprintf("expected_path: a tool name is at most %d characters", MaxPathToolName))
		}
		if len(call.Arguments) > 0 {
			encoded, err := json.Marshal(call.Arguments)
			if err != nil || len(encoded) > MaxExpectedArgumentsBytes {
				return apierr.BadRequest(fmt.Sprintf("expected_path: the arguments of one call are at most %d bytes of JSON", MaxExpectedArgumentsBytes))
			}
		}
	}
	for _, name := range p.ForbiddenTools {
		if len(name) > MaxPathToolName {
			return apierr.BadRequest(fmt.Sprintf("expected_path: a tool name is at most %d characters", MaxPathToolName))
		}
	}
	if p.MaxToolCalls != nil && (*p.MaxToolCalls < 0 || *p.MaxToolCalls > MaxToolCallsBudget) {
		return apierr.BadRequest(fmt.Sprintf("expected_path.max_tool_calls is a whole number from 0 to %d", MaxToolCallsBudget))
	}
	required := map[string]bool{}
	for _, call := range p.RequiredCalls {
		required[call.Tool] = true
	}
	for _, name := range p.ForbiddenTools {
		if required[name] {
			return apierr.BadRequest(fmt.Sprintf("expected_path: %q is both required and forbidden", name))
		}
	}
	return nil
}

// RuleTools names the tools whose arguments a rule compares. The runner reads
// the stored inputs of those tools past the kept list, so a rule on call 61 is
// judged on what that call carried.
func (p *ExpectedPath) RuleTools() []string {
	if p == nil {
		return nil
	}
	var tools []string
	seen := map[string]bool{}
	for _, call := range p.RequiredCalls {
		if len(call.Arguments) > 0 && !seen[call.Tool] {
			seen[call.Tool] = true
			tools = append(tools, call.Tool)
		}
	}
	return tools
}

// PathBreak is one broken rule: its kind and a sentence naming it. The
// sentence names tools and argument NAMES, never an argument value.
type PathBreak struct {
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// PathCheck is what judging one case's rules found.
type PathCheck struct {
	// Skipped is why the rules could not be judged; empty when they were.
	Skipped string
	// Broken lists every rule the case broke; empty means all held.
	Broken []PathBreak
	// ToolCalls is the case's tool calls, over every step.
	ToolCalls int
	// Rules is how many rules the case has (each required call, each forbidden
	// tool and the call budget).
	Rules int
}

// Passed reports whether the rules were judged and none is broken.
func (c PathCheck) Passed() bool { return c.Skipped == "" && len(c.Broken) == 0 }

// Reason is the sentence a result carries: the broken rules, or that all held.
func (c PathCheck) Reason() string {
	if len(c.Broken) == 0 {
		return fmt.Sprintf("all %d rule(s) of the expected path held over %d tool call(s)", c.Rules, c.ToolCalls)
	}
	parts := make([]string, 0, len(c.Broken))
	for _, broken := range c.Broken {
		parts = append(parts, broken.Detail)
	}
	return strings.Join(parts, "; ")
}

// Evidence is the bounded record stored on a result (`evidence.path_check`).
func (c PathCheck) Evidence() map[string]any {
	broken := make([]map[string]any, 0, len(c.Broken))
	for _, entry := range c.Broken {
		broken = append(broken, map[string]any{"rule": entry.Rule, "detail": cleanText(entry.Detail)})
	}
	figures := map[string]any{"rules": c.Rules, "tool_calls": c.ToolCalls, "broken": broken}
	if c.Skipped != "" {
		figures["skipped"] = c.Skipped
	}
	return figures
}

// Judgement reasons of a path result that is not a pass or a fail.
const (
	PathSkippedNoRules     = "this case has no expected path rules"
	PathSkippedNoSteps     = "this run did not execute the agent with tools, so there are no steps to judge the path on; use the runtime_plane execution mode"
	PathSkippedNoStepsKept = "the run recorded no steps for this case"
)

// CheckPath judges the rules on ALL steps. A rule is broken only when the
// steps prove it. An arguments rule whose candidate calls carry no readable
// arguments is not judged (Skipped) unless another rule is broken for certain.
func CheckPath(path *ExpectedPath, steps []AgentStep) PathCheck {
	if path.IsEmpty() {
		return PathCheck{Skipped: PathSkippedNoRules}
	}
	if len(steps) == 0 {
		return PathCheck{Skipped: PathSkippedNoStepsKept}
	}
	check := PathCheck{Rules: len(path.RequiredCalls) + len(path.ForbiddenTools)}
	if path.MaxToolCalls != nil {
		check.Rules++
	}
	calls := map[string][]AgentStep{}
	for _, step := range steps {
		if !step.IsToolStep() {
			continue
		}
		check.ToolCalls++
		calls[step.Name] = append(calls[step.Name], step)
	}
	unreadable := ""
	for _, required := range path.RequiredCalls {
		candidates := calls[required.Tool]
		if len(candidates) == 0 {
			check.Broken = append(check.Broken, PathBreak{
				Rule: PathRuleRequiredCall, Detail: fmt.Sprintf("required call: %s was not called", required.Tool)})
			continue
		}
		if len(required.Arguments) == 0 {
			continue
		}
		matched, unread := false, 0
		for _, candidate := range candidates {
			if candidate.Input == "" {
				unread++
				continue
			}
			if argumentsContain(candidate.Input, required.Arguments) {
				matched = true
				break
			}
		}
		switch {
		case matched:
		case unread > 0:
			if unreadable == "" {
				unreadable = fmt.Sprintf("the arguments of %d call(s) of %s were not kept, so the required arguments (%s) cannot be judged; "+
					"the suite must keep tool outputs and the run's author needs runs.evidence.read",
					unread, required.Tool, strings.Join(argumentNames(required.Arguments), ", "))
			}
		default:
			check.Broken = append(check.Broken, PathBreak{
				Rule: PathRuleRequiredArguments,
				Detail: fmt.Sprintf("required call: %s was never called with the required arguments (%s)",
					required.Tool, strings.Join(argumentNames(required.Arguments), ", "))})
		}
	}
	for _, name := range path.ForbiddenTools {
		if called := len(calls[name]); called > 0 {
			check.Broken = append(check.Broken, PathBreak{
				Rule: PathRuleForbiddenTool, Detail: fmt.Sprintf("forbidden tool called: %s (%d time(s))", name, called)})
		}
	}
	if path.MaxToolCalls != nil && check.ToolCalls > *path.MaxToolCalls {
		check.Broken = append(check.Broken, PathBreak{
			Rule: PathRuleMaxToolCalls, Detail: fmt.Sprintf("tool calls %d / budget %d", check.ToolCalls, *path.MaxToolCalls)})
	}
	if len(check.Broken) == 0 && unreadable != "" {
		return PathCheck{Skipped: unreadable, Rules: check.Rules, ToolCalls: check.ToolCalls}
	}
	return check
}

func argumentNames(arguments map[string]any) []string {
	names := make([]string, 0, len(arguments))
	for name := range arguments {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// argumentsContain reports whether the masked JSON of a call carries every
// name and value of the expected arguments (a subset match). A masked value
// never matches the value an author requires: the check cannot see what masking
// hid, and the stored copy holds the mask in its place.
func argumentsContain(actualJSON string, expected map[string]any) bool {
	var actual any
	decoder := json.NewDecoder(bytes.NewReader([]byte(actualJSON)))
	decoder.UseNumber()
	if decoder.Decode(&actual) != nil {
		return false
	}
	return subset(normalizeExpected(expected), actual)
}

// normalizeExpected round-trips the stored value through JSON numbers so a
// number written 1 and one written 1.0 are the same.
func normalizeExpected(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return value
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var out any
	if decoder.Decode(&out) != nil {
		return value
	}
	return out
}

func subset(expected, actual any) bool {
	switch want := expected.(type) {
	case map[string]any:
		have, ok := actual.(map[string]any)
		if !ok {
			return false
		}
		for key, wantValue := range want {
			haveValue, present := have[key]
			if !present || !subset(wantValue, haveValue) {
				return false
			}
		}
		return true
	case []any:
		have, ok := actual.([]any)
		if !ok || len(have) != len(want) {
			return false
		}
		for index := range want {
			if !subset(want[index], have[index]) {
				return false
			}
		}
		return true
	case json.Number:
		have, ok := actual.(json.Number)
		if !ok {
			return false
		}
		a, errA := want.Float64()
		b, errB := have.Float64()
		return errA == nil && errB == nil && math.Abs(a-b) < 1e-9
	case string:
		have, ok := actual.(string)
		return ok && have == want && !carriesMaskToken(want)
	default:
		return expected == actual
	}
}

// carriesMaskToken reports whether a required value holds one of the tokens a
// masked value is stored as. The stored copy holds such a token in the place of
// what masking hid, so a rule that requires the token itself would match a call
// whose real value the check never saw: it must read as broken, never as held.
func carriesMaskToken(value string) bool {
	for _, token := range []string{mask.TokenSecret, mask.TokenEmail, mask.TokenPhone, mask.TokenCard, mask.TokenIBAN} {
		if strings.Contains(value, token) {
			return true
		}
	}
	return false
}
