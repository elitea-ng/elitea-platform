package api

// The connection check of the webhook routes (ADR-0069 decision 13): the
// version validator's own reads, composed here because the two handlers live
// in packages that do not import each other.

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2core "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	v2pipelinetriggers "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

// webhookConnections adapts the version check of the core handler to the
// webhook routes.
type webhookConnections struct{ core *v2core.Handler }

func (c webhookConnections) CheckWebhookConnections(
	ctx context.Context, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, ownerID objectids.UserID,
) ([]v2pipelinetriggers.ConnectionProblem, error) {
	found, err := c.core.VersionConnectionProblems(ctx, projectID, versionID, ownerID)
	if err != nil {
		return nil, err
	}
	problems := make([]v2pipelinetriggers.ConnectionProblem, 0, len(found))
	for _, problem := range found {
		problems = append(problems, v2pipelinetriggers.ConnectionProblem{
			ToolID: problem.ToolID, ToolkitType: problem.ToolkitType,
			Reason: problem.Reason, Message: problem.Message,
		})
	}
	return problems, nil
}
