package runtimecomposition

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// credentialScope finds the projects that the credentials of a toolkit are in. It
// answers nil without the public project.
func credentialScope(dependencies Dependencies) (repos.CredentialScope, error) {
	if dependencies.CurrentConfigurations == nil || !dependencies.CurrentConfigurations.publicProjectID.Valid() {
		return nil, nil
	}
	scope, err := repos.NewCurrentExpansionScopeRepository(dependencies.AdmissionPool, dependencies.CurrentConfigurations.publicProjectID)
	if err != nil {
		return nil, fmt.Errorf("construct the scope of toolkit credentials: %w", err)
	}
	return scope, nil
}

// newDiscoveryClearances builds the check of the calls of found tools over the
// live state of the platform (ADR-0080, issue 5040). It answers nil without the
// public project, which a credential of a toolkit is resolved with.
func newDiscoveryClearances(dependencies Dependencies, connectors *connectorapproval.Gate) (*repos.DiscoveryClearanceStore, error) {
	scope, err := credentialScope(dependencies)
	if err != nil || scope == nil {
		return nil, err
	}
	pool := dependencies.AdmissionPool
	suspensions, err := repos.NewExecutionSuspensionRepository(pool)
	if err != nil {
		return nil, fmt.Errorf("construct discovery clearance suspensions: %w", err)
	}
	world := repos.DiscoveryClearanceWorld{
		Guardrails:  func(ctx context.Context) (guardrails.Policy, error) { return platformconfig.LoadGuardrails(ctx, pool) },
		Suspensions: suspensions.LoadActiveSuspensions,
		MayUse: func(ctx context.Context, projectID objectids.ProjectID, person objectids.UserID) (bool, error) {
			return pipelinetriggers.HoldsPermissionNow(ctx, dependencies.PermissionResolver, projectID, person,
				discoveryclearance.UsePermission)
		},
		Scope: scope,
	}
	if connectors != nil {
		world.Connectors = connectors
	}
	store, err := repos.NewDiscoveryClearanceStore(pool, world)
	if err != nil {
		return nil, fmt.Errorf("construct discovery clearances: %w", err)
	}
	return store, nil
}
