package eliteacore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

func evalText(entry map[string]any, key string) string { v, _ := entry[key].(string); return v }

func evalNumber(entry map[string]any, key string) (float64, bool) {
	v, ok := entry[key].(float64)
	return v, ok
}

func evalInt(entry map[string]any, key string) *int64 {
	if v, ok := entry[key].(float64); ok && v > 0 {
		n := int64(v)
		return &n
	}
	return nil
}

func evalFloat(entry map[string]any, key string) *float64 {
	if v, ok := entry[key].(float64); ok && v > 0 {
		return &v
	}
	return nil
}

// validDimension checks what the table checks, so that a file edited by hand
// cannot fail the whole restore with a constraint: the entry is skipped.
func validDimension(entry map[string]any) bool {
	name := strings.TrimSpace(evalText(entry, "name"))
	if name == "" || len([]rune(name)) > 128 {
		return false
	}
	if !slices.Contains([]string{"binary", "ordinal", "continuous"}, evalText(entry, "scale_type")) ||
		!slices.Contains([]string{"higher_better", "lower_better"}, evalText(entry, "polarity")) {
		return false
	}
	low, okLow := evalNumber(entry, "scale_min")
	high, okHigh := evalNumber(entry, "scale_max")
	if !okLow || !okHigh || low >= high {
		return false
	}
	engines := evalEngines(entry)
	if len(engines) == 0 {
		return false
	}
	for _, engine := range engines {
		if !slices.Contains([]string{"ai", "human", "code"}, engine) {
			return false
		}
	}
	if slices.Contains(engines, "code") && (len(engines) != 1 || strings.TrimSpace(evalText(entry, "code")) == "") {
		return false
	}
	if operator := evalText(entry, "default_target_operator"); operator != "" && !slices.Contains([]string{">=", ">", "<=", "<", "=="}, operator) {
		return false
	}
	if contract := evalText(entry, "return_contract"); contract != "" && contract != "bool" && contract != "number" {
		return false
	}
	_, hasTarget := evalNumber(entry, "default_target")
	return hasTarget == (evalText(entry, "default_target_operator") != "")
}

