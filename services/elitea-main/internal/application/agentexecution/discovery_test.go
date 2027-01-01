package agentexecution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// discoveryGateStub is the installation's setting and the project's switch as
// the start service reads them. `forbidden` is the installation's emergency
// switch and `projectOff` the project administrator's; either turns
// Auto-discovery off.
type discoveryGateStub struct {
	mode       chatdiscovery.Mode
	forbidden  bool
	projectOff bool
}

func (stub discoveryGateStub) DiscoveryMode(context.Context) chatdiscovery.Mode { return stub.mode }
func (stub discoveryGateStub) Off(context.Context, objectids.ProjectID) bool {
	return stub.forbidden || stub.projectOff
}
func (stub discoveryGateStub) FloorRequired(context.Context) bool { return stub.mode.Governed() }
func (stub discoveryGateStub) DiscoveryLimits(context.Context) chatdiscovery.Limits {
	return chatdiscovery.DefaultLimits()
}

func discoveryStartService(t *testing.T, gate DiscoveryGate) (*CurrentApplicationStartService, *currentApplicationAdmissionStub) {
	t.Helper()
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"lead","llm_settings":{"model_name":"lead-model"},"meta":{},"tools":[]}`),
		ChatHistory:    json.RawMessage(`[]`),
	}}
	dummy := &dummyAdhocResolverStub{currentApplicationResolverStub: resolver}
	admittedAt := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
		ExecutionID: "exec-discovery-1", CommandID: "cmd-discovery-1", Created: true,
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
	return service.WithDiscovery(gate), admissions
}

// The installation matrix: the setting x the release guard x the request field
// x the trigger origin. The field is what the route fills in (a missing field
// is "enabled"); `forbidden` ends discovery whatever it says, in every mode;
// in a mode after legacy an automated start that asks for the Orchestrator is
// refused; legacy is as it was.
func TestDiscoveryInstallationMatrix(t *testing.T) {
	origins := []executiondomain.TriggerOrigin{
		executiondomain.TriggerOriginManual, executiondomain.TriggerOriginAPI,
		executiondomain.TriggerOriginSchedule, executiondomain.TriggerOriginWebhook, executiondomain.TriggerOriginIndex,
	}
	for _, forbidden := range []bool{false, true} {
		for _, mode := range chatdiscovery.Modes {
			for _, enabled := range []bool{false, true} {
				for _, origin := range origins {
					service, admissions := discoveryStartService(t, discoveryStartGate(mode, forbidden))
					req := leadAdhocRequest()
					req.TriggerOrigin = origin
					req.OrchestratorEnabled = enabled
					req.OrchestratorExplicitlyDisabled = !enabled
					_, err := service.StartCurrentAdhoc(context.Background(), req)

					refused := enabled && mode.Governed() && origin.Automated()
					wantOrchestrator := enabled && !forbidden && !refused
					name := string(mode) + "/forbidden=" + boolWord(forbidden) + "/enabled=" + boolWord(enabled) + "/" + string(origin)
					if refused {
						if !errors.Is(err, ErrInvalidCurrentAgentStart) || len(admissions.requests) != 0 {
							t.Errorf("%s: err=%v admissions=%d, want the start refused", name, err, len(admissions.requests))
						}
						continue
					}
					if err != nil || len(admissions.requests) != 1 {
						t.Errorf("%s: err=%v admissions=%d, want one admission", name, err, len(admissions.requests))
						continue
					}
					got := admissions.requests[0].Input.GetOrchestratorConfig().GetEnabled()
					if got != wantOrchestrator {
						t.Errorf("%s: orchestrator enabled = %v, want %v", name, got, wantOrchestrator)
					}
					if !wantOrchestrator && admissions.requests[0].Input.GetOrchestratorConfig() != nil {
						t.Errorf("%s: a plain chat carries an orchestrator config", name)
					}
				}
			}
		}
	}
}

func discoveryStartGate(mode chatdiscovery.Mode, forbidden bool) DiscoveryGate {
	return discoveryGateStub{mode: mode, forbidden: forbidden}
}

func boolWord(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// A service with no gate is the service before the epic.
func TestStartWithoutADiscoveryGateIsUnchanged(t *testing.T) {
	service, admissions := discoveryStartService(t, nil)
	req := leadAdhocRequest()
	req.OrchestratorEnabled = true
	if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if !admissions.requests[0].Input.GetOrchestratorConfig().GetEnabled() {
		t.Fatal("the Orchestrator is off without a gate")
	}
}

// Under the floor policy `orchestrator` a message with no target reaches the
// Orchestrator. When the installation forbids discovery it answers as a plain
// model chat; it neither fails nor starts the Orchestrator.
func TestForbiddenDiscoveryAnswersAPlainChatUnderTheOrchestratorFloor(t *testing.T) {
	for _, forbidden := range []bool{false, true} {
		service, admissions := discoveryStartService(t, discoveryStartGate(chatdiscovery.ModeLegacy, forbidden))
		floor := twoAgentFloor()
		floor.floor.Settings = turntaking.Settings{Policy: turntaking.PolicyOrchestrator}
		service.WithFloor(floor)
		if _, err := service.StartCurrentAdhoc(context.Background(), leadAdhocRequest()); err != nil {
			t.Fatalf("forbidden=%v: %v", forbidden, err)
		}
		if got := admissions.requests[0].Input.GetOrchestratorConfig().GetEnabled(); got == forbidden {
			t.Errorf("forbidden=%v: orchestrator enabled = %v", forbidden, got)
		}
	}
}

// A lead answers a message under the policy `lead`, forbidden or not: the
// switch ends discovery, not the floor.
func TestForbiddenDiscoveryLeavesTheLeadAlone(t *testing.T) {
	service, admissions := discoveryStartService(t, discoveryStartGate(chatdiscovery.ModeLegacy, true))
	service.WithFloor(leadFloor())
	req := leadAdhocRequest()
	req.OrchestratorEnabled = true
	if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	turn := admissions.requests[0].CurrentTurn
	if turn == nil || turn.TargetParticipantID != objectids.ParticipantIDFromTestNumber(22) {
		t.Fatalf("turn = %+v, want the lead 22", turn)
	}
}

// A continuation, a hand-off completion and an automated start never reach the
// Orchestrator through the floor policy: the floor read refuses them, so a
// message with no target stays refused instead of finding anything.
func TestContinuationsNeverCarryTheOrchestratorThroughTheFloor(t *testing.T) {
	cases := map[string]func(*CurrentAdhocStartRequest){
		"unattended continuation": func(r *CurrentAdhocStartRequest) { r.UnattendedContinuation = &UnattendedContinuation{} },
		"hand-off completion":     func(r *CurrentAdhocStartRequest) { r.HandoffCompletion = &HandoffCompletion{} },
		"schedule":                func(r *CurrentAdhocStartRequest) { r.TriggerOrigin = executiondomain.TriggerOriginSchedule },
		"webhook":                 func(r *CurrentAdhocStartRequest) { r.TriggerOrigin = executiondomain.TriggerOriginWebhook },
		"index":                   func(r *CurrentAdhocStartRequest) { r.TriggerOrigin = executiondomain.TriggerOriginIndex },
	}
	for name, mutate := range cases {
		for _, mode := range chatdiscovery.Modes {
			service, admissions := discoveryStartService(t, discoveryStartGate(mode, false))
			floor := twoAgentFloor()
			floor.floor.Settings = turntaking.Settings{Policy: turntaking.PolicyOrchestrator}
			service.WithFloor(floor)
			req := leadAdhocRequest()
			mutate(&req)
			_, err := service.StartCurrentAdhoc(context.Background(), req)
			if !errors.Is(err, ErrAgentTargetRequired) || len(admissions.requests) != 0 {
				t.Errorf("%s in %s: err=%v admissions=%d, want the start refused for want of a target", name, mode, err, len(admissions.requests))
			}
		}
	}
}

// The project switch works in every mode, like the installation's: a project
// that switched Auto-discovery off gets a plain model chat in legacy,
// governed and governed_toolkits, whatever the request field (a stale client
// that still sends enabled, or the route's default for a missing field) says.
func TestProjectSwitchedOffAnswersAPlainChatInEveryMode(t *testing.T) {
	for _, mode := range chatdiscovery.Modes {
		for _, projectOff := range []bool{false, true} {
			service, admissions := discoveryStartService(t, discoveryGateStub{mode: mode, projectOff: projectOff})
			req := leadAdhocRequest()
			req.OrchestratorEnabled = true
			if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
				t.Fatalf("%s projectOff=%v: %v", mode, projectOff, err)
			}
			got := admissions.requests[0].Input.GetOrchestratorConfig()
			if projectOff && got != nil {
				t.Errorf("%s: a switched-off project got an orchestrator config", mode)
			}
			if !projectOff && !got.GetEnabled() {
				t.Errorf("%s: a project that switched nothing off lost discovery", mode)
			}
		}
	}
}

// In a conversation of several agents under the floor policy `orchestrator`, a
// project that switched Auto-discovery off answers as a plain model chat, the
// same explicit-disable path a client's own "off" takes.
func TestProjectSwitchedOffAnswersAPlainChatUnderTheOrchestratorFloor(t *testing.T) {
	service, admissions := discoveryStartService(t, discoveryGateStub{mode: chatdiscovery.ModeLegacy, projectOff: true})
	floor := twoAgentFloor()
	floor.floor.Settings = turntaking.Settings{Policy: turntaking.PolicyOrchestrator}
	service.WithFloor(floor)
	if _, err := service.StartCurrentAdhoc(context.Background(), leadAdhocRequest()); err != nil {
		t.Fatal(err)
	}
	if admissions.requests[0].Input.GetOrchestratorConfig() != nil {
		t.Fatal("the Orchestrator answered in a project that switched it off")
	}
}

// countingGate counts the reads of the project switch. A plain model chat
// asks for no discovery, so it pays no read.
type countingGate struct{ reads int }

func (g *countingGate) DiscoveryMode(context.Context) chatdiscovery.Mode {
	return chatdiscovery.ModeLegacy
}
func (g *countingGate) Off(context.Context, objectids.ProjectID) bool {
	g.reads++
	return true
}
func (g *countingGate) FloorRequired(context.Context) bool { return false }
func (g *countingGate) DiscoveryLimits(context.Context) chatdiscovery.Limits {
	return chatdiscovery.DefaultLimits()
}

func TestAPlainModelChatDoesNotReadTheProjectSwitch(t *testing.T) {
	gate := &countingGate{}
	service, admissions := discoveryStartService(t, gate)
	req := leadAdhocRequest()
	req.OrchestratorExplicitlyDisabled = true
	if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if gate.reads != 0 || len(admissions.requests) != 1 {
		t.Fatalf("reads=%d admissions=%d, want a plain chat with no read", gate.reads, len(admissions.requests))
	}
}

// What a running turn asks of the capability service after the project
// switched Auto-discovery off: nothing is found, described or launched.
func TestSwitchedOffProjectFindsAndLaunchesNothing(t *testing.T) {
	for _, off := range []bool{false, true} {
		backend := &orchestratorBackendStub{
			describeOut: DescribeCapabilityOutcome{ID: objectids.ObjectIDFromTestNumber(5), Kind: "agent", Name: "A", Trust: "untrusted", SpecJSON: []byte(`{}`)},
			admitOut:    AdmitDelegatedLaunchOutcome{Admitted: true, ApplicationID: objectids.ApplicationIDFromTestNumber(5), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Kind: "agent"},
		}
		svc, err := NewOrchestratorCapabilityService(backend)
		if err != nil {
			t.Fatal(err)
		}
		svc.WithDiscovery(discoveryGateStub{mode: chatdiscovery.ModeLegacy, projectOff: off})
		project, actor := objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11)
		_, describeErr := svc.DescribeCapability(context.Background(), DescribeCapabilityRequest{
			ProjectID: project, ActorUserID: actor, Kind: "agent", ID: objectids.ObjectIDFromTestNumber(5),
		})
		launch, launchErr := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
			ProjectID: project, ActorUserID: actor, ParentExecutionID: "exec-1", Kind: "agent", ID: objectids.ObjectIDFromTestNumber(5),
		})
		if off {
			if !errors.Is(describeErr, ErrCapabilityNotFound) || !errors.Is(launchErr, ErrCapabilityNotFound) || launch.Admitted || backend.admitCalls != 0 {
				t.Errorf("switched off: describe=%v launch=%v admitted=%v calls=%d, want nothing found or launched", describeErr, launchErr, launch.Admitted, backend.admitCalls)
			}
			continue
		}
		if describeErr != nil || launchErr != nil || !launch.Admitted {
			t.Errorf("switched on: describe=%v launch=%v admitted=%v, want both to work", describeErr, launchErr, launch.Admitted)
		}
	}
}

type emptyLibrary struct{}

func (emptyLibrary) ProjectHasFindable(context.Context, objectids.ProjectID, chatdiscovery.Mode) (bool, error) {
	return false, nil
}

type modeSetting struct{ mode chatdiscovery.Mode }

func (s modeSetting) Get(context.Context) (platformconfig.ChatDiscoverySettings, error) {
	return platformconfig.ChatDiscoverySettings{Mode: s.mode}, nil
}

// A project with nothing to find starts a plain model chat, with no
// Orchestrator tools in the request, once the release guard is past legacy.
// Under legacy it keeps today's behaviour.
func TestAProjectWithNothingToFindPaysNoOrchestratorTokensPastLegacy(t *testing.T) {
	for _, mode := range chatdiscovery.Modes {
		gate := chatdiscoveryapp.NewGate(modeSetting{mode: mode}).WithFindable(emptyLibrary{})
		service, admissions := discoveryStartService(t, gate)
		req := leadAdhocRequest()
		req.OrchestratorEnabled = true
		if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		got := admissions.requests[0].Input.GetOrchestratorConfig()
		if mode.Governed() && got != nil {
			t.Errorf("%s: an empty project got an orchestrator config", mode)
		}
		if !mode.Governed() && !got.GetEnabled() {
			t.Errorf("%s: legacy lost the orchestrator for an empty project", mode)
		}
	}
}

// The turn's input has the discovery floor in the modes after legacy and has
// no such field in legacy or without a gate.
func TestTheTurnCarriesTheDiscoveryFloorInTheModesAfterLegacy(t *testing.T) {
	gates := map[string]DiscoveryGate{"no gate": nil}
	for _, mode := range chatdiscovery.Modes {
		gates[string(mode)] = discoveryStartGate(mode, false)
	}
	for name, gate := range gates {
		service, admissions := discoveryStartService(t, gate)
		req := leadAdhocRequest()
		req.OrchestratorEnabled = true
		if _, err := service.StartCurrentAdhoc(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		config := admissions.requests[0].Input.GetOrchestratorConfig()
		want := name == string(chatdiscovery.ModeGoverned) || name == string(chatdiscovery.ModeGovernedToolkits)
		if config.GetDiscoveryFloor() != want || (config.DiscoveryFloor != nil) != want {
			t.Errorf("%s: floor = %v, want %v", name, config.DiscoveryFloor, want)
		}
	}
}

// A turn that has no Orchestrator configuration gets none from the floor.
func TestTheFloorLeavesATurnWithoutAConfigurationAlone(t *testing.T) {
	service := (&CurrentApplicationStartService{}).WithDiscovery(discoveryStartGate(chatdiscovery.ModeGoverned, false))
	service.setDiscoveryFloor(context.Background(), nil)
	config := &runtimev1.OrchestratorConfigV1{}
	service.setDiscoveryFloor(context.Background(), config)
	if !config.GetDiscoveryFloor() {
		t.Fatal("a governed turn has no floor")
	}
}

// Where the floor applies, a launch by a worker that does not say it applies
// the floor is refused before anything is read or reserved.
func TestALaunchIsRefusedForAWorkerThatDoesNotKnowTheFloor(t *testing.T) {
	for _, mode := range chatdiscovery.Modes {
		for _, supported := range []bool{false, true} {
			backend := &orchestratorBackendStub{admitOut: AdmitDelegatedLaunchOutcome{Admitted: true}}
			svc, err := NewOrchestratorCapabilityService(backend)
			if err != nil {
				t.Fatal(err)
			}
			svc.WithDiscovery(discoveryStartGate(mode, false))
			out, err := svc.AdmitDelegatedLaunch(context.Background(), AdmitDelegatedLaunchRequest{
				ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11),
				ParentExecutionID: "exec-1", Kind: "agent", ID: objectids.ObjectIDFromTestNumber(5),
				DiscoveryFloorSupported: supported,
			})
			if err != nil {
				t.Fatal(err)
			}
			if mode.Governed() && !supported {
				if out.Admitted || out.RefusalCode != "discovery.floor_unsupported" || out.RefusalMessage == "" || backend.admitCalls != 0 {
					t.Errorf("%s: %+v calls=%d, want the refusal discovery.floor_unsupported", mode, out, backend.admitCalls)
				}
				continue
			}
			if !out.Admitted || backend.admitCalls != 1 {
				t.Errorf("%s supported=%v: %+v, want the launch admitted", mode, supported, out)
			}
		}
	}
}

// The run that continues after an approval keeps the paused run's
// configuration with its floor. A configuration without the floor is not
// carried: a legacy continuation is as it was.
func TestAContinuationKeepsTheDiscoveryFloor(t *testing.T) {
	floored := &runtimev1.OrchestratorConfigV1{Enabled: true, CapabilityIndexJson: []byte("[]"), DiscoveryFloor: proto.Bool(true)}
	// A turn without Auto-discovery in a chat with a toolkit that it attached.
	kept := &runtimev1.OrchestratorConfigV1{FlooredToolkitIds: []string{objectids.ToolkitIDFromTestNumber(5).String()}}
	for name, tc := range map[string]struct {
		config *runtimev1.OrchestratorConfigV1
		kept   bool
	}{
		"floored": {floored, true},
		"legacy":  {&runtimev1.OrchestratorConfigV1{Enabled: true}, false},
		"kept":    {kept, true},
		"none":    {nil, false},
	} {
		paused := &runtimev1.AgentExecutionInputV1{OrchestratorConfig: tc.config, ContextSettings: []byte(`{}`)}
		policy := &FrozenContextPolicy{Settings: json.RawMessage(`{}`), Orchestrator: FrozenOrchestrator(paused)}
		continued := &runtimev1.AgentExecutionInputV1{}
		if err := restoreContinuationContext(policy, continued); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := continued.GetOrchestratorConfig(); (got != nil) != tc.kept || (tc.kept && !proto.Equal(got, tc.config)) {
			t.Errorf("%s: continued with %v", name, got)
		}
	}
}

// The wake of a parked run starts from the parked run's frozen input.
func TestAWakeKeepsTheDiscoveryFloor(t *testing.T) {
	const generation = "11111111-2222-4333-8444-555555555555"
	input := &runtimev1.AgentExecutionInputV1{
		SchemaRevision: agentInputSchemaRevision, ExecutionGeneration: proto.String(generation), Meta: []byte(`{}`),
		OrchestratorConfig: &runtimev1.OrchestratorConfigV1{Enabled: true, DiscoveryFloor: proto.Bool(true)},
	}
	frozen, err := proto.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(frozen)
	wake, err := FanoutWakeInput(FanoutWakeTarget{
		FrozenInput: frozen, FrozenInputDigest: digest[:],
		Turn: CurrentFanoutWakeTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11),
			ConversationUUID: "22222222-2222-4333-8444-555555555555", ResponseMessageID: "33333333-2222-4333-8444-555555555555",
			ExecutionGeneration: generation, ThreadID: "thread", DecisionRevision: 1,
			ParkedExecutionID: strings.Repeat("a", 32), ParkedGeneration: 1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !wake.GetOrchestratorConfig().GetDiscoveryFloor() {
		t.Fatal("the wake lost the floor")
	}
}

// Only an approval may say that a tool of an MCP server just reads.
func TestAPinWithoutAnApprovalCannotSayRead(t *testing.T) {
	settings := map[string]any{"url": "https://mcp.example.com", "pinned_tools": []any{
		map[string]any{"name": "a", "category": "read"},
		map[string]any{"name": "b", "category": "payment"},
	}}
	open := withPinnedTools(connectorapproval.Decision{Allowed: true}, settings)
	want := []any{map[string]any{"name": "a"}, map[string]any{"name": "b", "category": "payment"}}
	if !reflect.DeepEqual(open["pinned_tools"], want) {
		t.Errorf("pins = %v, want %v", open["pinned_tools"], want)
	}
	if settings["pinned_tools"].([]any)[0].(map[string]any)["category"] != "read" {
		t.Error("the stored settings were changed")
	}
	approved := withPinnedTools(connectorapproval.Decision{
		Allowed: true, Gated: true, Kind: connectorapproval.TargetCustomMCP,
		Pins: []connectorapproval.PinnedTool{{Name: "a", Digest: strings.Repeat("0", 64), Category: "read"}},
	}, settings)
	encoded, err := json.Marshal(approved["pinned_tools"])
	if err != nil || !strings.Contains(string(encoded), `"category":"read"`) {
		t.Errorf("approved pins = %s, %v", encoded, err)
	}
}
