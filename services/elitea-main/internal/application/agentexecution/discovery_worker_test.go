package agentexecution

import (
	"slices"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

func TestOnlyTheInputOfTheModesAfterLegacyNeedsAGovernedWorker(t *testing.T) {
	legacy := &runtimev1.OrchestratorConfigV1{
		Enabled: true, CapabilityIndexJson: []byte("[]"), SearchOnlyMode: true, TotalCapabilities: 3, MaxDelegationDepth: 2,
	}
	for name, config := range map[string]*runtimev1.OrchestratorConfigV1{"no config": nil, "empty": {}, "every legacy field": legacy} {
		if NeedsGovernedOrchestrator(config) {
			t.Errorf("%s: a legacy turn waits for a newer worker", name)
		}
	}
	if !NeedsGovernedOrchestrator(governedOrchestratorConfig(listItems(1), chatdiscovery.ModeGoverned, chatdiscovery.DefaultLimits())) {
		t.Error("a governed turn may go to an older worker")
	}
}

// A field that is not of the first release of the message is unknown to an
// older worker, which then refuses the input.
func TestEveryNewOrchestratorFieldIsHeldBackFromAnOlderWorker(t *testing.T) {
	fields := (&runtimev1.OrchestratorConfigV1{}).ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		number := fields.Get(i).Number()
		if number > 5 && !slices.Contains(governedOrchestratorFields, number) {
			t.Errorf("field %d (%s) has no worker capability", number, fields.Get(i).Name())
		}
	}
}
