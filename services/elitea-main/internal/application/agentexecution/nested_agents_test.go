package agentexecution

import (
	"context"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

func subAgentEntry(application, version string) string {
	return `{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-0000000000` + application +
		`","application_version_id":"00000000-0000-0000-0000-0000000000` + version + `"}}`
}

// The run records every saved agent it holds as a sub-agent, at any depth,
// so that stopping one of them stops the run: the sub-agent walk's result.
func TestRunRecordsTheSubAgentsAtAnyDepth(t *testing.T) {
	t.Parallel()
	service := (&AdmissionService{}).WithNestedMemoryToolkits(nestedTools{
		{objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)}: `[` + subAgentEntry("32", "42") + `]`,
		{objectids.ApplicationIDFromTestNumber(32), objectids.ApplicationVersionIDFromTestNumber(42)}: `[` + subAgentEntry("33", "43") + `]`,
		{objectids.ApplicationIDFromTestNumber(33), objectids.ApplicationVersionIDFromTestNumber(43)}: `[]`,
	})
	request := SubmitRequest{
		Identity:     executionapp.AdmissionIdentity{ResourceProjectID: objectids.ProjectIDFromTestNumber(7).String()},
		CapabilityID: executiondomain.AgentApplicationCapability,
		Input: &runtimev1.AgentExecutionInputV1{Application: []byte(`{"version_details":{"tools":[` +
			subAgentEntry("31", "41") + `]}}`)},
	}
	_, _, nested, err := service.runToolkitSet(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	want := []objectids.ApplicationID{
		objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationIDFromTestNumber(32), objectids.ApplicationIDFromTestNumber(33),
	}
	if !slices.Equal(nested, want) {
		t.Fatalf("recorded sub-agents = %v, want %v", nested, want)
	}
}

// Without the walk the top-level sub-agents are recorded, and a run without
// sub-agents records none.
func TestRunRecordsTheTopLevelSubAgentsWithoutTheWalk(t *testing.T) {
	t.Parallel()
	request := SubmitRequest{
		Identity:     executionapp.AdmissionIdentity{ResourceProjectID: objectids.ProjectIDFromTestNumber(7).String()},
		CapabilityID: executiondomain.AgentApplicationCapability,
		Input: &runtimev1.AgentExecutionInputV1{Application: []byte(`{"version_details":{"tools":[` +
			subAgentEntry("31", "41") + `]}}`)},
	}
	_, _, nested, err := (&AdmissionService{}).runToolkitSet(context.Background(), request)
	if err != nil || !slices.Equal(nested, []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(31)}) {
		t.Fatalf("recorded = %v, %v", nested, err)
	}
	request.Input = &runtimev1.AgentExecutionInputV1{Application: []byte(`{"version_details":{"tools":[]}}`)}
	_, _, nested, err = (&AdmissionService{}).runToolkitSet(context.Background(), request)
	if err != nil || len(nested) != 0 {
		t.Fatalf("recorded = %v, %v; want none", nested, err)
	}
}

// A fan-out wake resumes the parked run's agent: the kill switch checks the
// wake against it, as it checks the continuation of a run.
func TestAdmissionRunApplicationIDCoversAFanoutWake(t *testing.T) {
	t.Parallel()
	wake := Admission{CurrentFanoutWakeTurn: &CurrentFanoutWakeTurn{}, WakeApplicationID: objectids.ApplicationIDFromTestNumber(5)}
	if got := wake.RunApplicationID(); got != objectids.ApplicationIDFromTestNumber(5) {
		t.Fatalf("wake agent = %v", got)
	}
	turn := Admission{CurrentTurn: &CurrentApplicationTurn{ApplicationID: objectids.ApplicationIDFromTestNumber(6)}}
	if got := turn.RunApplicationID(); got != objectids.ApplicationIDFromTestNumber(6) {
		t.Fatalf("turn agent = %v", got)
	}
	if got := (Admission{}).RunApplicationID(); got.Valid() {
		t.Fatalf("ad hoc agent = %v, want none", got)
	}
}
