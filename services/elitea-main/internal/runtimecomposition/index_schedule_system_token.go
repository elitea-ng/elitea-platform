package runtimecomposition

import (
	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// ProjectSystemTokenSource mints the client token of one scheduled run for
// a project's system identity, and checks that identity for the schedule
// preflight (authsvc.PurposeTokenMinter).
type ProjectSystemTokenSource interface {
	MintProjectSystemToken(context.Context, int64) (authsvc.ProjectSystemToken, error)
	CheckProjectSystemIdentity(context.Context, int64) (int64, error)
}

type currentProjectSystemTokenAdapter struct {
	source ProjectSystemTokenSource
}

func (adapter currentProjectSystemTokenAdapter) MintProjectSystemToken(
	ctx context.Context,
	projectID int64,
) (storage.ProjectSystemToken, error) {
	token, err := adapter.source.MintProjectSystemToken(ctx, projectID)
	if err != nil {
		return storage.ProjectSystemToken{}, err
	}
	return storage.NewProjectSystemToken(
		token.ProjectID(),
		token.UserID(),
		token.Token(),
	), nil
}

var _ storage.ProjectSystemTokenIssuer = currentProjectSystemTokenAdapter{}
