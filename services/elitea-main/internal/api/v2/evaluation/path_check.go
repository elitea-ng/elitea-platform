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
	// Match is how the required calls are compared with the calls made: one of
	// the PathMatch values. Empty is PathMatchSuperset.
	Match string `json:"match,omitempty"`
	// AllowedRepeats is how many times the case may repeat a call it already
	// made (the same tool with the same arguments, retries included).
	AllowedRepeats *int `json:"allowed_repeats,omitempty"`
}

// How the required calls are compared with the calls the agent made.
const (
	// PathMatchSuperset: every required call was made, in any order, and other
	// calls are allowed.
	PathMatchSuperset = "superset"
	// PathMatchInOrder: the required calls were made in the order listed. Other
	// calls may come between them.
	PathMatchInOrder = "in_order"
	// PathMatchExact: the calls made are the required calls, in the order
	// listed, and no other.
	PathMatchExact = "exact"
)

// The rule names of the match and the repeats.
const (
	PathRuleOrder          = "order"
	PathRuleExact          = "exact"
	PathRuleAllowedRepeats = "allowed_repeats"
)

// comparesOrder reports whether the order of the required calls is a rule.
func (p *ExpectedPath) comparesOrder() bool {
	return p.Match == PathMatchInOrder || p.Match == PathMatchExact
}

// IsEmpty reports whether the case has no rule at all.
func (p *ExpectedPath) IsEmpty() bool {
	return p == nil || (len(p.RequiredCalls) == 0 && len(p.ForbiddenTools) == 0 && p.MaxToolCalls == nil &&
		p.AllowedRepeats == nil && !p.comparesOrder())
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
	if p.Match == PathMatchSuperset {
		p.Match = "" // the default is not stored
	}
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
	if p.AllowedRepeats != nil && (*p.AllowedRepeats < 0 || *p.AllowedRepeats > MaxToolCallsBudget) {
		return apierr.BadRequest(fmt.Sprintf("expected_path.allowed_repeats is a whole number from 0 to %d", MaxToolCallsBudget))
	}
	switch p.Match {
	case "", PathMatchSuperset:
	case PathMatchInOrder, PathMatchExact:
		if len(p.RequiredCalls) == 0 {
			return apierr.BadRequest(fmt.Sprintf("expected_path.match %q needs at least one required call", p.Match))
		}
	default:
		return apierr.BadRequest("expected_path.match is superset, in_order or exact")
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
	// tool, the match, the allowed repeats and the call budget).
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
	if path.AllowedRepeats != nil {
		check.Rules++
	}
	if path.comparesOrder() {
		check.Rules++
	}
	var made []AgentStep
	calls := map[string][]AgentStep{}
	for _, step := range steps {
		if !step.IsToolStep() {
			continue
		}
		check.ToolCalls++
		made = append(made, step)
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
	// The order is judged only when every required call is known to be there: a
	// call that is missing is named above, and once is enough.
	if len(check.Broken) == 0 && path.comparesOrder() {
		broken, unread := judgeOrder(path, made)
		if broken != nil {
			check.Broken = append(check.Broken, *broken)
		} else if unread && unreadable == "" {
			unreadable = "the arguments of a required call were not kept, so the order of the calls cannot be judged; " +
				"the suite must keep tool outputs and the run's author needs runs.evidence.read"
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
	if repeats := repeatedCalls(made); path.AllowedRepeats != nil && repeats > *path.AllowedRepeats {
		check.Broken = append(check.Broken, PathBreak{
			Rule: PathRuleAllowedRepeats, Detail: fmt.Sprintf("repeated calls %d / allowed %d", repeats, *path.AllowedRepeats)})
	}
	if len(check.Broken) == 0 && unreadable != "" {
		return PathCheck{Skipped: unreadable, Rules: check.Rules, ToolCalls: check.ToolCalls}
	}
	return check
}

// judgeOrder judges the in_order and exact matches. It returns the broken rule,
// or unread when only arguments that were not kept stand in the way: the order
// holds if they match and does not if they do not.
func judgeOrder(path *ExpectedPath, made []AgentStep) (*PathBreak, bool) {
	if orderHolds(path, made, false) {
		return nil, false
	}
	if orderHolds(path, made, true) {
		return nil, true
	}
	names := make([]string, 0, len(path.RequiredCalls))
	for _, call := range path.RequiredCalls {
		names = append(names, call.Tool)
	}
	listed := strings.Join(names, ", ")
	if path.Match == PathMatchExact {
		return &PathBreak{Rule: PathRuleExact, Detail: fmt.Sprintf("exact path: the calls were not %s and nothing else", listed)}, false
	}
	return &PathBreak{Rule: PathRuleOrder, Detail: fmt.Sprintf("required order: %s was not followed", listed)}, false
}

// orderHolds reports whether the calls made follow the required calls. A call
// whose arguments were not kept matches only when lenient.
func orderHolds(path *ExpectedPath, made []AgentStep, lenient bool) bool {
	if path.Match == PathMatchExact && len(made) != len(path.RequiredCalls) {
		return false
	}
	next := 0
	for _, step := range made {
		if next == len(path.RequiredCalls) {
			break
		}
		if callMatches(path.RequiredCalls[next], step, lenient) {
			next++
		} else if path.Match == PathMatchExact {
			return false
		}
	}
	return next == len(path.RequiredCalls)
}

func callMatches(required ExpectedCall, step AgentStep, lenient bool) bool {
	if step.Name != required.Tool {
		return false
	}
	if len(required.Arguments) == 0 {
		return true
	}
	if step.Input == "" {
		return lenient
	}
	return argumentsContain(step.Input, required.Arguments)
}

// repeatedCalls counts the calls that repeat an earlier one: the retries and
// the redundant calls of BuildTrajectory together, so the rule and the figures
// of the scorecard agree. A call with no recorded arguments digest repeats an
// earlier one only when that one failed.
func repeatedCalls(made []AgentStep) int {
	repeats := 0
	lastFailed := map[string]bool{}
	for _, step := range made {
		call := step.Kind + "\x00" + step.ToolkitID + "\x00" + step.Name + "\x00" + step.InputsDigest
		if failedBefore, seen := lastFailed[call]; seen && (failedBefore || step.InputsDigest != "") {
			repeats++
		}
		lastFailed[call] = step.Error != ""
	}
	return repeats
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
