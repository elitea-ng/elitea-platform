package agentexecution

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestProjectCurrentApplicationSkillsPreservesCurrentAgentContract(t *testing.T) {
	version := json.RawMessage(`{
		"agent_type":"agent",
		"instructions":"Use ~Release-Notes when publishing.",
		"skills":[
			{"skill_id":"00000000-0000-0000-0000-000000000001","skill_version_id":"00000000-0000-0000-0000-000000000011","name":"Release","version_name":"base","description":"Short release","icon_meta":null,"instructions":"Release instructions"},
			{"skill_id":"00000000-0000-0000-0000-000000000002","skill_version_id":"00000000-0000-0000-0000-000000000022","name":"Release-Notes","version_name":"v2","description":"Ship safely","icon_meta":{"icon":"notes"},"instructions":"Exact release-note steps"},
			{"skill_id":"00000000-0000-0000-0000-000000000003","skill_version_id":"00000000-0000-0000-0000-000000000033","name":"Blank","version_name":"base","description":"Ignored","icon_meta":null,"instructions":"   "}
		]
	}`)

	projected, err := projectCurrentApplicationSkills(
		"Please use ~release-notes and ~RELEASE-NOTES; leave ~unknown.",
		version,
		nil,
	)
	if err != nil {
		t.Fatalf("projectCurrentApplicationSkills() error = %v", err)
	}
	if projected.userInput != "Please use Release-Notes and Release-Notes; leave ~unknown." {
		t.Fatalf("user input = %q", projected.userInput)
	}

	invoked := decodeCurrentSkillList(t, projected.invoked)
	if len(invoked) != 1 || invoked[0]["name"] != "Release-Notes" ||
		invoked[0]["instructions"] != "Exact release-note steps" ||
		invoked[0]["skill_version_id"] != objectids.SkillVersionIDFromTestNumber(22).String() {
		t.Fatalf("invoked skills = %#v", invoked)
	}
	applied := decodeCurrentSkillList(t, projected.applied)
	if len(applied) != 1 || applied[0]["name"] != "Release-Notes" ||
		applied[0]["skill_id"] != objectids.SkillIDFromTestNumber(2).String() || applied[0]["icon_meta"].(map[string]any)["icon"] != "notes" {
		t.Fatalf("applied skills = %#v", applied)
	}
	if _, leaked := applied[0]["instructions"]; leaked {
		t.Fatalf("applied skill leaked instructions: %#v", applied[0])
	}

	attached := decodeCurrentSkillList(t, projected.attached)
	if len(attached) != 2 {
		t.Fatalf("attached skills = %#v", attached)
	}
	if attached[0]["name"] != "Release" || attached[0]["description"] != "Short release" {
		t.Fatalf("first attached skill = %#v", attached[0])
	}
	description, _ := attached[1]["description"].(string)
	if attached[1]["name"] != "Release-Notes" ||
		!strings.HasSuffix(description, currentInstructionReferencedSkillHint) {
		t.Fatalf("referenced attached skill = %#v", attached[1])
	}

	var projectedVersion map[string]any
	if err := json.Unmarshal(projected.versionDetails, &projectedVersion); err != nil {
		t.Fatalf("decode version: %v", err)
	}
	if projectedVersion["instructions"] != "Use Release-Notes when publishing." {
		t.Fatalf("version instructions = %#v", projectedVersion["instructions"])
	}
}

