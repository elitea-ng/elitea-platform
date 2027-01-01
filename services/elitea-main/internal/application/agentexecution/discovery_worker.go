package agentexecution

import (
	"slices"

	"google.golang.org/protobuf/reflect/protoreflect"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// governedOrchestratorFields are the fields of OrchestratorConfigV1 that only a
// worker with the capability runtime.orchestrator_governed.v1 reads: 16 is the
// list of the governed modes, 17 the floor, 18 the attached toolkits that are
// under the floor (ADR-0080). A worker checks its
// input byte for byte, so one without the capability refuses a field it does
// not know. A field added after a release has shipped the capability needs a
// capability of its own.
var governedOrchestratorFields = []protoreflect.FieldNumber{16, 17, 18}

// NeedsGovernedOrchestrator reports whether a config holds a field that only a
// worker with runtime.orchestrator_governed.v1 reads. A legacy config holds
// none.
func NeedsGovernedOrchestrator(config *runtimev1.OrchestratorConfigV1) bool {
	needs := false
	config.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		needs = slices.Contains(governedOrchestratorFields, field.Number())
		return !needs
	})
	return needs
}
