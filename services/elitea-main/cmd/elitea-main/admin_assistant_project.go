package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
)

// hiddenProjectProvisioner adapts the project-create pipeline to the narrow
// interface the admin assistant's bootstrap declares: ONE project, named by a
// constant, owned by the platform system identity, with default limits and NO
// members (ADR-0064 section 4).
type hiddenProjectProvisioner struct {
	provisioner *projectprovisioning.Provisioner
}

func (p hiddenProjectProvisioner) ProvisionHidden(
	ctx context.Context, name string, owner objectids.UserID,
) (objectids.ProjectID, error) {
	result, err := p.provisioner.Provision(ctx, projectprovisioning.Request{
		Name:    name,
		OwnerID: owner,
		Plugins: []string{"elitea_core"},
		Hidden:  true,
		Limits:  projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		return objectids.ProjectID{}, err
	}
	return result.ProjectID, nil
}

// Remove deletes a half-made hidden project through the pipeline's own removal.
func (p hiddenProjectProvisioner) Remove(ctx context.Context, project objectids.ProjectID) error {
	_, err := p.provisioner.Deprovision(ctx, project)
	if errors.Is(err, projectprovisioning.ErrProjectNotFound) {
		return nil
	}
	return err
}

// ensureAdminAssistantProject provisions the hidden project once per
// deployment, at start-up. A failure is logged and not fatal: the assistant is
// then not ready and the start route tries again, while every other feature
// of the deployment is unaffected.
func ensureAdminAssistantProject(
	ctx context.Context, pool *pgxpool.Pool, provisioner *projectprovisioning.Provisioner, logger *slog.Logger,
) {
	if pool == nil || provisioner == nil {
		return
	}
	id, err := assistantproject.Ensure(ctx, pool, hiddenProjectProvisioner{provisioner})
	if err != nil {
		logger.Warn("console assistant: the hidden project is not ready", "err", err)
		return
	}
	logger.Info("console assistant: hidden project ready", "project_id", id.String())
}
