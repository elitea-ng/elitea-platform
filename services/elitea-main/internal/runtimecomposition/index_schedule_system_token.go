package runtimecomposition

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// ProjectSystemTokenSource mints the client token of one scheduled run for
// a project's system identity, and checks that identity for the schedule
// preflight (authsvc.PurposeTokenMinter).
type ProjectSystemTokenSource interface {
	MintProjectSystemToken(context.Context, objectids.ProjectID) (authsvc.ProjectSystemToken, error)
	CheckProjectSystemIdentity(context.Context, objectids.ProjectID) (int64, error)
}

type currentProjectSystemTokenAdapter struct {
	source ProjectSystemTokenSource
}

func (adapter currentProjectSystemTokenAdapter) MintProjectSystemToken(
	ctx context.Context,
	projectID int64,
) (storage.ProjectSystemToken, error) {
	token, err := adapter.source.MintProjectSystemToken(ctx, objectids.ProjectIDFromInt64(projectID))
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

// currentProjectSystemIdentityAdapter gives the schedule preflight the
// project-system identity check in the form storage asks for it.
type currentProjectSystemIdentityAdapter struct {
	source ProjectSystemTokenSource
}

func (adapter currentProjectSystemIdentityAdapter) CheckProjectSystemIdentity(
	ctx context.Context,
	projectID int64,
) (int64, error) {
	return adapter.source.CheckProjectSystemIdentity(ctx, objectids.ProjectIDFromInt64(projectID))
}

var _ storage.ProjectSystemIdentityChecker = currentProjectSystemIdentityAdapter{}
