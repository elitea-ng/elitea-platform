package eliteacore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// readEvaluation reads the evaluation set-up of the project that a backup
// carries with the definitions: the dimensions of the library (tier project),
// the suites with their changes to dimensions, and two settings of the project.
// The datasets travel with their agents already, so the set-up comes back whole.
func (b *BackupSource) readEvaluation(ctx context.Context, s string, out *projectbackup.Definitions) error {
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT id::text, name, COALESCE(description, ''), tier, allowed_engines, scale_type, scale_min, scale_max, polarity,
		       default_weight, default_target, COALESCE(default_target_operator, ''), COALESCE(code, ''),
		       COALESCE(return_contract, ''), COALESCE(path_rule, '')
		FROM %s.eval_dimensions WHERE tier = 'project' ORDER BY lower(name), id`, s))
	if err != nil {
		return fmt.Errorf("backup: read the evaluation dimensions: %w", err)
	}
	carried := map[string]string{}
	for rows.Next() {
		var id, name, description, tier, scaleType, polarity, operator, code, contract, pathRule string
		var engines []string
		var scaleMin, scaleMax, weight float64
		var target *float64
		if err := rows.Scan(&id, &name, &description, &tier, &engines, &scaleType, &scaleMin, &scaleMax, &polarity,
			&weight, &target, &operator, &code, &contract, &pathRule); err != nil {
			rows.Close()
			return fmt.Errorf("backup: scan a dimension: %w", err)
		}
		importUUID := "dimension-" + id
		carried[id] = importUUID
		entry := map[string]any{
			"name": name, "description": description, "tier": tier, "import_uuid": importUUID,
			"allowed_engines": engines, "scale_type": scaleType, "scale_min": scaleMin, "scale_max": scaleMax, "polarity": polarity,
			"default_weight": weight, "default_target_operator": operator, "code": code, "return_contract": contract, "path_rule": pathRule,
		}
		if target != nil {
			entry["default_target"] = *target
		}
		out.Dimensions = append(out.Dimensions, entry)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup: read the evaluation dimensions: %w", err)
	}

	suiteRows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT id::text, name, COALESCE(description, ''), token_limit_per_case::bigint, cost_limit_per_case::float8,
		       token_limit_per_run::bigint, cost_limit_per_run::float8, on_run_limit, execution_mode,
		       step_limit_per_case, time_limit_per_case_seconds, store_tool_outputs, dimension_overrides
		FROM %s.eval_suites ORDER BY lower(name), id`, s))
	if err != nil {
		return fmt.Errorf("backup: read the evaluation suites: %w", err)
	}
	for suiteRows.Next() {
		var id, name, description, onLimit, mode string
		var tokenCase, tokenRun *int64
		var costCase, costRun *float64
		var stepLimit, timeLimit *int
		var storeOutputs bool
		var overridesJSON []byte
		if err := suiteRows.Scan(&id, &name, &description, &tokenCase, &costCase, &tokenRun, &costRun, &onLimit, &mode,
			&stepLimit, &timeLimit, &storeOutputs, &overridesJSON); err != nil {
			suiteRows.Close()
			return fmt.Errorf("backup: scan a suite: %w", err)
		}
		// The changes to dimensions are keyed by the id of the dimension; in the
		// file they are keyed by the name inside the file. A change to a dimension
		// that is not carried is dropped.
		var overrides map[string]any
		if len(overridesJSON) > 0 {
			if err := json.Unmarshal(overridesJSON, &overrides); err != nil {
				suiteRows.Close()
				return errors.New("backup: the overrides of a suite do not decode")
			}
		}
		renamed := map[string]any{}
		for dimensionID, override := range overrides {
			if importUUID, ok := carried[dimensionID]; ok {
				renamed[importUUID] = override
			}
		}
		out.Suites = append(out.Suites, map[string]any{
			"name": name, "description": description, "import_uuid": "suite-" + id,
			"token_limit_per_case": tokenCase, "cost_limit_per_case": costCase, "token_limit_per_run": tokenRun, "cost_limit_per_run": costRun,
			"on_run_limit": onLimit, "execution_mode": mode, "step_limit_per_case": stepLimit, "time_limit_per_case_seconds": timeLimit,
			"store_tool_outputs": storeOutputs, "dimension_overrides": renamed,
		})
	}
	suiteRows.Close()
	if err := suiteRows.Err(); err != nil {
		return fmt.Errorf("backup: read the evaluation suites: %w", err)
	}

	settings := map[string]any{}
	var proactive bool
	switch err := b.h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT proactive_agents_enabled FROM %s.project_proactivity_settings LIMIT 1`, s)).Scan(&proactive); {
	case err == nil:
		settings["proactive_agents_enabled"] = proactive
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return fmt.Errorf("backup: read the proactivity setting: %w", err)
	}
	var grants bool
	switch err := b.h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT webhook_grants FROM %s.inbound_webhook_project_settings LIMIT 1`, s)).Scan(&grants); {
	case err == nil:
		settings["webhook_run_without_asking"] = grants
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return fmt.Errorf("backup: read the webhook setting: %w", err)
	}
	if len(settings) > 0 {
		out.Settings = settings
	}
	return nil
}
