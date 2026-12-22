package repos

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
)

// EvalCodeScorerAppName is the name of the pipeline application that holds a
// project's code-dimension scorers (issue 4128). One application per project
// holds one version per distinct validation program; the evaluation
// orchestrator runs each case of a code dimension as a run of that version, so
// the code runs in the code sandbox with the admission, limits and audit of a
// pipeline run.
const EvalCodeScorerAppName = "Evaluation code scorer (system)"

// evalCodeScorerDescription says what the application is for, where a person
// who finds it in the project's list reads it.
const evalCodeScorerDescription = "Created and used by agent evaluation to score dimensions with the Code engine. Do not edit or delete it: an evaluation run that uses a code dimension recreates it."

// EvalCodeScorerStore provisions the scorer pipeline versions.
type EvalCodeScorerStore struct {
	pool *pgxpool.Pool
}

// NewEvalCodeScorerStore builds the store; a nil pool is refused.
func NewEvalCodeScorerStore(pool *pgxpool.Pool) (*EvalCodeScorerStore, error) {
	if pool == nil {
		return nil, errors.New("evaluation: a database pool is required")
	}
	return &EvalCodeScorerStore{pool: pool}, nil
}

// EnsureScorer returns the application and the version that run the pipeline
// definition `instructions`, creating them on first use. versionName is unique
// per program (a digest), so a dimension whose code did not change reuses its
// version and an edited one gets a new version beside it. A transaction-scoped
// advisory lock per project makes concurrent first uses create one
// application.
func (s *EvalCodeScorerStore) EnsureScorer(
	ctx context.Context, projectID, authorID int64, versionName, instructions string,
) (int64, int64, error) {
	schema, err := evalSchemaOf(projectID)
	if err != nil {
		return 0, 0, err
	}
	author, err := ownership.NewUserID(authorID)
	if err != nil {
		return 0, 0, fmt.Errorf("evaluation: the scorer's author is invalid: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("evaluation: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"evaluation-code-scorer:"+strconv.FormatInt(projectID, 10)); err != nil {
		return 0, 0, fmt.Errorf("evaluation: lock: %w", err)
	}

	version := applications.Version{
		Name:             versionName,
		AuthorID:         authorID,
		AgentType:        pipelineAgentType,
		Instructions:     instructions,
		LLMSettings:      map[string]any{},
		Meta:             map[string]any{"step_limit": 5, "internal_tools": []any{}, "system": "evaluation_code_scorer"},
		PipelineSettings: map[string]any{"nodes": []any{}, "edges": []any{}},
	}

	var appID int64
	err = tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT id FROM %s.applications WHERE name = $1 ORDER BY id LIMIT 1`, schema), EvalCodeScorerAppName).Scan(&appID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		created, createErr := createApplicationTx(ctx, tx, applications.CreateRequest{
			ProjectID:      strconv.FormatInt(projectID, 10),
			Name:           EvalCodeScorerAppName,
			Description:    evalCodeScorerDescription,
			Type:           pipelineAgentType,
			AuthorID:       author,
			InitialVersion: &version,
		})
		if createErr != nil {
			return 0, 0, fmt.Errorf("evaluation: create the scorer: %w", createErr)
		}
		if len(created.Versions) != 1 {
			return 0, 0, errors.New("evaluation: the scorer was created without its version")
		}
		createdApp, parseErr := strconv.ParseInt(created.ID, 10, 64)
		createdVersion, versionErr := strconv.ParseInt(created.Versions[0].ID, 10, 64)
		if parseErr != nil || versionErr != nil {
			return 0, 0, errors.New("evaluation: the scorer's ids could not be read")
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, 0, fmt.Errorf("evaluation: commit: %w", err)
		}
		return createdApp, createdVersion, nil
	case err != nil:
		return 0, 0, fmt.Errorf("evaluation: find the scorer: %w", err)
	}

	var versionID int64
	err = tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT id FROM %s.application_versions WHERE application_id = $1 AND name = $2`, schema),
		appID, versionName).Scan(&versionID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		inserted, insertErr := insertVersion(ctx, tx, schema, strconv.FormatInt(appID, 10), version)
		if insertErr != nil {
			return 0, 0, fmt.Errorf("evaluation: create the scorer version: %w", insertErr)
		}
		parsed, parseErr := strconv.ParseInt(inserted.ID, 10, 64)
		if parseErr != nil {
			return 0, 0, errors.New("evaluation: the scorer version's id could not be read")
		}
		versionID = parsed
	case err != nil:
		return 0, 0, fmt.Errorf("evaluation: find the scorer version: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("evaluation: commit: %w", err)
	}
	return appID, versionID, nil
}
