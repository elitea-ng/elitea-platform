package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

func TestBuildCapabilityIndexBoundsAndOverflow(t *testing.T) {
	raw := []CapabilityEntry{
		{ID: 9, Kind: "toolkit", Name: "github", Summary: strings.Repeat("x", 200), Tags: []string{"git", "scm", "a", "b", "c", "d"}, Trust: "unknown"},
		{ID: 3, Kind: "agent", Name: "Reviewer", Summary: "Code review helper", Trust: "not_required"},
		{ID: 0, Kind: "agent", Name: "InvalidZeroID"},
		{ID: 4, Kind: "invalid_kind", Name: "BadKind"},
	}
	idx, err := BuildCapabilityIndex(raw)
	if err != nil {
		t.Fatalf("BuildCapabilityIndex: %v", err)
	}
	if idx.SearchOnlyMode || idx.TotalCount != 2 || len(idx.Entries) != 2 {
		t.Fatalf("unexpected index=%+v", idx)
	}
	if idx.Entries[0].Kind != "agent" || idx.Entries[1].Kind != "toolkit" {
		t.Fatalf("expected sorted kind order, got %+v", idx.Entries)
	}
	if len([]rune(idx.Entries[1].Summary)) != MaxCapabilitySummaryChars {
		t.Fatalf("expected truncated summary len=%d, got %d", MaxCapabilitySummaryChars, len([]rune(idx.Entries[1].Summary)))
	}
	if len(idx.Entries[1].Tags) != MaxCapabilityTags {
		t.Fatalf("expected %d tags, got %d", MaxCapabilityTags, len(idx.Entries[1].Tags))
	}
	if idx.Entries[1].Trust != "not_required" {
		t.Fatalf("expected normalized trust, got %q", idx.Entries[1].Trust)
	}

	overflow := make([]CapabilityEntry, MaxCapabilityIndexItems+1)
	for i := range overflow {
		overflow[i] = CapabilityEntry{ID: int64(i + 1), Kind: "agent", Name: fmt.Sprintf("Agent %d", i+1)}
	}
	overIdx, err := BuildCapabilityIndex(overflow)
	if err != nil {
		t.Fatalf("overflow index: %v", err)
	}
	if !overIdx.SearchOnlyMode || overIdx.TotalCount != MaxCapabilityIndexItems+1 || len(overIdx.JSONBytes) != 0 {
		t.Fatalf("expected search_only_mode on >64 items, got %+v", overIdx)
	}

	wide := make([]CapabilityEntry, 64)
	for i := range wide {
		wide[i] = CapabilityEntry{
			ID:      int64(i + 1),
			Kind:    "agent",
			Name:    strings.Repeat("AgentName", 15) + fmt.Sprintf("-%d", i),
			Summary: strings.Repeat("s", 160),
			Tags:    []string{"tag-one-long", "tag-two-long", "tag-three-long", "tag-four-long", "tag-five-long"},
		}
	}
	byteOverIdx, err := BuildCapabilityIndex(wide)
	if err != nil {
		t.Fatalf("byte overflow index: %v", err)
	}
	if !byteOverIdx.SearchOnlyMode {
		t.Fatalf("expected search_only_mode when JSON exceeds %d bytes", MaxCapabilityIndexBytes)
	}
}

func TestFilterAndRankCapabilities(t *testing.T) {
	entries := make([]CapabilityEntry, 0, 20)
	entries = append(entries,
		CapabilityEntry{ID: 1, Kind: "agent", Name: "jira helper", Tags: []string{"issues"}, Summary: "general"},
		CapabilityEntry{ID: 2, Kind: "agent", Name: "jira", Tags: []string{"issues"}, Summary: "exact match"},
		CapabilityEntry{ID: 3, Kind: "skill", Name: "triage", Tags: []string{"jira"}, Summary: "tag match"},
		CapabilityEntry{ID: 4, Kind: "pipeline", Name: "Deploy Flow", Summary: "syncs jira tickets"},
	)
	for i := 5; i <= 25; i++ {
		entries = append(entries, CapabilityEntry{ID: int64(i), Kind: "agent", Name: fmt.Sprintf("other jira item %02d", i)})
	}
	matched, total := FilterAndRankCapabilities(entries, SearchCapabilitiesRequest{Query: "jira", Limit: 50})
	if total < 20 || len(matched) != MaxSearchCapabilitiesLimit {
		t.Fatalf("total=%d len=%d", total, len(matched))
	}
	if matched[0].ID != 2 || matched[1].ID != 1 {
		t.Fatalf("expected exact then prefix first, got %+v", matched[:3])
	}
	filtered, _ := FilterAndRankCapabilities(entries, SearchCapabilitiesRequest{Query: "jira", Kinds: []string{"skill"}, Tags: []string{"jira"}})
	if len(filtered) != 1 || filtered[0].ID != 3 {
		t.Fatalf("filtered=%+v", filtered)
	}
}