func TestProjectCurrentApplicationSkillsKeepsPipelinesDeterministic(t *testing.T) {
	version := json.RawMessage(`{
		"agent_type":"pipeline",
		"instructions":"Run ~Release-Notes in this deterministic graph.",
		"skills":[{"skill_id":"00000000-0000-0000-0000-000000000002","skill_version_id":"00000000-0000-0000-0000-000000000022","name":"Release-Notes","version_name":"v2","description":"Ship safely","icon_meta":null,"instructions":"Exact steps"}]
	}`)

	projected, err := projectCurrentApplicationSkills("~release-notes", version, nil)
	if err != nil {
		t.Fatalf("projectCurrentApplicationSkills() error = %v", err)
	}
	if projected.userInput != "Release-Notes" || len(decodeCurrentSkillList(t, projected.invoked)) != 1 {
		t.Fatalf("pipeline message projection = %q invoked=%s", projected.userInput, projected.invoked)
	}
	if attached := decodeCurrentSkillList(t, projected.attached); len(attached) != 0 {
		t.Fatalf("pipeline attached skills = %#v", attached)
	}
	var projectedVersion map[string]any
	if err := json.Unmarshal(projected.versionDetails, &projectedVersion); err != nil {
		t.Fatalf("decode version: %v", err)
	}
	if projectedVersion["instructions"] != "Run ~Release-Notes in this deterministic graph." {
		t.Fatalf("pipeline instructions changed: %#v", projectedVersion["instructions"])
	}
}

func TestConsumeCurrentInvokedSkillsUsesStrictBoundariesAndCap(t *testing.T) {
	attached := make([]map[string]any, 0, currentMaxInvokedSkills+1)
	for index := 0; index < currentMaxInvokedSkills+1; index++ {
		attached = append(attached, map[string]any{
			"skill_id": index + 1, "skill_version_id": index + 101,
			"name": "Skill-" + string(rune('A'+index)), "version_name": "base",
			"icon_meta": nil, "instructions": "instructions",
		})
	}
	cleaned, invoked := consumeCurrentInvokedSkills(
		"x~Skill-A ~~Skill-B ~Skill-Ax ~skill-a ~skill-b ~skill-c ~skill-d ~skill-e ~skill-f",
		attached,
	)
	if cleaned != "x~Skill-A ~~Skill-B ~Skill-Ax Skill-A Skill-B Skill-C Skill-D Skill-E Skill-F" {
		t.Fatalf("cleaned = %q", cleaned)
	}
	if len(invoked) != currentMaxInvokedSkills || invoked[0]["name"] != "Skill-A" ||
		invoked[currentMaxInvokedSkills-1]["name"] != "Skill-E" {
		t.Fatalf("invoked = %#v", invoked)
	}
}

func TestProjectCurrentApplicationSkillsRejectsMalformedRegistry(t *testing.T) {
	_, err := projectCurrentApplicationSkills("hello", json.RawMessage(`{"skills":{}}`), nil)
	if !errors.Is(err, ErrUnsupportedCurrentAgentStart) {
		t.Fatalf("error = %v", err)
	}
}

func decodeCurrentSkillList(t *testing.T, source json.RawMessage) []map[string]any {
	t.Helper()
	var result []map[string]any
	if err := json.Unmarshal(source, &result); err != nil {
		t.Fatalf("decode skill list %s: %v", source, err)
	}
	return result
}

func TestBuildSkillExecutionItemsPopulatesAllowedToolsAndRunSettings(t *testing.T) {
	attached := []map[string]any{
		{
			"skill_id":         int64(7),
			"skill_version_id": int64(70),
			"name":             "Guard",
			"description":      "Check issues",
			"instructions":     "Read only",
			"scope":            "project:00000000-0000-0000-0000-000000000001",
			"trust":            "trusted",
			"allowed_tools":    []string{"github/get_issue", "list_issues"},
			"run_settings": map[string]any{
				"ignore_project_context": true,
				"llm_settings": map[string]any{
					"model_name":       "gpt-4o-mini",
					"temperature":      0.25,
					"max_tokens":       1024,
					"reasoning_effort": "low",
				},
			},
		},
	}
	items := buildSkillExecutionItems(attached, nil, nil)
	if len(items) != 1 {
		t.Fatalf("items len = %d, want 1", len(items))
	}
	item := items[0]
	if len(item.GetAllowedTools()) != 2 || item.GetAllowedTools()[0] != "github/get_issue" {
		t.Fatalf("AllowedTools = %#v", item.GetAllowedTools())
	}
	rs := item.GetRunSettings()
	if rs == nil || rs.GetModelName() != "gpt-4o-mini" || rs.GetTemperature() != 0.25 ||
		rs.GetMaxTokens() != 1024 || rs.GetReasoningEffort() != "low" || !rs.GetIgnoreProjectContext() {
		t.Fatalf("RunSettings = %#v", rs)
	}
}

