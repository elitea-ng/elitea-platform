package runtimeplane

import (
	"context"
	"fmt"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
)

// stepsPastTheKeptList is 60 identical scans (the kept list) followed by two
// lookups: the first on step 61, the second on step 62.
func stepsPastTheKeptList(first, second string) (*fakeEvidence, fakeContent) {
	records := make([]runevidence.Record, 0, 62)
	for seq := int64(1); seq <= 60; seq++ {
		records = append(records, record(seq, runevidence.KindToolCall, "scan", `{"error": null}`))
	}
	content := fakeContent{}
	for index, body := range []string{first, second} {
		lookup := record(int64(61+index), runevidence.KindToolCall, "lookup", `{"error": null}`)
		lookup.StepID = fmt.Sprintf("lookup-%d", index)
		key := fmt.Sprintf("k/in-%d", index)
		lookup.Inputs = runevidence.ContentMeta{ObjectKey: key, Digest: digestOf(body), Size: int64(len(body))}
		content[key] = body
		records = append(records, lookup)
	}
	return &fakeEvidence{records: records}, content
}

// Issue 4135, the comment on it: the stored list keeps 60 steps, and the
// arguments of the calls after them must still be readable for a rule.
func TestRuleToolsReadArgumentsPastTheKeptList(t *testing.T) {
	t.Parallel()

	read := func(ruleTools []string, allowed bool) ([]evaluation.AgentStep, *fakeEvidence) {
		evidence, content := stepsPastTheKeptList(`{"id":"A"}`, `{"id":"B"}`)
		request := keepRequest()
		request.RuleTools = ruleTools
		result, err := copyRunner(evidence, content, allowed).RunCase(context.Background(), request)
		if err != nil || len(result.Steps) != 62 {
			t.Fatalf("steps %d, err %v", len(result.Steps), err)
		}
		return result.Steps, evidence
	}

	steps, evidence := read([]string{"lookup"}, true)
	if steps[60].Input != `{"id":"A"}` || steps[61].Input != `{"id":"B"}` {
		t.Fatalf("the arguments of the calls past the kept list = %q, %q", steps[60].Input, steps[61].Input)
	}
	if len(evidence.reads) != 2 {
		t.Errorf("only the two rule calls are read and audited, got %d reads", len(evidence.reads))
	}
	if steps[59].Input != "" {
		t.Errorf("a scan, which no rule names, was read: %q", steps[59].Input)
	}

	if without, _ := read(nil, true); without[60].Input != "" || without[61].Input != "" {
		t.Errorf("without a rule the inputs past the kept list are still not read: %q", without[60].Input)
	}
	if denied, _ := read([]string{"lookup"}, false); denied[60].Input != "" {
		t.Errorf("an author without runs.evidence.read had a rule argument read: %q", denied[60].Input)
	}
}