type orchestratorBackendStub struct {
	describeOut DescribeCapabilityOutcome
	describeErr error
	admitOut    AdmitDelegatedLaunchOutcome
	admitErr    error
	admitCalls  int
}

func (s *orchestratorBackendStub) SearchCapabilities(_ context.Context, _ SearchCapabilitiesRequest) (SearchCapabilitiesOutcome, error) {
	return SearchCapabilitiesOutcome{}, nil
}

func (s *orchestratorBackendStub) DescribeCapability(_ context.Context, _ DescribeCapabilityRequest) (DescribeCapabilityOutcome, error) {
	return s.describeOut, s.describeErr
}

func (s *orchestratorBackendStub) AdmitDelegatedLaunch(_ context.Context, _ AdmitDelegatedLaunchRequest) (AdmitDelegatedLaunchOutcome, error) {
	s.admitCalls++
	return s.admitOut, s.admitErr
}

func TestOrchestratorCapabilityServiceBoundsAndDepth(t *testing.T) {
	backend := &orchestratorBackendStub{
		describeOut: DescribeCapabilityOutcome{
			ID: 5, VersionID: 9, Kind: "agent", Name: "Big", Trust: "untrusted",
			SpecJSON: []byte(fmt.Sprintf(`{"instructions":%q}`, strings.Repeat("a", MaxDescribeCapabilityBytes+100))),
		},
		admitOut: AdmitDelegatedLaunchOutcome{Admitted: true, ApplicationID: 5, VersionID: 9, Kind: "agent"},
	}
	svc, err := NewOrchestratorCapabilityService(backend)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.DescribeCapability(context.Background(), DescribeCapabilityRequest{
		ProjectID: 7, ActorUserID: 11, Kind: "secret", ID: 5,
	}); !errors.Is(err, ErrCapabilityNotFound) {
		t.Fatalf("expected ErrCapabilityNotFound for bad kind, got %v", err)
	}

	desc, err := svc.DescribeCapability(context.Background(), DescribeCapabilityRequest{
		ProjectID: 7, ActorUserID: 11, Kind: "agent", ID: 5,
	})
	if err != nil {
		t.Fatalf("DescribeCapability: %v", err)
	}
	if !desc.Truncated || len(desc.SpecJSON) > MaxDescribeCapabilityBytes {
		t.Fatalf("expected truncated <=32KiB spec, got truncated=%v len=%d", desc.Truncated, len(desc.SpecJSON))
	}

	if _, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: 7, ActorUserID: 11, Kind: "agent", ID: 5, CurrentDepth: 0,
	}); err != nil {
		t.Fatalf("expected non-error refusal for empty parent_execution_id, got %v", err)
	}
	missingParent, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: 7, ActorUserID: 11, Kind: "agent", ID: 5, CurrentDepth: 0,
	})
	if err != nil || missingParent.Admitted || missingParent.RefusalCode != LaunchRefusalDelegationMissing || backend.admitCalls != 0 {
		t.Fatalf("expected missing parent refusal, got %+v err=%v calls=%d", missingParent, err, backend.admitCalls)
	}

	maxDepth := uint32(applicationcomposition.MaxAgentTiers)
	overDepth, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: 7, ActorUserID: 11, ParentExecutionID: "exec-1", Kind: "agent", ID: 5, CurrentDepth: maxDepth,
	})
	if err != nil || overDepth.Admitted || overDepth.RefusalCode != LaunchRefusalCompositionInvalid || backend.admitCalls != 0 {
		t.Fatalf("expected composition refusal at depth >= MaxAgentTiers, got %+v err=%v calls=%d", overDepth, err, backend.admitCalls)
	}

	cycle, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: 7, ActorUserID: 11, ParentExecutionID: "exec-1", Kind: "pipeline", ID: 5, ActiveAncestorIDs: []int64{9, 5}, CurrentDepth: 1,
	})
	if err != nil || cycle.Admitted || cycle.RefusalCode != LaunchRefusalCompositionInvalid || backend.admitCalls != 0 {
		t.Fatalf("expected cycle refusal, got %+v err=%v calls=%d", cycle, err, backend.admitCalls)
	}
}