// TestProjectCurrentApplicationSkillsRefusesSixMentions is #3711. Six distinct
// `~name` skills in one message used to stop silently at the fifth while the
// model could still load the sixth itself. The whole message is refused now,
// before dispatch; five pass, and a skill named twice counts once.
func TestProjectCurrentApplicationSkillsRefusesSixMentions(t *testing.T) {
	skills := make([]string, 0, 6)
	for index := 1; index <= 6; index++ {
		skills = append(skills, fmt.Sprintf(
			`{"skill_id":%d,"skill_version_id":%d,"name":"s-%02d","version_name":"base","icon_meta":null,"instructions":"Add MARK-%02d."}`,
			index, index+100, index, index))
	}
	version := json.RawMessage(`{"agent_type":"agent","instructions":"","skills":[` + strings.Join(skills, ",") + `]}`)

	_, err := projectCurrentApplicationSkills("Use ~s-01 ~s-02 ~s-03 ~s-04 ~s-05 ~s-06 now.", version, nil)
	var limit *SkillInvocationLimitError
	if !errors.As(err, &limit) || limit.Count != 6 || !errors.Is(err, ErrProjectSkillsTooMany) {
		t.Fatalf("six mentions: error = %v, want a SkillInvocationLimitError of 6", err)
	}

	projected, err := projectCurrentApplicationSkills("Use ~s-01 ~s-02 ~s-03 ~s-04 ~s-05 and ~s-05 again.", version, nil)
	if err != nil {
		t.Fatalf("five distinct mentions: error = %v", err)
	}
	if invoked := decodeCurrentSkillList(t, projected.invoked); len(invoked) != 5 {
		t.Fatalf("five distinct mentions invoked %d skills", len(invoked))
	}

	// A regenerate or continuation replays a stored message the person can
	// no longer edit: it keeps the first five, as before, and is not refused.
	replayed, err := projectApplicationSkills("Use ~s-01 ~s-02 ~s-03 ~s-04 ~s-05 ~s-06 now.", version, nil, true)
	if err != nil {
		t.Fatalf("replayed six mentions: error = %v", err)
	}
	if invoked := decodeCurrentSkillList(t, replayed.invoked); len(invoked) != 5 || invoked[4]["name"] != "s-05" {
		t.Fatalf("replayed six mentions invoked %#v", invoked)
	}

	// The agent's own instructions are the author's text, not a turn: six
	// references there are not refused.
	instructed := json.RawMessage(`{"agent_type":"agent","instructions":"Use ~s-01 ~s-02 ~s-03 ~s-04 ~s-05 ~s-06.","skills":[` + strings.Join(skills, ",") + `]}`)
	if _, err := projectCurrentApplicationSkills("hello", instructed, nil); err != nil {
		t.Fatalf("six references in the instructions: error = %v", err)
	}
}

// TestWithForcedSkillsRefusesSixWithoutPicks: the limit holds when the
// request picks no project skill, which is where it used to be skipped.
func TestWithForcedSkillsRefusesSixWithoutPicks(t *testing.T) {
	invoked := make([]map[string]any, 0, 6)
	for index := range 6 {
		invoked = append(invoked, map[string]any{"id": index, "instructions": "x"})
	}
	if _, err := withForcedSkills(invoked, nil); !errors.Is(err, ErrProjectSkillsTooMany) {
		t.Fatalf("error = %v, want ErrProjectSkillsTooMany", err)
	}
	if got, err := withForcedSkills(invoked[:5], nil); err != nil || len(got) != 5 {
		t.Fatalf("five: got %d, error = %v", len(got), err)
	}
}
