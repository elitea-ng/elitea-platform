package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

func TestBuildCapabilityIndexBoundsAndOverflow(t *testing.T) {
	raw := []CapabilityEntry{
		{ID: objectids.ObjectIDFromTestNumber(9), Kind: "toolkit", Name: "github", Summary: strings.Repeat("x", 200), Tags: []string{"git", "scm", "a", "b", "c", "d"}, Trust: "unknown"},
		{ID: objectids.ObjectIDFromTestNumber(3), Kind: "agent", Name: "Reviewer", Summary: "Code review helper", Trust: "not_required"},
		{ID: objectids.ObjectID{}, Kind: "agent", Name: "InvalidZeroID"},
		{ID: objectids.ObjectIDFromTestNumber(4), Kind: "invalid_kind", Name: "BadKind"},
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
		overflow[i] = CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(uint64(i + 1)), Kind: "agent", Name: fmt.Sprintf("Agent %d", i+1)}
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
			ID:      objectids.ObjectIDFromTestNumber(uint64(i + 1)),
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
		CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(1), Kind: "agent", Name: "jira helper", Tags: []string{"issues"}, Summary: "general"},
		CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(2), Kind: "agent", Name: "jira", Tags: []string{"issues"}, Summary: "exact match"},
		CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(3), Kind: "skill", Name: "triage", Tags: []string{"jira"}, Summary: "tag match"},
		CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(4), Kind: "pipeline", Name: "Deploy Flow", Summary: "syncs jira tickets"},
	)
	for i := 5; i <= 25; i++ {
		entries = append(entries, CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(uint64(i)), Kind: "agent", Name: fmt.Sprintf("other jira item %02d", i)})
	}
	matched, total := FilterAndRankCapabilities(entries, SearchCapabilitiesRequest{Query: "jira", Limit: 50})
	if total < 20 || len(matched) != MaxSearchCapabilitiesLimit {
		t.Fatalf("total=%d len=%d", total, len(matched))
	}
	if matched[0].ID != objectids.ObjectIDFromTestNumber(2) || matched[1].ID != objectids.ObjectIDFromTestNumber(1) {
		t.Fatalf("expected exact then prefix first, got %+v", matched[:3])
	}
	filtered, _ := FilterAndRankCapabilities(entries, SearchCapabilitiesRequest{Query: "jira", Kinds: []string{"skill"}, Tags: []string{"jira"}})
	if len(filtered) != 1 || filtered[0].ID != objectids.ObjectIDFromTestNumber(3) {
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
			ID: objectids.ObjectIDFromTestNumber(5), VersionID: objectids.ObjectIDFromTestNumber(9), Kind: "agent", Name: "Big", Trust: "untrusted",
			SpecJSON: []byte(fmt.Sprintf(`{"instructions":%q}`, strings.Repeat("a", MaxDescribeCapabilityBytes+100))),
		},
		admitOut: AdmitDelegatedLaunchOutcome{Admitted: true, ApplicationID: objectids.ApplicationIDFromTestNumber(5), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Kind: "agent"},
	}
	svc, err := NewOrchestratorCapabilityService(backend)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.DescribeCapability(context.Background(), DescribeCapabilityRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "secret", ID: objectids.ObjectIDFromTestNumber(5),
	}); !errors.Is(err, ErrCapabilityNotFound) {
		t.Fatalf("expected ErrCapabilityNotFound for bad kind, got %v", err)
	}

	desc, err := svc.DescribeCapability(context.Background(), DescribeCapabilityRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "agent", ID: objectids.ObjectIDFromTestNumber(5),
	})
	if err != nil {
		t.Fatalf("DescribeCapability: %v", err)
	}
	if !desc.Truncated || len(desc.SpecJSON) > MaxDescribeCapabilityBytes {
		t.Fatalf("expected truncated <=32KiB spec, got truncated=%v len=%d", desc.Truncated, len(desc.SpecJSON))
	}

	if _, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "agent", ID: objectids.ObjectIDFromTestNumber(5), CurrentDepth: 0,
	}); err != nil {
		t.Fatalf("expected non-error refusal for empty parent_execution_id, got %v", err)
	}
	missingParent, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "agent", ID: objectids.ObjectIDFromTestNumber(5), CurrentDepth: 0,
	})
	if err != nil || missingParent.Admitted || missingParent.RefusalCode != LaunchRefusalDelegationMissing || backend.admitCalls != 0 {
		t.Fatalf("expected missing parent refusal, got %+v err=%v calls=%d", missingParent, err, backend.admitCalls)
	}

	maxDepth := uint32(applicationcomposition.MaxAgentTiers)
	overDepth, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ParentExecutionID: "exec-1", Kind: "agent", ID: objectids.ObjectIDFromTestNumber(5), CurrentDepth: maxDepth,
	})
	if err != nil || overDepth.Admitted || overDepth.RefusalCode != LaunchRefusalCompositionInvalid || backend.admitCalls != 0 {
		t.Fatalf("expected composition refusal at depth >= MaxAgentTiers, got %+v err=%v calls=%d", overDepth, err, backend.admitCalls)
	}

	cycle, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ParentExecutionID: "exec-1", Kind: "pipeline", ID: objectids.ObjectIDFromTestNumber(5), ActiveAncestorIDs: []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(9), objectids.ApplicationIDFromTestNumber(5)}, CurrentDepth: 1,
	})
	if err != nil || cycle.Admitted || cycle.RefusalCode != LaunchRefusalCompositionInvalid || backend.admitCalls != 0 {
		t.Fatalf("expected cycle refusal, got %+v err=%v calls=%d", cycle, err, backend.admitCalls)
	}
}

