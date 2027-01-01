package agentexecution

import (
	"context"

	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// DiscoveryGate answers what the installation allows for Auto-discovery in
// chats (ADR-0080). application/chatdiscovery.Gate implements it.
type DiscoveryGate interface {
	// DiscoveryMode is the installation's release guard.
	DiscoveryMode(ctx context.Context) chatdiscovery.Mode
	// Off is true when Auto-discovery is switched off for the project: by the
	// installation or by the project's administrator. It holds in every mode.
	Off(ctx context.Context, projectID objectids.ProjectID) bool
	// FloorRequired is true when the runs Auto-discovery starts are under the
	// discovery floor: every call that is not a declared read asks first.
	FloorRequired(ctx context.Context) bool
	// DiscoveryLimits is what one chat may use in the modes after legacy.
	DiscoveryLimits(ctx context.Context) chatdiscovery.Limits
}

// WithDiscovery attaches the discovery gate, in the same after-construction
// idiom as WithFloor. A service without it behaves exactly as before the
// epic: the request field decides and every mode is legacy.
func (service *CurrentApplicationStartService) WithDiscovery(gate DiscoveryGate) *CurrentApplicationStartService {
	if service != nil {
		service.discovery = gate
	}
	return service
}

// discoveryMode is the installation's guard; legacy without a gate.
func (service *CurrentApplicationStartService) discoveryMode(ctx context.Context) chatdiscovery.Mode {
	if service.discovery == nil {
		return chatdiscovery.ModeLegacy
	}
	return service.discovery.DiscoveryMode(ctx)
}

// setDiscoveryFloor puts the floor in the turn's Orchestrator configuration
// when the installation's mode asks for it. Without it the field stays absent,
// so the input of a legacy turn does not change. A turn without a
// configuration has no Auto-discovery and stays as it is.
func (service *CurrentApplicationStartService) setDiscoveryFloor(ctx context.Context, config *runtimev1.OrchestratorConfigV1) {
	if config != nil && service.discovery != nil && service.discovery.FloorRequired(ctx) {
		config.DiscoveryFloor = proto.Bool(true)
	}
}

// discoveryOff is true when something switched Auto-discovery off for this
// turn, whatever the request field says: the installation forbids it or the
// project administrator switched it off.
func (service *CurrentApplicationStartService) discoveryOff(ctx context.Context, projectID objectids.ProjectID) bool {
	return service.discovery != nil && service.discovery.Off(ctx, projectID)
}

// LimitReached starts the refusal of a launch over a limit of the modes after
// legacy. The model reads it as the result of its call; the run goes on.
const LimitReached = "Limit reached: "

// WithDiscoveryLimits is the budget of a turn whose input holds the limits of
// the modes after legacy; without them it is unchanged. The deadline and the
// depth are the same in every mode.
func (b *RootBudget) WithDiscoveryLimits(limits *runtimev1.DiscoveryLimitsV1) *RootBudget {
	if b != nil && limits != nil {
		b.MaxChildSpawns = limits.GetLaunchesPerTurn()
		b.MaxTokens = limits.GetChildTokensPerTurn()
		b.MaxCostMicros = limits.GetChildCostMicrosPerTurn()
	}
	return b
}

func discoveryLimitsProto(limits chatdiscovery.Limits) *runtimev1.DiscoveryLimitsV1 {
	return &runtimev1.DiscoveryLimitsV1{
		SearchesPerTurn:        uint32(limits.SearchesPerTurn),
		DescribesPerTurn:       uint32(limits.DescribesPerTurn),
		LaunchesPerTurn:        uint32(limits.LaunchesPerTurn),
		ChildTokensPerTurn:     uint64(limits.ChildTokensPerTurn),
		ChildCostMicrosPerTurn: chatdiscovery.ChildCostMicrosPerTurn,
	}
}

// automatedOrchestratorRefused is true for a request that asks an automated
// start (a schedule, a webhook, an index run) to carry the Orchestrator in a
// mode after legacy. In legacy nothing is refused, as before.
func (request CurrentAdhocStartRequest) automatedOrchestratorRefused() bool {
	return request.OrchestratorEnabled && request.DiscoveryMode.Governed() && request.TriggerOrigin.Automated()
}
