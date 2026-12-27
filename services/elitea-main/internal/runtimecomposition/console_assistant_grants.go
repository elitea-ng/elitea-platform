package runtimecomposition

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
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
