package agentexecution

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// DiscoveryGate answers what the installation allows for Auto-discovery in
// chats (ADR-0080). application/chatdiscovery.Gate implements it.
type DiscoveryGate interface {
	// DiscoveryMode is the installation's release guard.
	DiscoveryMode(ctx context.Context) chatdiscovery.Mode
	// Forbidden is true when the installation ended Auto-discovery.
	Forbidden(ctx context.Context) bool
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

// discoveryOff is true when something switched Auto-discovery off for this
// turn, whatever the request field says: the installation forbids it. The
// project and item switches join it in the stories that add them.
func (service *CurrentApplicationStartService) discoveryOff(ctx context.Context, _ objectids.ProjectID) bool {
	return service.discovery != nil && service.discovery.Forbidden(ctx)
}

// automatedOrchestratorRefused is true for a request that asks an automated
// start (a schedule, a webhook, an index run) to carry the Orchestrator in a
// mode after legacy. In legacy nothing is refused, as before.
func (request CurrentAdhocStartRequest) automatedOrchestratorRefused() bool {
	return request.OrchestratorEnabled && request.DiscoveryMode.Governed() && request.TriggerOrigin.Automated()
}