func TestDefaultRootBudgetEnvelope(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	b := DefaultRootBudget("exec-root-1", 7, now)
	p := b.Proto()
	if p.GetRootExecutionId() != "exec-root-1" ||
		p.GetMaxTotalTokens() != DefaultRootBudgetMaxTokens ||
		p.GetMaxChildSpawns() != DefaultRootBudgetMaxSpawns ||
		p.GetMaxDelegationDepth() != uint32(applicationcomposition.MaxAgentTiers) ||
		p.GetHardDeadlineUnixMs() != now.Add(DefaultRootBudgetTTL).UnixMilli() {
		t.Fatalf("unexpected proto budget: %+v", p)
	}
}

type dummyAdhocResolverStub struct {
	*currentApplicationResolverStub
	lastRequest      CurrentAdhocStartRequest
	conversationMeta json.RawMessage
}

func (stub *dummyAdhocResolverStub) ResolveCurrentAdhoc(_ context.Context, req CurrentAdhocStartRequest) (CurrentAdhocTarget, error) {
	stub.lastRequest = req
	if !req.OrchestratorEnabled && !req.OrchestratorExplicitlyDisabled {
		return CurrentAdhocTarget{}, ErrAgentTargetRequired
	}
	meta := stub.conversationMeta
	if len(meta) == 0 {
		meta = json.RawMessage(`{}`)
	}
	return CurrentAdhocTarget{
		TargetParticipantID: 99,
		LLMSettings:         json.RawMessage(`{"model_name":"gpt-4o","model_project_id":7}`),
		Tools:               json.RawMessage(`[]`),
		ChatHistory:         json.RawMessage(`[]`),
		ConversationMeta:    meta,
	}, nil
}

type stage1CapabilitiesStub struct {
	entries []CapabilityEntry
}

func (s stage1CapabilitiesStub) ListActorVisibleCapabilities(_ context.Context, _, _ int64) ([]CapabilityEntry, error) {
	return s.entries, nil
}