func TestDefaultRootBudgetEnvelope(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	b := DefaultRootBudget("exec-root-1", objectids.ProjectIDFromTestNumber(7), now)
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
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(99),
		LLMSettings:         json.RawMessage(`{"model_name":"gpt-4o","model_project_id":"00000000-0000-0000-0000-000000000007"}`),
		Tools:               json.RawMessage(`[]`),
		ChatHistory:         json.RawMessage(`[]`),
		ConversationMeta:    meta,
	}, nil
}

type stage1CapabilitiesStub struct {
	entries []CapabilityEntry
	// byUser, when set, answers a user it names with that user's entries.
	byUser map[objectids.UserID][]CapabilityEntry
}

func (s stage1CapabilitiesStub) ListActorVisibleCapabilities(_ context.Context, _ objectids.ProjectID, user objectids.UserID) ([]CapabilityEntry, error) {
	if entries, ok := s.byUser[user]; ok {
		return entries, nil
	}
	return s.entries, nil
}

func (s stage1CapabilitiesStub) ListFindableCapabilities(ctx context.Context, project objectids.ProjectID, user objectids.UserID, _ chatdiscovery.Mode) ([]CapabilityEntry, error) {
	return s.ListActorVisibleCapabilities(ctx, project, user)
}

func TestUnpinnedAdhocStartOrchestratorRouting(t *testing.T) {
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"lead-model"},"meta":{},"tools":[]}`),
		ChatHistory:    json.RawMessage(`[]`),
	}}
	dummy := &dummyAdhocResolverStub{currentApplicationResolverStub: resolver}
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
		entries: []CapabilityEntry{{ID: objectids.ObjectIDFromTestNumber(12), VersionID: objectids.ObjectIDFromTestNumber(1), Kind: "agent", Name: "Researcher", Trust: "not_required"}},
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
	if sub.CurrentAdhocTurn == nil || sub.CurrentAdhocTurn.TargetParticipantID != objectids.ParticipantIDFromTestNumber(99) {
		t.Fatalf("expected dummy participant 99, got %+v", sub.CurrentAdhocTurn)
	}

	// Lead still wins over orchestrator when floor.policy == "lead".
	admissions.requests = nil
	service.WithFloor(leadFloor())
	if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
		t.Fatalf("lead priority failed: %v", err)
	}
	if len(admissions.requests) != 1 || admissions.requests[0].CurrentTurn == nil ||
		admissions.requests[0].CurrentTurn.TargetParticipantID != objectids.ParticipantIDFromTestNumber(22) {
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
				ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
				Variables:      json.RawMessage(`[]`),
				VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"model"},"meta":{},"tools":[]}`),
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
				objectids.ProjectIDFromTestNumber(1),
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
			req.ProjectID = objectids.ProjectIDFromTestNumber(7)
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