func evalEngines(entry map[string]any) []string {
	raw, _ := entry["allowed_engines"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func validSuite(entry map[string]any) bool {
	name := strings.TrimSpace(evalText(entry, "name"))
	if name == "" || len([]rune(name)) > 128 {
		return false
	}
	return slices.Contains([]string{"stop", "report"}, evalText(entry, "on_run_limit")) &&
		slices.Contains([]string{"predict_blocking", "runtime_plane"}, evalText(entry, "execution_mode"))
}

// restoreEvaluation writes the dimensions and the suites of the archive, and,
// for a project that this restore made, the proactivity setting. The webhook
// switch of the archive is read and not written: it lets a person make grants
// that run without asking, so it stays off until a person turns it on. An entry
// that the table would refuse is skipped and counted.
func restoreEvaluation(ctx context.Context, tx pgx.Tx, s string, person objectids.UserID, defs projectbackup.Definitions, newProject bool) ([]projectbackup.Skipped, []projectbackup.ObjectPlan, error) {
	var skipped []projectbackup.Skipped
	var written []projectbackup.ObjectPlan
	dimensionIDs := map[string]string{}
	dimensionSkips, suiteSkips, created := 0, 0, 0
	for _, entry := range defs.Dimensions {
		if !validDimension(entry) {
			dimensionSkips++
			continue
		}
		var target any
		if v, ok := evalNumber(entry, "default_target"); ok {
			target = v
		}
		low, _ := evalNumber(entry, "scale_min")
		high, _ := evalNumber(entry, "scale_max")
		weight, ok := evalNumber(entry, "default_weight")
		if !ok || weight < 0 {
			weight = 1
		}
		var id string
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.eval_dimensions (name, description, tier, allowed_engines, scale_type, scale_min, scale_max, polarity,
				default_weight, default_target, default_target_operator, code, return_contract, path_rule)
			VALUES ($1, NULLIF($2, ''), 'project', $3::text[], $4, $5, $6, $7, $8, $9::float8, NULLIF($10, ''), NULLIF($11, ''), NULLIF($12, ''), NULLIF($13, ''))
			RETURNING id::text`, s),
			strings.TrimSpace(evalText(entry, "name")), evalText(entry, "description"), evalEngines(entry), evalText(entry, "scale_type"), low, high,
			evalText(entry, "polarity"), weight, target, evalText(entry, "default_target_operator"), evalText(entry, "code"),
			evalText(entry, "return_contract"), evalText(entry, "path_rule")).Scan(&id); err != nil {
			return nil, nil, fmt.Errorf("restore: write a dimension: %w", err)
		}
		dimensionIDs[evalText(entry, "import_uuid")] = id
		created++
	}
	if created > 0 {
		written = append(written, projectbackup.ObjectPlan{Type: "dimension", Create: created})
	}
	created = 0
	for _, entry := range defs.Suites {
		if !validSuite(entry) {
			suiteSkips++
			continue
		}
		overrides := map[string]any{}
		raw, _ := entry["dimension_overrides"].(map[string]any)
		for importUUID, override := range raw {
			if id, ok := dimensionIDs[importUUID]; ok {
				overrides[id] = override
			}
		}
		overridesJSON, err := json.Marshal(overrides)
		if err != nil {
			suiteSkips++
			continue
		}
		var stepLimit, timeLimit any
		if v := evalInt(entry, "step_limit_per_case"); v != nil {
			stepLimit = *v
		}
		if v := evalInt(entry, "time_limit_per_case_seconds"); v != nil {
			timeLimit = *v
		}
		store, ok := entry["store_tool_outputs"].(bool)
		if !ok {
			store = true
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.eval_suites (name, description, token_limit_per_case, cost_limit_per_case, token_limit_per_run, cost_limit_per_run,
				on_run_limit, execution_mode, step_limit_per_case, time_limit_per_case_seconds, store_tool_outputs, dimension_overrides, excluded_case_ids)
			VALUES ($1, NULLIF($2, ''), $3::int, $4::float8, $5::int, $6::float8, $7, $8, $9::int, $10::int, $11, $12::jsonb, '[]'::jsonb)`, s),
			strings.TrimSpace(evalText(entry, "name")), evalText(entry, "description"),
			evalInt(entry, "token_limit_per_case"), evalFloat(entry, "cost_limit_per_case"),
			evalInt(entry, "token_limit_per_run"), evalFloat(entry, "cost_limit_per_run"),
			evalText(entry, "on_run_limit"), evalText(entry, "execution_mode"), stepLimit, timeLimit, store, string(overridesJSON)); err != nil {
			return nil, nil, fmt.Errorf("restore: write a suite: %w", err)
		}
		created++
	}
	if created > 0 {
		written = append(written, projectbackup.ObjectPlan{Type: "suite", Create: created})
	}
	if dimensionSkips > 0 {
		skipped = append(skipped, projectbackup.Skipped{Category: projectbackup.CategoryDefinitions, Reason: "dimension_not_valid", Count: dimensionSkips})
	}
	if suiteSkips > 0 {
		skipped = append(skipped, projectbackup.Skipped{Category: projectbackup.CategoryDefinitions, Reason: "suite_not_valid", Count: suiteSkips})
	}
	if enabled, ok := defs.Settings["proactive_agents_enabled"].(bool); ok && newProject {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.project_proactivity_settings (id, proactive_agents_enabled, updated_by) VALUES (1, $1, $2)
			ON CONFLICT (id) DO NOTHING`, s), enabled, person); err != nil {
			return nil, nil, fmt.Errorf("restore: write the proactivity setting: %w", err)
		}
	}
	return skipped, written, nil
}
