package runtimeplane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
)

// Shapes of credentials, split so that no scanner reads this file as a leak.
const (
	shapeToken = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	shapeKey   = "sk-" + "abcdefghijklmnopqrstuvwxyz0123456789ABCD"
)

func TestMaskArgumentsNeverKeepsASecretOrPersonalData(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(map[string]any{
		"query":    "open issues",
		"password": "hunter2",
		"api_key":  12345678,
		"Cookie":   "session=abc",
		"nested":   map[string]any{"list": []any{map[string]any{"client_secret": "s3cr3t-value"}}},
		"payload":  `{"token":"inner-token-value","title":"kept title"}`,
		"command":  "curl -H 'Authorization: Bearer " + shapeToken + "' https://api.example.test",
		"notes":    "use " + shapeKey + " for now",
		"url":      "https://bob:p4ssw0rd@db.example.test/x",
		"to":       "jane.doe@mail.northwind.dev",
		"limit":    json.Number("9007199254740993"),
	})
	if err != nil {
		t.Fatal(err)
	}

	got := maskArguments(raw)

	for _, leaked := range []string{
		"hunter2", "12345678", "session=abc", "s3cr3t-value", "inner-token-value", shapeToken, shapeKey, "p4ssw0rd", "jane.doe",
	} {
		if strings.Contains(got, leaked) {
			t.Errorf("%q is in the masked arguments: %s", leaked, got)
		}
	}
	for _, kept := range []string{"open issues", "kept title", "db.example.test", "for now", "9007199254740993"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%q is missing: %s", kept, got)
		}
	}
	if !json.Valid([]byte(got)) {
		t.Errorf("not JSON: %s", got)
	}
}

func TestMaskArgumentsFailsClosed(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"cut JSON":  `{"password":"hunt`,
		"not JSON":  `password=hunter2`,
		"two":       `{"a":1} {"b":2}`,
		"empty":     ``,
		"no values": `{}`,
		"too deep":  strings.Repeat(`{"a":`, maxArgumentDepth+2) + `"x"` + strings.Repeat(`}`, maxArgumentDepth+2),
	} {
		if got := maskArguments([]byte(raw)); got != "" {
			t.Errorf("%s: kept %q", name, got)
		}
	}
}

func argumentRecord(body string) runevidence.Record {
	tool := record(1, runevidence.KindToolCall, "fetch", `{"agent_depth": 0, "tool_call_id": "c1"}`)
	tool.Inputs = runevidence.ContentMeta{ObjectKey: "k/in", Digest: digestOf(body), Size: int64(len(body))}
	return tool
}

func TestToolArgumentsFollowTheEvidenceRules(t *testing.T) {
	t.Parallel()

	const body = `{"q":"weather"}`
	inputOf := func(evidence *fakeEvidence, content fakeContent, allowed bool, request evaluation.AgentRunRequest) string {
		result, err := copyRunner(evidence, content, allowed).RunCase(context.Background(), request)
		if err != nil || len(result.Steps) != 1 {
			t.Fatalf("steps %d, err %v", len(result.Steps), err)
		}
		return result.Steps[0].Input
	}
	rows := func() *fakeEvidence { return &fakeEvidence{records: []runevidence.Record{argumentRecord(body)}} }
	stored := fakeContent{"k/in": body}

	audited := rows()
	if got := inputOf(audited, stored, true, keepRequest()); got != body {
		t.Fatalf("permitted arguments = %q", got)
	}
	if len(audited.reads) != 1 || audited.sides[0] != runevidence.SideInputs {
		t.Errorf("the arguments read was not audited as an inputs read: %v %v", audited.reads, audited.sides)
	}
	if got := inputOf(rows(), stored, false, keepRequest()); got != "" {
		t.Errorf("an author without runs.evidence.read had arguments copied: %q", got)
	}
	dropped := keepRequest()
	dropped.KeepToolOutputs = false
	if got := inputOf(rows(), stored, true, dropped); got != "" {
		t.Errorf("arguments were kept although the suite keeps no tool content: %q", got)
	}
	failedAudit := rows()
	failedAudit.auditErr = errors.New("audit down")
	if got := inputOf(failedAudit, stored, true, keepRequest()); got != "" {
		t.Errorf("arguments were copied although the audit write failed: %q", got)
	}
	if got := inputOf(rows(), fakeContent{"k/in": `{"q":"other"}`}, true, keepRequest()); got != "" {
		t.Errorf("arguments that do not match their digest were copied: %q", got)
	}
	cut := rows()
	cut.records[0].Inputs.Truncated = true
	if got := inputOf(cut, stored, true, keepRequest()); got != "" {
		t.Errorf("arguments the worker cut were copied: %q", got)
	}
}

func TestStepsCarryTheirAgentOnlyWhenTheWorkerSaysSo(t *testing.T) {
	t.Parallel()

	evidence := &fakeEvidence{records: []runevidence.Record{
		record(1, runevidence.KindModelCall, "m", `{"agent_depth":1,"agent_name":"Researcher","parent_tool_call_id":"c1","tool_calls":2}`),
		record(2, runevidence.KindDelegation, "Researcher", `{"agent_depth":0,"tool_call_id":"c1"}`),
		record(3, runevidence.KindDelegation, "Researcher", `{"tool_call_id":"c1"}`),
	}}
	result, err := copyRunner(evidence, fakeContent{}, true).RunCase(context.Background(), keepRequest())
	if err != nil || len(result.Steps) != 3 {
		t.Fatalf("steps %d, err %v", len(result.Steps), err)
	}
	child, parent, old := result.Steps[0], result.Steps[1], result.Steps[2]
	if child.AgentDepth == nil || *child.AgentDepth != 1 || child.AgentName != "Researcher" ||
		child.ParentCallID != "c1" || child.RequestedCalls != 2 {
		t.Errorf("sub-agent step = %+v", child)
	}
	if parent.AgentDepth == nil || *parent.AgentDepth != 0 || parent.CallID != "c1" {
		t.Errorf("parent step = %+v", parent)
	}
	if old.AgentDepth != nil || old.CallID != "" || old.AgentName != "" {
		t.Errorf("a step from an older worker names an agent: %+v", old)
	}
}