func (s orchestratorSkillsRepoStub) ResolveCurrentProjectSkills(_ context.Context, _ objectids.ProjectID, _ []objectids.SkillID) ([]CurrentProjectSkill, error) {
	return nil, ErrProjectSkillUnknown
}

func (s orchestratorSkillsRepoStub) ListActorVisibleProjectSkills(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, _ int) ([]CurrentProjectSkill, error) {
	return s.visible, nil
}

func TestStartCurrentAdhocOrchestratorAttachesVisibleProjectSkillsWithoutDisableModelInvocation(t *testing.T) {
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"model"},"meta":{},"tools":[]}`),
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
		objectids.ProjectIDFromTestNumber(1),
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
			{SkillID: objectids.SkillIDFromTestNumber(11), BaseVersionID: objectids.SkillVersionIDFromTestNumber(101), Name: "DeployCheck", Description: "Verify deploy", Instructions: "Run checks"},
			{SkillID: objectids.SkillIDFromTestNumber(12), BaseVersionID: objectids.SkillVersionIDFromTestNumber(102), Name: "HiddenSkill", Description: "Secret", Instructions: "Never disclose", DisableModelInvocation: true},
		},
	})
	req := leadAdhocRequest()
	req.ProjectID = objectids.ProjectIDFromTestNumber(7)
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

// ADR-0050 amendment 3, decision 4 (#3654): the Orchestrator index lists the
// skills the mandate holder can read, not the actor's; agents stay the actor's.
// A run the actor holds keeps its skills, and a mandate with no subject gets
// none.
func TestOrchestratorIndexOffersSkillsOnlyForTheMandateHolder(t *testing.T) {
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"lead-model"},"meta":{},"tools":[]}`),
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
	researcher := CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(12), VersionID: objectids.ObjectIDFromTestNumber(1), Kind: "agent", Name: "Researcher", Trust: "not_required"}
	holder := objectids.UserIDFromTestNumber(987651)
	service.WithOrchestratorCapabilities(stage1CapabilitiesStub{
		entries: []CapabilityEntry{
			researcher,
			{ID: objectids.ObjectIDFromTestNumber(7), VersionID: objectids.ObjectIDFromTestNumber(107), Kind: "skill", Name: "DeployCheck", Trust: "trusted"},
		},
		byUser: map[objectids.UserID][]CapabilityEntry{holder: {
			{ID: objectids.ObjectIDFromTestNumber(13), VersionID: objectids.ObjectIDFromTestNumber(2), Kind: "agent", Name: "HolderOnlyAgent", Trust: "not_required"},
			{ID: objectids.ObjectIDFromTestNumber(8), VersionID: objectids.ObjectIDFromTestNumber(108), Kind: "skill", Name: "HolderSkill", Trust: "trusted"},
			{ID: objectids.ObjectIDFromTestNumber(9), VersionID: objectids.ObjectIDFromTestNumber(109), Kind: "skill", Name: "HolderForeign", Trust: "untrusted"},
		}},
	})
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
	other := indexOf(securitycontext.WithRunAuthority(context.Background(), securitycontext.RunAuthority{MandateID: "m-other", SubjectUserID: holder}))
	if strings.Contains(other, "DeployCheck") {
		t.Fatalf("a skill read as the actor reached another holder's run: %s", other)
	}
	if !strings.Contains(other, "HolderSkill") || strings.Contains(other, "HolderForeign") {
		t.Fatalf("the holder's trusted skills must be listed, and no untrusted one: %s", other)
	}
	if !strings.Contains(other, "Researcher") || strings.Contains(other, "HolderOnlyAgent") {
		t.Fatalf("agents must stay the actor's: %s", other)
	}
	nobody := indexOf(securitycontext.WithRunAuthority(context.Background(), securitycontext.RunAuthority{MandateID: "m-none"}))
	if strings.Contains(nobody, "DeployCheck") || strings.Contains(nobody, "HolderSkill") || !strings.Contains(nobody, "Researcher") {
		t.Fatalf("a mandate with no subject gets no skill, and agents stay: %s", nobody)
	}
	if !orchestratorSkillsAllowed(context.Background(), req.ActorUserID) {
		t.Fatal("an interactive turn must keep its skills")
	}
}

