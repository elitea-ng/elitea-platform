package agentexecution

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentworkforce"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

type retiredSet map[objectids.ApplicationID]bool

func (r retiredSet) RetiredAgents(_ context.Context, project objectids.ProjectID, ids []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
	if project != objectids.ProjectIDFromTestNumber(7) {
		return nil, errors.New("wrong project")
	}
	out := map[objectids.ApplicationID]bool{}
	for _, id := range ids {
		if r[id] {
			out[id] = true
		}
	}
	return out, nil
}

// A run of a retired agent is refused with agent_retired; a run whose
// sub-agents (at any depth the walk reads) include a retired one with
// nested_agent_retired (ADR-0050 decision 5g).
func TestAdmissionRefusesRetiredAndNestedRetiredAgents(t *testing.T) {
	t.Parallel()
	request := func(own int64) SubmitRequest {
		return SubmitRequest{
			Identity:     executionapp.AdmissionIdentity{ResourceProjectID: objectids.ProjectIDFromTestNumber(7).String()},
			CapabilityID: executiondomain.AgentApplicationCapability,
			CurrentTurn:  &CurrentApplicationTurn{ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(own))},
			Input: &runtimev1.AgentExecutionInputV1{Application: []byte(`{"version_details":{"tools":[
			    {"id":"00000000-0000-0000-0000-000000000040","type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000031","application_version_id":"00000000-0000-0000-0000-000000000041"}}]}}`)},
		}
	}
	nested := nestedTools{
		{objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)}: `[{"type":"application","settings":{"application_id":"00000000-0000-0000-0000-000000000032","application_version_id":"00000000-0000-0000-0000-000000000042"}}]`,
		{objectids.ApplicationIDFromTestNumber(32), objectids.ApplicationVersionIDFromTestNumber(42)}: `[]`,
	}

	service := (&AdmissionService{}).WithNestedMemoryToolkits(nested).WithRetiredAgents(retiredSet{objectids.ApplicationIDFromTestNumber(30): true})
	var retired *agentworkforce.RetiredError
	if _, _, _, err := service.runToolkitSet(context.Background(), request(30)); !errors.As(err, &retired) || retired.Nested || retired.ApplicationID != objectids.ApplicationIDFromTestNumber(30) {
		t.Fatalf("own retired: %v", err)
	}

	service = (&AdmissionService{}).WithNestedMemoryToolkits(nested).WithRetiredAgents(retiredSet{objectids.ApplicationIDFromTestNumber(32): true})
	if _, _, _, err := service.runToolkitSet(context.Background(), request(30)); !errors.As(err, &retired) || !retired.Nested || retired.ApplicationID != objectids.ApplicationIDFromTestNumber(32) {
		t.Fatalf("grandchild retired: %v", err)
	}

	// Without the nested reader the direct children are still checked.
	service = (&AdmissionService{}).WithRetiredAgents(retiredSet{objectids.ApplicationIDFromTestNumber(31): true})
	if _, _, _, err := service.runToolkitSet(context.Background(), request(30)); !errors.As(err, &retired) || !retired.Nested || retired.ApplicationID != objectids.ApplicationIDFromTestNumber(31) {
		t.Fatalf("child retired: %v", err)
	}

	service = (&AdmissionService{}).WithNestedMemoryToolkits(nested).WithRetiredAgents(retiredSet{})
	if _, _, _, err := service.runToolkitSet(context.Background(), request(30)); err != nil {
		t.Fatalf("no retired agent refused: %v", err)
	}
}

// A parked fan-out wake carries no application id; the frozen application
// names the agent, and a retired one is refused (and the admitter ends the
// wake typed instead of retrying it).
func TestAdmissionRefusesTheFanoutWakeOfARetiredAgent(t *testing.T) {
	t.Parallel()
	request := SubmitRequest{
		Identity:              executionapp.AdmissionIdentity{ResourceProjectID: objectids.ProjectIDFromTestNumber(7).String()},
		CapabilityID:          executiondomain.AgentApplicationCapability,
		CurrentFanoutWakeTurn: &CurrentFanoutWakeTurn{},
		Input:                 &runtimev1.AgentExecutionInputV1{Application: []byte(`{"id":"00000000-0000-0000-0000-000000000030","version_details":{"tools":[]}}`)},
	}
	var retired *agentworkforce.RetiredError
	service := (&AdmissionService{}).WithRetiredAgents(retiredSet{objectids.ApplicationIDFromTestNumber(30): true})
	_, _, _, err := service.runToolkitSet(context.Background(), request)
	if !errors.As(err, &retired) || retired.Nested || retired.ApplicationID != objectids.ApplicationIDFromTestNumber(30) {
		t.Fatalf("fan-out wake of a retired agent: %v", err)
	}
	if !admissionRefusal(err) {
		t.Fatal("the fan-out wake admitter would retry a retired agent instead of ending the wake")
	}
}
