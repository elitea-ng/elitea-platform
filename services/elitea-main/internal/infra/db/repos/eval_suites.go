package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// EvalSuitesRepo stores evaluation suites (run settings and limits) in the
// project's tenant schema (tenant/0244_eval_suites_human_scores.sql).
type EvalSuitesRepo struct {
	pool *pgxpool.Pool
}

func NewEvalSuitesRepo(pool *pgxpool.Pool) *EvalSuitesRepo { return &EvalSuitesRepo{pool: pool} }

const evalSuiteColumns = `
	id::text,
	COALESCE(uuid::text, ''),
	name,
	COALESCE(description, ''),
	token_limit_per_case::bigint,
	cost_limit_per_case::float8,
	token_limit_per_run::bigint,
	cost_limit_per_run::float8,
	on_run_limit,
	execution_mode,
	step_limit_per_case,
	time_limit_per_case_seconds,
	store_tool_outputs,
	dimension_overrides,
	excluded_case_ids,
	created_at,
	updated_at`

func scanEvalSuite(row pgx.Row) (evaluation.Suite, error) {
	var suite evaluation.Suite
	var createdAt, updatedAt time.Time
	var overrides, excluded []byte
	err := row.Scan(&suite.ID, &suite.UUID, &suite.Name, &suite.Description,
		&suite.TokenLimitPerCase, &suite.CostLimitPerCase, &suite.TokenLimitPerRun, &suite.CostLimitPerRun,
		&suite.OnRunLimit, &suite.ExecutionMode, &suite.StepLimitPerCase, &suite.TimeLimitPerCaseSeconds,
		&suite.StoreToolOutputs, &overrides, &excluded, &createdAt, &updatedAt)
	if err != nil {
		return evaluation.Suite{}, err
	}
	if err := json.Unmarshal(overrides, &suite.DimensionOverrides); err != nil {
		return evaluation.Suite{}, fmt.Errorf("eval suites: dimension_overrides: %w", err)
	}
	if err := json.Unmarshal(excluded, &suite.ExcludedCaseIDs); err != nil {
		return evaluation.Suite{}, fmt.Errorf("eval suites: excluded_case_ids: %w", err)
	}
	if suite.DimensionOverrides == nil {
		suite.DimensionOverrides = evaluation.DimensionOverrides{}
	}
	if suite.ExcludedCaseIDs == nil {
		suite.ExcludedCaseIDs = []string{}
	}
	suite.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	suite.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	return suite, nil
}

func (r *EvalSuitesRepo) ListSuites(ctx context.Context, projectID string) ([]evaluation.Suite, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(
		`SELECT `+evalSuiteColumns+` FROM %s.eval_suites ORDER BY lower(name), id`, schema))
	if err != nil {
		return nil, fmt.Errorf("eval suites: list: %w", err)
	}
	defer rows.Close()
	suites := []evaluation.Suite{}
	for rows.Next() {
		suite, scanErr := scanEvalSuite(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("eval suites: scan: %w", scanErr)
		}
		suites = append(suites, suite)
	}
	return suites, rows.Err()
}

func (r *EvalSuitesRepo) GetSuite(ctx context.Context, projectID, suiteID string) (evaluation.Suite, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return evaluation.Suite{}, err
	}
	id, err := parseEvalID(suiteID, "suite")
	if err != nil {
		return evaluation.Suite{}, err
	}
	suite, err := scanEvalSuite(r.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT `+evalSuiteColumns+` FROM %s.eval_suites WHERE id = $1`, schema), id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return evaluation.Suite{}, apierr.NotFound("suite not found")
		}
		return evaluation.Suite{}, fmt.Errorf("eval suites: get: %w", err)
	}
	return suite, nil
}

func (r *EvalSuitesRepo) CreateSuite(ctx context.Context, projectID string, in evaluation.SuiteWrite) (evaluation.Suite, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return evaluation.Suite{}, err
	}
	suite, err := scanEvalSuite(r.pool.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.eval_suites (
			name, description, token_limit_per_case, cost_limit_per_case,
			token_limit_per_run, cost_limit_per_run, on_run_limit,
			execution_mode, step_limit_per_case, time_limit_per_case_seconds, store_tool_outputs,
			dimension_overrides, excluded_case_ids
		) VALUES ($1, NULLIF($2, ''), $3::int, $4::float8, $5::int, $6::float8, $7,
			$8, $9::int, $10::int, COALESCE($11::boolean, true),
			COALESCE($12::jsonb, '{}'::jsonb), COALESCE($13::jsonb, '[]'::jsonb))
		RETURNING `+evalSuiteColumns, schema),
		in.Name, in.Description, in.TokenLimitPerCase, in.CostLimitPerCase,
		in.TokenLimitPerRun, in.CostLimitPerRun, in.OnRunLimit,
		in.ExecutionMode, in.StepLimitPerCase, in.TimeLimitPerCaseSeconds, in.StoreToolOutputs,
		suiteJSON(in.DimensionOverrides, in.DimensionOverrides == nil), suiteJSON(in.ExcludedCaseIDs, in.ExcludedCaseIDs == nil)))
	if err != nil {
		return evaluation.Suite{}, wrapEvalWrite("suite create", err)
	}
	return suite, nil
}

func (r *EvalSuitesRepo) UpdateSuite(ctx context.Context, projectID, suiteID string, in evaluation.SuiteWrite) (evaluation.Suite, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return evaluation.Suite{}, err
	}
	id, err := parseEvalID(suiteID, "suite")
	if err != nil {
		return evaluation.Suite{}, err
	}
	suite, err := scanEvalSuite(r.pool.QueryRow(ctx, fmt.Sprintf(`
		UPDATE %s.eval_suites
		SET name = $2, description = NULLIF($3, ''),
		    token_limit_per_case = $4::int, cost_limit_per_case = $5::float8,
		    token_limit_per_run = $6::int, cost_limit_per_run = $7::float8,
		    on_run_limit = $8, execution_mode = $9, step_limit_per_case = $10::int,
		    time_limit_per_case_seconds = $11::int, store_tool_outputs = COALESCE($12::boolean, true),
		    dimension_overrides = COALESCE($13::jsonb, dimension_overrides),
		    excluded_case_ids = COALESCE($14::jsonb, excluded_case_ids),
		    updated_at = now()
		WHERE id = $1
		RETURNING `+evalSuiteColumns, schema),
		id, in.Name, in.Description, in.TokenLimitPerCase, in.CostLimitPerCase,
		in.TokenLimitPerRun, in.CostLimitPerRun, in.OnRunLimit,
		in.ExecutionMode, in.StepLimitPerCase, in.TimeLimitPerCaseSeconds, in.StoreToolOutputs,
		suiteJSON(in.DimensionOverrides, in.DimensionOverrides == nil), suiteJSON(in.ExcludedCaseIDs, in.ExcludedCaseIDs == nil)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return evaluation.Suite{}, apierr.NotFound("suite not found")
		}
		return evaluation.Suite{}, wrapEvalWrite("suite update", err)
	}
	return suite, nil
}

func (r *EvalSuitesRepo) DeleteSuite(ctx context.Context, projectID, suiteID string) error {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	id, err := parseEvalID(suiteID, "suite")
	if err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.eval_suites WHERE id = $1`, schema), id)
	if err != nil {
		return fmt.Errorf("eval suites: delete: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apierr.NotFound("suite not found")
	}
	return nil
}

// suiteJSON is the JSON a suite column takes, or nil (SQL NULL) for an absent
// field, which an update reads as "keep what is stored".
func suiteJSON(value any, absent bool) []byte {
	if absent {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return encoded
}