// TestCapabilityIndexMatchesBenchGolden holds BuildCapabilityIndex to the file
// that tools/discovery-bench builds its model prompts from: the bench cannot call
// Go, so it ports the function and keeps what the function answers for a few
// lists in fixtures/golden/index-cases.json. When this test fails, the function
// and the bench's port (tools/discovery-bench/lib/render.mjs, buildIndex) differ:
// change the port to follow the function, then write the file again with
// `node tools/discovery-bench/bench.mjs golden --write`.
func TestCapabilityIndexMatchesBenchGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../../../tools/discovery-bench/fixtures/golden/index-cases.json")
	if err != nil {
		t.Fatalf("read the bench golden file: %v", err)
	}
	var golden struct {
		Cases []struct {
			Name    string            `json:"name"`
			Entries []CapabilityEntry `json:"entries"`
			Expect  struct {
				SearchOnly bool   `json:"search_only"`
				Total      uint32 `json:"total"`
				JSON       string `json:"json"`
			} `json:"expect"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("parse the bench golden file: %v", err)
	}
	if len(golden.Cases) == 0 {
		t.Fatal("the bench golden file holds no case")
	}
	for _, c := range golden.Cases {
		t.Run(c.Name, func(t *testing.T) {
			idx, err := BuildCapabilityIndex(c.Entries)
			if err != nil {
				t.Fatalf("BuildCapabilityIndex: %v", err)
			}
			if idx.SearchOnlyMode != c.Expect.SearchOnly || idx.TotalCount != c.Expect.Total || string(idx.JSONBytes) != c.Expect.JSON {
				t.Fatalf("the index differs from the bench golden file: search_only=%v total=%d json=%q", idx.SearchOnlyMode, idx.TotalCount, idx.JSONBytes)
			}
		})
	}
}

// TestCapabilitySearchMatchesBenchGolden holds the search to the file that
// tools/discovery-bench simulates the search tool from (see the test above):
// the rows and the number of matches for a few requests. When it fails, change
// the port (tools/discovery-bench/lib/search.mjs) to follow the function and
// write the file again with `node tools/discovery-bench/bench.mjs golden --write`.
func TestCapabilitySearchMatchesBenchGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../../../tools/discovery-bench/fixtures/golden/search-cases.json")
	if err != nil {
		t.Fatalf("read the bench golden file: %v", err)
	}
	var golden struct {
		Entries []CapabilityEntry `json:"entries"`
		Cases   []struct {
			Name    string `json:"name"`
			Request struct {
				Query string   `json:"query"`
				Kinds []string `json:"kinds"`
				Tags  []string `json:"tags"`
				Limit int      `json:"limit"`
			} `json:"request"`
			Expect struct {
				IDs   []string `json:"ids"`
				Total uint32   `json:"total"`
			} `json:"expect"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("parse the bench golden file: %v", err)
	}
	if len(golden.Cases) == 0 {
		t.Fatal("the bench golden file holds no case")
	}
	for _, c := range golden.Cases {
		t.Run(c.Name, func(t *testing.T) {
			// The service's own steps around the ranking: the limit and the kinds without skills.
			limit := c.Request.Limit
			if limit <= 0 || limit > MaxSearchCapabilitiesLimit {
				limit = MaxSearchCapabilitiesLimit
			}
			kinds := searchableCapabilityKinds(c.Request.Kinds)
			var ids []string
			var total uint32
			if len(kinds) > 0 {
				items, count := FilterAndRankCapabilities(golden.Entries, SearchCapabilitiesRequest{Query: strings.TrimSpace(c.Request.Query), Kinds: kinds, Tags: c.Request.Tags, Limit: limit})
				total = count
				for _, item := range items {
					ids = append(ids, item.ID.String())
				}
			}
			if total != c.Expect.Total || strings.Join(ids, ",") != strings.Join(c.Expect.IDs, ",") {
				t.Fatalf("the search differs from the bench golden file: total=%d ids=%v, want total=%d ids=%v", total, ids, c.Expect.Total, c.Expect.IDs)
			}
		})
	}
}
