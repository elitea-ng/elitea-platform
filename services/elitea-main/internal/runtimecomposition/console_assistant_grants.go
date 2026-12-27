package runtimecomposition

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminassistant"
	executionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/executions"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// consoleAssistantGrants hands the storage layer's redemption the grant issuer
// of the console assistant, and names its one refusal the way the redemption
// reads it.
type consoleAssistantGrants struct{ issuer assistantgrant.RunIssuer }

var _ storage.ConsoleAssistantGrantIssuer = consoleAssistantGrants{}

func (g consoleAssistantGrants) IssueConsoleAssistantGrant(
	ctx context.Context, project objectids.ProjectID, executionID string, actor objectids.UserID,
) (string, bool, error) {
	credential, hidden, err := g.issuer.IssueConsoleAssistantGrant(ctx, project, executionID, actor)
	if errors.Is(err, assistantgrant.ErrNotIssued) {
		return "", hidden, storage.ErrConsoleAssistantNotIssued
	}
	return credential, hidden, err
}

// consoleAssistantEvents is the authorizer of the event stream of a turn of the
// console assistant, or nil when the deployment has no pool to read the turns
// from.
func consoleAssistantEvents(dependencies Dependencies) executionapi.EventAuthorizer {
	if dependencies.AdmissionPool == nil {
		return nil
	}
	return adminassistant.TurnEvents{Pool: dependencies.AdmissionPool, Settings: agenticadmin.Settings}
}