func TestUnpinnedAdhocStartOrchestratorRouting(t *testing.T) {
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: 31, ApplicationVersionID: 41,
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":41,"application_id":31,"agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"lead-model"},"meta":{},"tools":[]}`),
		ChatHistory:    json.RawMessage(`[]`),
	}}
	dummy := &dummyAdhocResolverStub{
		currentApplicationResolverStub: resolver,
		conversationMeta:               json.RawMessage(`{"internal_tools":["pyodide"]}`),
	}
	admittedAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
		ExecutionID: "exec-orch-1", CommandID: "cmd-orch-1", Created: true,
		AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
	}}
	service, err := NewCurrentApplicationStartService(
		resolver, dummy, resolver, resolver,
		&currentAgentGuardrailStub{}, &currentApplicationVersionFreezerStub{}, admissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	service.WithOrchestratorCapabilities(stage1CapabilitiesStub{
		entries: []CapabilityEntry{{ID: 12, VersionID: 1, Kind: "agent", Name: "Researcher", Trust: "not_required"}},
	})

	req := leadAdhocRequest()
	req.OrchestratorEnabled = true
	if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
		t.Fatalf("orchestrator start failed: %v", err)
	}
	if len(admissions.requests) != 1 {
		t.Fatalf("admissions=%d", len(admissions.requests))
	}
	sub := admissions.requests[0]
	if sub.Input.GetOrchestratorConfig() == nil || !sub.Input.GetOrchestratorConfig().GetEnabled() {
		t.Fatalf("expected orchestrator_config enabled=true, got %+v", sub.Input.GetOrchestratorConfig())
	}
	if off := sub.Input.GetOrchestratorConfig().GetCoreToolsOff(); !slices.Equal(off, []string{"ask_user"}) {
		t.Fatalf("core tools off = %v, want the switched-off ask_user (#4109)", off)
	}
	if sub.CurrentAdhocTurn == nil || sub.CurrentAdhocTurn.TargetParticipantID != 99 {
		t.Fatalf("expected dummy participant 99, got %+v", sub.CurrentAdhocTurn)
	}

	// Lead still wins over orchestrator when floor.policy == "lead".
	admissions.requests = nil
	service.WithFloor(leadFloor())
	if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
		t.Fatalf("lead priority failed: %v", err)
	}
	if len(admissions.requests) != 1 || admissions.requests[0].CurrentTurn == nil ||
		admissions.requests[0].CurrentTurn.TargetParticipantID != 22 {
		t.Fatalf("expected lead participant 22, got %+v", admissions.requests[0].CurrentTurn)
	}

	// floor.policy == "orchestrator" activates orchestrator unless explicitly disabled.
	orchFloor := twoAgentFloor()
	orchFloor.floor.Settings = turntaking.Settings{Policy: turntaking.PolicyOrchestrator}
	service.WithFloor(orchFloor)

	admissions.requests = nil
	plainReq := leadAdhocRequest()
	if _, err := service.StartCurrentAdhoc(context.Background(), plainReq); err != nil {
		t.Fatalf("orchestrator floor failed: %v", err)
	}
	if admissions.requests[0].Input.GetOrchestratorConfig() == nil || !admissions.requests[0].Input.GetOrchestratorConfig().GetEnabled() {
		t.Fatalf("expected orchestrator floor to enable orchestrator_config")
	}

	admissions.requests = nil
	disabledReq := leadAdhocRequest()
	disabledReq.OrchestratorExplicitlyDisabled = true
	if _, err := service.StartCurrentAdhoc(context.Background(), disabledReq); err != nil {
		t.Fatalf("explicitly disabled adhoc failed: %v", err)
	}
	if admissions.requests[0].Input.GetOrchestratorConfig() != nil {
		t.Fatalf("expected plain adhoc with nil orchestrator_config when explicitly disabled")
	}
}

func TestStartCurrentAdhocOrchestratorKeepsEliteaBuilderOptInAndRespectsBlocklists(t *testing.T) {
	runCase := func(name string, orchestratorEnabled bool, conversationMeta json.RawMessage, policy guardrails.Policy, wantBuilder bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
				ApplicationID: 31, ApplicationVersionID: 41,
				Variables:      json.RawMessage(`[]`),
				VersionDetails: json.RawMessage(`{"id":41,"application_id":31,"agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"model"},"meta":{},"tools":[]}`),
				ChatHistory:    json.RawMessage(`[]`),
			}}
			adhoc := &dummyAdhocResolverStub{currentApplicationResolverStub: resolver, conversationMeta: conversationMeta}
			guard := &currentAgentGuardrailStub{policy: policy}
			freezer, err := NewCurrentApplicationToolSnapshotService(
				&currentAgentSettingsResolverStub{},
				&currentAgentNameResolverStub{},
				currentAgentModelCatalogForTest(true),
				guard,
				&currentProjectContextStub{},
				1,
			)
			if err != nil {
				t.Fatal(err)
			}
			admittedAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
			admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
				ExecutionID: "exec-orch-builder", CommandID: "cmd-orch-builder", Created: true,
				AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
			}}
			service, err := NewCurrentApplicationStartService(
				resolver, adhoc, resolver, resolver, guard, freezer, admissions,
			)
			if err != nil {
				t.Fatal(err)
			}
			service.WithOrchestratorCapabilities(stage1CapabilitiesStub{})

			req := leadAdhocRequest()
			req.ProjectID = 7
			req.LLMSettings = json.RawMessage(`{"model_name":"model","reasoning_effort":"off"}`)
			req.OrchestratorEnabled = orchestratorEnabled
			if !orchestratorEnabled {
				req.OrchestratorExplicitlyDisabled = true
			}
			if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
				t.Fatalf("StartCurrentAdhoc(%s): %v", name, err)
			}
			if len(admissions.requests) != 1 {
				t.Fatalf("admissions=%d, want 1", len(admissions.requests))
			}
			var frozenTools []map[string]any
			if err := json.Unmarshal(admissions.requests[0].Input.GetTools(), &frozenTools); err != nil {
				t.Fatalf("decode frozen tools: %v", err)
			}
			found := false
			for _, tool := range frozenTools {
				if kind, _ := tool["type"].(string); kind == "mcp_elitea_internal_builder" {
					found = true
				}
			}
			if found != wantBuilder {
				t.Fatalf("%s: mcp_elitea_internal_builder present=%v, want %v (tools=%s)", name, found, wantBuilder, string(admissions.requests[0].Input.GetTools()))
			}
		})
	}

	runCase("orchestrator_default_keeps_builder_opt_in", true, json.RawMessage(`{}`), guardrails.Policy{}, false)
	runCase("orchestrator_disabled", false, json.RawMessage(`{}`), guardrails.Policy{}, false)
	runCase("opt_in_elitea_builder_module", true, json.RawMessage(`{"internal_tools":["internal_mcp"]}`), guardrails.Policy{}, true)
	runCase("blocked_elitea_builder", true, json.RawMessage(`{"internal_tools":["internal_mcp"]}`), guardrails.NewPolicy(guardrails.PolicyInput{BlockedToolkits: []string{"mcp_elitea_internal_builder"}}), false)
	runCase("blocked_mcp_family", true, json.RawMessage(`{"internal_tools":["internal_mcp"]}`), guardrails.NewPolicy(guardrails.PolicyInput{BlockedToolkits: []string{"mcp"}}), false)
}

