package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
)

var ErrCurrentPersonalProjectNotFound = errors.New("current personal project not found")

type currentExpansionScopeQueries interface {
	ResolveCurrentPersonalProjectID(context.Context, sqlcgen.ResolveCurrentPersonalProjectIDParams) (pgtype.UUID, error)
}

// CurrentExpansionScopeRepository supplies the current configured public
// project identity and resolves personal projects from the current project and
// auth membership tables. The public identity is injected from configuration;
// this adapter does not assume project 1.
type CurrentExpansionScopeRepository struct {
	queries         currentExpansionScopeQueries
	publicProjectID objectids.ProjectID
}

func NewCurrentExpansionScopeRepository(
	pool *pgxpool.Pool,
	publicProjectID objectids.ProjectID,
) (*CurrentExpansionScopeRepository, error) {
	if pool == nil {
		return nil, errors.New("current expansion scope database is required")
	}
	return newCurrentExpansionScopeRepository(sqlcgen.New(pool), publicProjectID)
}

func newCurrentExpansionScopeRepository(
	queries currentExpansionScopeQueries,
	publicProjectID objectids.ProjectID,
) (*CurrentExpansionScopeRepository, error) {
	if queries == nil || !publicProjectID.Valid() {
		return nil, errors.New("current expansion scope dependencies are required")
	}
	return &CurrentExpansionScopeRepository{
		queries:         queries,
		publicProjectID: publicProjectID,
	}, nil
}

func (r *CurrentExpansionScopeRepository) PublicProjectID(ctx context.Context) (objectids.ProjectID, error) {
	if ctx == nil {
		return objectids.ProjectID{}, configurationapp.ErrInvalidCurrentExpansion
	}
	if err := ctx.Err(); err != nil {
		return objectids.ProjectID{}, err
	}
	return r.publicProjectID, nil
}

func (r *CurrentExpansionScopeRepository) PersonalProjectID(ctx context.Context, userID objectids.UserID) (objectids.ProjectID, error) {
	if ctx == nil || !userID.Valid() {
		return objectids.ProjectID{}, configurationapp.ErrInvalidCurrentExpansion
	}
	if err := ctx.Err(); err != nil {
		return objectids.ProjectID{}, err
	}

	resolved, err := r.queries.ResolveCurrentPersonalProjectID(ctx, sqlcgen.ResolveCurrentPersonalProjectIDParams{
		ProjectName: userref.PersonalProjectName(userID), UserID: &userID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ProjectID{}, ErrCurrentPersonalProjectNotFound
	}
	if err != nil {
		return objectids.ProjectID{}, fmt.Errorf("resolve current personal project: %w", err)
	}
	projectID, ok := objectids.FromPG[objectids.ProjectID](resolved)
	if !ok || !projectID.Valid() {
		return objectids.ProjectID{}, errors.New("resolved current personal project is invalid")
	}
	return projectID, nil
}

var _ configurationapp.CurrentExpansionScope = (*CurrentExpansionScopeRepository)(nil)
