package runtimecomposition

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// NewDiscoveryToolkitRules builds the rule of which toolkits a chat may find
// (ADR-0080) over the sources that an attached toolkit is judged by. The process
// builds it once: the chat's capability answer and the turns read the same one.
func NewDiscoveryToolkitRules(
	pool *pgxpool.Pool, worker *WorkerToolkitCapability, suspensions repos.SuspensionChecker, admission profile.Admission,
) (*chatdiscoveryapp.ToolkitRules, error) {
	guardrails, err := platformconfig.NewGuardrailPolicyAdapter(pool)
	if err != nil {
		return nil, fmt.Errorf("construct the guardrails of discovered toolkits: %w", err)
	}
	connectors, _, err := repos.ComposeConnectorGate(pool, admission.Governed())
	if err != nil {
		return nil, fmt.Errorf("construct the connector gate of discovered toolkits: %w", err)
	}
	runs, err := repos.NewRunGovernance(pool)
	if err != nil {
		return nil, fmt.Errorf("construct the run profile of discovered toolkits: %w", err)
	}
	return chatdiscoveryapp.NewToolkitRules(chatdiscoveryapp.ToolkitSources{
		Worker: worker, Guardrails: guardrails, Types: toolkitcatalogue.NewStore(pool), Connectors: connectors,
		Suspensions: suspensions, Runs: runs,
		GovernedNow: func(ctx context.Context) bool { return admission.Effective(ctx).Governed() },
	}), nil
}