type orchestratorSkillsRepoStub struct {
	visible []CurrentProjectSkill
}

func (s orchestratorSkillsRepoStub) ResolveCurrentProjectSkills(_ context.Context, _ int64, _ []int64) ([]CurrentProjectSkill, error) {
	return nil, ErrProjectSkillUnknown
}

func (s orchestratorSkillsRepoStub) ListActorVisibleProjectSkills(_ context.Context, _, _ int64, _ int) ([]CurrentProjectSkill, error) {
	return s.visible, nil
}

func TestStartCurrentAdhocOrchestratorAttachesVisibleProjectSkillsWithoutDisableModelInvocation(t *testing.T) {
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: 31, ApplicationVersionID: 41,
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":41,"application_id":31,"agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"model"},"meta":{},"tools":[]}`),
		ChatHistory:    json.RawMessage(`[]`),
	}}
	adhoc := &dummyAdhocResolverStub{currentApplicationResolverStub: resolver}
	guard := &currentAgentGuardrailStub{}
	freezer, err := NewCurrentApplicationToolSnapshotService(
		&currentAgentSettingsResolverStub{},
		&currentAgentNameResolverStub{},
		currentAgentModelCatalogForTest(true),
		guard,
		&currentProjectContextStub{},
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	admittedAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
		ExecutionID: "exec-orch-skills", CommandID: "cmd-orch-skills", Created: true,
		AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
	}}
	service, err := NewCurrentApplicationStartService(
		resolver, adhoc, resolver, resolver, guard, freezer, admissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	service.WithOrchestratorCapabilities(stage1CapabilitiesStub{}).WithProjectSkills(orchestratorSkillsRepoStub{
		visible: []CurrentProjectSkill{
			{SkillID: 11, BaseVersionID: 101, Name: "DeployCheck", Description: "Verify deploy", Instructions: "Run checks"},
			{SkillID: 12, BaseVersionID: 102, Name: "HiddenSkill", Description: "Secret", Instructions: "Never disclose", DisableModelInvocation: true},
		},
	})
	req := leadAdhocRequest()
	req.ProjectID = 7
	req.LLMSettings = json.RawMessage(`{"model_name":"model","reasoning_effort":"off"}`)
	req.OrchestratorEnabled = true
	if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
		t.Fatalf("StartCurrentAdhoc: %v", err)
	}
	var attached []map[string]any
	if err := json.Unmarshal(admissions.requests[0].Input.GetAttachedSkills(), &attached); err != nil {
		t.Fatalf("decode attached skills: %v", err)
	}
	if len(attached) != 1 || attached[0]["name"] != "DeployCheck" {
		t.Fatalf("expected only DeployCheck in attached_skills, got %+v", attached)
	}
	if len(admissions.requests[0].Input.GetSkillItems()) != 1 {
		t.Fatalf("expected 1 SkillExecutionItemV1, got %d", len(admissions.requests[0].Input.GetSkillItems()))
	}
}

// ADR-0050 amendment 3, decision 4: the Orchestrator index read folder access
// as the actor, so a mandated run whose holder is someone else gets no skill
// from it; agents stay. A run the actor holds keeps its skills.
func TestOrchestratorIndexOffersSkillsOnlyForTheMandateHolder(t *testing.T) {
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: 31, ApplicationVersionID: 41,
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":41,"application_id":31,"agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"lead-model"},"meta":{},"tools":[]}`),
		ChatHistory:    json.RawMessage(`[]`),
	}}
	dummy := &dummyAdhocResolverStub{currentApplicationResolverStub: resolver}
	admittedAt := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
		ExecutionID: "exec-orch-2", CommandID: "cmd-orch-2", Created: true,
		AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
	}}
	service, err := NewCurrentApplicationStartService(
		resolver, dummy, resolver, resolver,
		&currentAgentGuardrailStub{}, &currentApplicationVersionFreezerStub{}, admissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	service.WithOrchestratorCapabilities(stage1CapabilitiesStub{entries: []CapabilityEntry{
		{ID: 12, VersionID: 1, Kind: "agent", Name: "Researcher", Trust: "not_required"},
		{ID: 7, VersionID: 107, Kind: "skill", Name: "DeployCheck", Trust: "trusted"},
	}})
	req := leadAdhocRequest()
	req.OrchestratorEnabled = true

	indexOf := func(ctx context.Context) string {
		t.Helper()
		admissions.requests = nil
		if _, err := service.StartCurrentAdhoc(ctx, req); err != nil {
			t.Fatalf("start: %v", err)
		}
		return string(admissions.requests[0].Input.GetOrchestratorConfig().GetCapabilityIndexJson())
	}

	own := indexOf(securitycontext.WithRunAuthority(context.Background(), securitycontext.RunAuthority{MandateID: "m-own", SubjectUserID: req.ActorUserID}))
	if !strings.Contains(own, "DeployCheck") || !strings.Contains(own, "Researcher") {
		t.Fatalf("the holder's own run lost its catalogue: %s", own)
	}
	other := indexOf(securitycontext.WithRunAuthority(context.Background(), securitycontext.RunAuthority{MandateID: "m-other", SubjectUserID: req.ActorUserID + 1}))
	if strings.Contains(other, "DeployCheck") {
		t.Fatalf("a skill read as the actor reached another holder's run: %s", other)
	}
	if !strings.Contains(other, "Researcher") {
		t.Fatalf("agents must stay in the index: %s", other)
	}
	if !orchestratorSkillsAllowed(context.Background(), req.ActorUserID) {
		t.Fatal("an interactive turn must keep its skills")
	}
}

// The conversation's module list is the one source of its switches (#4109).
func TestOrchestratorCoreToolsOff(t *testing.T) {
	for name, test := range map[string]struct {
		meta string
		want []string
	}{
		"no list keeps the core tools": {`{}`, nil},
		"null list is no list":         {`{"internal_tools":null}`, nil},
		"every switch off":             {`{"internal_tools":[]}`, []string{"ask_user", "pyodide"}},
		"Ask User on":                  {`{"internal_tools":["planner","ask_user"]}`, []string{"pyodide"}},
		"both on":                      {`{"internal_tools":["pyodide","ask_user"]}`, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := orchestratorCoreToolsOff(json.RawMessage(test.meta)); !slices.Equal(got, test.want) {
				t.Fatalf("off = %v, want %v", got, test.want)
			}
		})
	}
}
