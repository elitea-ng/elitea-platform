package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

// discoveryGateStub is the installation's setting as the start service reads
// it.
type discoveryGateStub struct {
	mode      chatdiscovery.Mode
	forbidden bool
}

func (stub discoveryGateStub) DiscoveryMode(context.Context) chatdiscovery.Mode { return stub.mode }
func (stub discoveryGateStub) Forbidden(context.Context) bool                   { return stub.forbidden }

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
