package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

// evalCodeScorerMarker is the value of the application's meta `system` key
// that says it is the scorer, so that an application with the same name made
// by a person is not.
const evalCodeScorerMarker = "evaluation_code_scorer"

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
	ctx context.Context, projectID objectids.ProjectID, authorID objectids.UserID, versionName, instructions string,
) (objectids.ApplicationID, objectids.ApplicationVersionID, error) {
	schema, err := evalSchemaOf(projectID)
	if err != nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, err
	}
	author, err := ownership.NewUserID(authorID)
	if err != nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: the scorer's author is invalid: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"evaluation-code-scorer:"+projectID.String()); err != nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: lock: %w", err)
	}

	version := applications.Version{
		Name:             versionName,
		AuthorID:         authorID,
		AgentType:        pipelineAgentType,
		Instructions:     instructions,
		LLMSettings:      map[string]any{},
		Meta:             map[string]any{"step_limit": 5, "internal_tools": []any{}},
		PipelineSettings: map[string]any{"nodes": []any{}, "edges": []any{}},
	}

	// The application is the one carrying the platform's `system` marker in
	// its meta. A name is not enough: a person may name an application the
	// same, and that one is never used or written to. Only this store writes
	// the marker, and the application routes refuse a marked application.
	var appID objectids.ApplicationID
	err = tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT a.id FROM %s.applications a WHERE a.meta ->> 'system' = $1 ORDER BY a.created_at, a.id LIMIT 1`, schema),
		evalCodeScorerMarker).Scan(&appID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		created, createErr := createApplicationTx(ctx, tx, applications.CreateRequest{
			ProjectID:      projectID.String(),
			Name:           EvalCodeScorerAppName,
			Description:    evalCodeScorerDescription,
			Type:           pipelineAgentType,
			AuthorID:       author,
			InitialVersion: &version,
		})
		if createErr != nil {
			return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: create the scorer: %w", createErr)
		}
		if len(created.Versions) != 1 {
			return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, errors.New("evaluation: the scorer was created without its version")
		}
		createdApp, okApp := objectids.Param[objectids.ApplicationID](created.ID)
		if okApp {
			if _, markErr := tx.Exec(ctx, fmt.Sprintf(
				`UPDATE %s.applications SET meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('system', $1::text) WHERE id = $2`, schema),
				evalCodeScorerMarker, createdApp); markErr != nil {
				return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: mark the scorer: %w", markErr)
			}
		}
		createdVersion, okVersion := objectids.Param[objectids.ApplicationVersionID](created.Versions[0].ID)
		if !okApp || !okVersion {
			return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, errors.New("evaluation: the scorer's ids could not be read")
		}
		if err := tx.Commit(ctx); err != nil {
			return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: commit: %w", err)
		}
		return createdApp, createdVersion, nil
	case err != nil:
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: find the scorer: %w", err)
	}

	// A version that exists is used only with the program it is named for. A
	// person who can edit the application could have changed it, and a score
	// must be the score of the dimension's code, so the stored program is put
	// back before every use.
	var versionID objectids.ApplicationVersionID
	var stored *string
	err = tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT id, instructions FROM %s.application_versions WHERE application_id = $1 AND name = $2`, schema),
		appID, versionName).Scan(&versionID, &stored)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		inserted, insertErr := insertVersion(ctx, tx, schema, appID.String(), version)
		if insertErr != nil {
			return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: create the scorer version: %w", insertErr)
		}
		parsed, okParsed := objectids.Param[objectids.ApplicationVersionID](inserted.ID)
		if !okParsed {
			return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, errors.New("evaluation: the scorer version's id could not be read")
		}
		versionID = parsed
	case err != nil:
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: find the scorer version: %w", err)
	case stored == nil || *stored != instructions:
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s.application_versions SET instructions = $1, agent_type = 'pipeline' WHERE id = $2`, schema),
			instructions, versionID); err != nil {
			return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: restore the scorer version: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, fmt.Errorf("evaluation: commit: %w", err)
	}
	return appID, versionID, nil
}
