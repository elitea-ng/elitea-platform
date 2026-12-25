package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestInternalInstructionPatchBacksUpEveryVersionScopedAttachment(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	applicationID, versionID := seedInternalApplicationVersion(t, pool)
	executor := newPostgresInternalApplicationExecutor(pool)
	original := "First rule.\nSecond rule."

	result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalPatchInstructions, map[string]any{
		"application_id":               applicationID.String(),
		"version_id":                   versionID.String(),
		"expected_instructions_sha256": instructionsSHA256(original),
		"old_text":                     "Second rule.",
		"replacement":                  "Updated second rule.",
	})
	if err != nil {
		t.Fatalf("patch instructions: %v", err)
	}
	if result.status != 201 {
		t.Fatalf("patch status = %d, body = %s", result.status, result.body)
	}
	var response map[string]any
	if err := json.Unmarshal(result.body, &response); err != nil {
		t.Fatalf("decode patch response: %v", err)
	}
	backup := response["mcp_backup_version"].(map[string]any)
	backupID, ok := objectids.Param[objectids.ApplicationVersionID](backup["id"].(string))
	if !ok {
		t.Fatalf("backup id is not a GUID: %v", backup["id"])
	}
	if !strings.HasPrefix(backup["name"].(string), "mcp-backup-"+versionID.String()+"-") {
		t.Fatalf("backup = %v", backup)
	}

	var sourceInstructions, backupInstructions string
	if err := pool.QueryRow(context.Background(), `
		SELECT instructions FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, versionID).Scan(&sourceInstructions); err != nil {
		t.Fatalf("read patched source: %v", err)
	}
	if err := pool.QueryRow(context.Background(), `
		SELECT instructions FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, backupID).Scan(&backupInstructions); err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if sourceInstructions != "First rule.\nUpdated second rule." || backupInstructions != original {
		t.Fatalf("source=%q backup=%q", sourceInstructions, backupInstructions)
	}
	for table, foreignKey := range map[string]string{
		"application_variables":               "application_version_id",
		"application_version_tag_association": "version_id",
		"entity_tool_mapping":                 "entity_version_id",
		"entity_skill_mapping":                "entity_version_id",
	} {
		var count int
		query := fmt.Sprintf("SELECT count(*) FROM p_00000000000000000000000000000001.%s WHERE %s = $1", table, foreignKey)
		if err := pool.QueryRow(context.Background(), query, backupID).Scan(&count); err != nil {
			t.Fatalf("count backup %s: %v", table, err)
		}
		if count != 1 {
			t.Fatalf("backup %s rows = %d, want 1", table, count)
		}
	}

	var backupCountBefore int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM p_00000000000000000000000000000001.application_versions
		WHERE application_id = $1 AND name LIKE 'mcp-backup-%'`, applicationID).Scan(&backupCountBefore); err != nil {
		t.Fatalf("count backups: %v", err)
	}
	stale, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalPatchInstructions, map[string]any{
		"application_id":               applicationID.String(),
		"version_id":                   versionID.String(),
		"expected_instructions_sha256": instructionsSHA256(original),
		"replace_all":                  true,
		"replacement":                  "A stale rewrite.",
	})
	if err != nil {
		t.Fatalf("stale patch: %v", err)
	}
	if stale.status != 409 {
		t.Fatalf("stale status = %d, body = %s", stale.status, stale.body)
	}
	var backupCountAfter int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM p_00000000000000000000000000000001.application_versions
		WHERE application_id = $1 AND name LIKE 'mcp-backup-%'`, applicationID).Scan(&backupCountAfter); err != nil {
		t.Fatalf("count backups after conflict: %v", err)
	}
	if backupCountAfter != backupCountBefore {
		t.Fatalf("conflict created a backup: before=%d after=%d", backupCountBefore, backupCountAfter)
	}
}

func TestInternalSettingsUpdateIsAtomicAndCannotBypassInstructionPatch(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	applicationID, versionID := seedInternalApplicationVersion(t, pool)
	executor := newPostgresInternalApplicationExecutor(pool)

	result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(91), internalUpdateVersion, map[string]any{
		"application_id":  applicationID.String(),
		"version_id":      versionID.String(),
		"welcome_message": "Ready.",
		"notes":           "Changed through internal MCP.",
		"pipeline_settings": map[string]any{
			"nodes": []any{map[string]any{"id": "one"}},
		},
		"variables": []any{map[string]any{"name": "new", "value": "value"}},
		"tags":      []any{map[string]any{"name": "new-tag", "data": map[string]any{"color": "blue"}}},
	})
	if err != nil {
		t.Fatalf("update settings: %v", err)
	}
	if result.status != 201 {
		t.Fatalf("update status = %d, body = %s", result.status, result.body)
	}
	var response map[string]any
	if err := json.Unmarshal(result.body, &response); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	settings := response["pipeline_settings"].(map[string]any)
	if settings["trigger"] != "manual" {
		t.Fatalf("pipeline trigger was lost: %v", settings)
	}
	if response["author_id"] != "00000000-0000-0000-0000-000000000091" || response["welcome_message"] != "Ready." {
		t.Fatalf("updated response = %v", response)
	}

	var backupCount int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM p_00000000000000000000000000000001.application_versions
		WHERE application_id = $1 AND name LIKE 'mcp-backup-%'`, applicationID).Scan(&backupCount); err != nil {
		t.Fatalf("count backups: %v", err)
	}
	rejected, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(91), internalUpdateVersion, map[string]any{
		"application_id": applicationID.String(),
		"version_id":     versionID.String(),
		"instructions":   "Bypass the hash guard.",
	})
	if err != nil {
		t.Fatalf("reject direct instructions: %v", err)
	}
	if rejected.status != 409 {
		t.Fatalf("direct instruction status = %d, body = %s", rejected.status, rejected.body)
	}
	var backupCountAfter int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM p_00000000000000000000000000000001.application_versions
		WHERE application_id = $1 AND name LIKE 'mcp-backup-%'`, applicationID).Scan(&backupCountAfter); err != nil {
		t.Fatalf("count backups after rejection: %v", err)
	}
	if backupCountAfter != backupCount {
		t.Fatalf("rejected instruction edit created a backup: before=%d after=%d", backupCount, backupCountAfter)
	}
}

func TestInternalGetApplicationResolvesDefaultThenBaseVersion(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	applicationID, baseVersionID := seedInternalApplicationVersion(t, pool)
	ctx := context.Background()
	var defaultVersionID objectids.ApplicationVersionID
	if err := pool.QueryRow(ctx, `
		INSERT INTO p_00000000000000000000000000000001.application_versions
			(id, application_id, name, status, author_id, agent_type, instructions, created_at)
		VALUES (gen_random_uuid(), $1, 'selected', 'draft', '00000000-0000-0000-0000-000000000007', 'react', 'Selected instructions.', now() AT TIME ZONE 'UTC')
		RETURNING id`, applicationID).Scan(&defaultVersionID); err != nil {
		t.Fatalf("seed selected version: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE p_00000000000000000000000000000001.applications
		SET meta = jsonb_build_object('default_version_id', ($2::uuid)::text)
		WHERE id = $1`, applicationID, defaultVersionID); err != nil {
		t.Fatalf("set default version: %v", err)
	}

	executor := newPostgresInternalApplicationExecutor(pool)
	result, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalGetApplication, map[string]any{
		"application_id": applicationID.String(),
	})
	if err != nil || result.status != 200 {
		t.Fatalf("get default application: status=%d error=%v body=%s", result.status, err, result.body)
	}
	var response map[string]any
	if err := json.Unmarshal(result.body, &response); err != nil {
		t.Fatalf("decode default application: %v", err)
	}
	details := response["version_details"].(map[string]any)
	if details["id"] != defaultVersionID.String() ||
		details["instructions_sha256"] != instructionsSHA256("Selected instructions.") {
		t.Fatalf("default version details = %v", details)
	}

	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.applications SET meta = '{}'::jsonb WHERE id = $1`, applicationID); err != nil {
		t.Fatalf("clear default version: %v", err)
	}
	result, err = executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalGetApplication, map[string]any{
		"application_id": applicationID.String(),
	})
	if err != nil || result.status != 200 {
		t.Fatalf("get base fallback: status=%d error=%v body=%s", result.status, err, result.body)
	}
	if err := json.Unmarshal(result.body, &response); err != nil {
		t.Fatalf("decode base fallback: %v", err)
	}
	details = response["version_details"].(map[string]any)
	if details["id"] != baseVersionID.String() {
		t.Fatalf("base fallback details = %v", details)
	}
}

func seedInternalApplicationVersion(t *testing.T, pool *pgxpool.Pool) (objectids.ApplicationID, objectids.ApplicationVersionID) {
	t.Helper()
	ctx := context.Background()
	const schema = "p_00000000000000000000000000000001"
	project := dbtest.DefaultProject
	var applicationID objectids.ApplicationID
	if err := pool.QueryRow(ctx, `
		INSERT INTO `+schema+`.applications (id, name, description, owner_id, meta, created_at, updated_at)
		VALUES (gen_random_uuid(), 'Internal builder fixture', 'fixture', $1, '{}'::jsonb, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, project).Scan(&applicationID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	var versionID objectids.ApplicationVersionID
	if err := pool.QueryRow(ctx, `
		INSERT INTO `+schema+`.application_versions
			(id, application_id, name, status, author_id, agent_type, instructions, pipeline_settings, created_at)
		VALUES (gen_random_uuid(), $1, 'base', 'draft', '00000000-0000-0000-0000-000000000007', 'pipeline', $2, '{"trigger":"manual"}'::jsonb, now() AT TIME ZONE 'UTC')
		RETURNING id`, applicationID, "First rule.\nSecond rule.").Scan(&versionID); err != nil {
		t.Fatalf("seed version: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO `+schema+`.application_variables (application_version_id, name, value, created_at)
		VALUES ($1, 'old', 'value', now() AT TIME ZONE 'UTC')`, versionID); err != nil {
		t.Fatalf("seed variable: %v", err)
	}
	var tagID objectids.ObjectID
	if err := pool.QueryRow(ctx, `INSERT INTO `+schema+`.tags (name, data) VALUES ('old-tag', '{}') RETURNING id`).Scan(&tagID); err != nil {
		t.Fatalf("seed tag: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO `+schema+`.application_version_tag_association (version_id, tag_id) VALUES ($1, $2)`, versionID, tagID); err != nil {
		t.Fatalf("seed tag mapping: %v", err)
	}
	var toolID objectids.ToolkitID
	if err := pool.QueryRow(ctx, `
		INSERT INTO `+schema+`.elitea_tools (id, name, type, owner_id, author_id, settings, created_at)
		VALUES (gen_random_uuid(), 'fixture-tool', 'openapi', $1, '00000000-0000-0000-0000-000000000007', '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`, project).Scan(&toolID); err != nil {
		t.Fatalf("seed toolkit: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO `+schema+`.entity_tool_mapping
			(entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at)
		VALUES ($1, $2, 'agent', $3, '["one"]'::jsonb, now() AT TIME ZONE 'UTC')`, versionID, applicationID, toolID); err != nil {
		t.Fatalf("seed tool mapping: %v", err)
	}
	var skillID objectids.SkillID
	var skillVersionID objectids.SkillVersionID
	if err := pool.QueryRow(ctx, `
		INSERT INTO `+schema+`.skills (id, name, description, owner_id, author_id, created_at)
		VALUES (gen_random_uuid(), 'fixture-skill', 'fixture', $1, '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC') RETURNING id`, project).Scan(&skillID); err != nil {
		t.Fatalf("seed skill: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO `+schema+`.skill_versions (id, skill_id, name, instructions, author_id, created_at)
		VALUES (gen_random_uuid(), $1, 'base', 'Use skill.', '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC') RETURNING id`, skillID).Scan(&skillVersionID); err != nil {
		t.Fatalf("seed skill version: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO `+schema+`.entity_skill_mapping
			(entity_version_id, entity_type, skill_id, skill_version_id, created_at)
		VALUES ($1, 'agent', $2, $3, now() AT TIME ZONE 'UTC')`, versionID, skillID, skillVersionID); err != nil {
		t.Fatalf("seed skill mapping: %v", err)
	}
	return applicationID, versionID
}

func newInternalApplicationsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}

func TestInternalVersionUpdateToolsAddToolkitsAndRefuseForeignOnes(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	ctx := context.Background()
	applicationID, versionID := seedInternalApplicationVersion(t, pool)
	executor := newPostgresInternalApplicationExecutor(pool)
	var seeded, added objectids.ToolkitID
	if err := pool.QueryRow(ctx, `SELECT tool_id FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id = $1`, versionID).Scan(&seeded); err != nil {
		t.Fatalf("read seeded link: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, name, type, owner_id, author_id, settings, created_at)
		VALUES (gen_random_uuid(), 'second-tool', 'openapi', $1, '00000000-0000-0000-0000-000000000007', '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`, dbtest.DefaultProject).Scan(&added); err != nil {
		t.Fatalf("seed second toolkit: %v", err)
	}
	backups := func() int {
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE application_id = $1 AND name LIKE 'mcp-backup-%'`, applicationID).Scan(&count); err != nil {
			t.Fatalf("count backups: %v", err)
		}
		return count
	}

	// A toolkit that is not in this project: refused, nothing written, no backup.
	refused, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(91), internalUpdateVersion, map[string]any{
		"application_id": applicationID.String(), "version_id": versionID.String(),
		"tools": []any{map[string]any{"toolkit_id": added.String()}, map[string]any{"toolkit_id": guidText(987654)}},
	})
	if err != nil || refused.status != 400 || !strings.Contains(string(refused.body), guidText(987654)) {
		t.Fatalf("foreign toolkit: status=%d err=%v body=%s", refused.status, err, refused.body)
	}
	var links int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id = $1`, versionID).Scan(&links); err != nil || links != 1 || backups() != 0 {
		t.Fatalf("refusal wrote something: links=%d backups=%d err=%v", links, backups(), err)
	}

	// tools alone is a valid update: it adds, keeps the toolkit already linked,
	// and keeps the old link's selection when the entry gives none.
	result, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(91), internalUpdateVersion, map[string]any{
		"application_id": applicationID.String(), "version_id": versionID.String(),
		"tools": []any{
			map[string]any{"toolkit_id": added.String(), "selected_tools": []any{"get", "list"}},
			map[string]any{"toolkit_id": seeded.String()},
		},
	})
	if err != nil || result.status != 201 {
		t.Fatalf("tools update: status=%d err=%v body=%s", result.status, err, result.body)
	}
	selections := map[objectids.ToolkitID]string{}
	rows, err := pool.Query(ctx, `SELECT tool_id, COALESCE(selected_tools::text, '') FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id = $1 AND entity_type = 'agent'`, versionID)
	if err != nil {
		t.Fatalf("read links: %v", err)
	}
	for rows.Next() {
		var id objectids.ToolkitID
		var selected string
		if err := rows.Scan(&id, &selected); err != nil {
			t.Fatalf("scan link: %v", err)
		}
		selections[id] = selected
	}
	rows.Close()
	if len(selections) != 2 || selections[seeded] != `["one"]` || selections[added] != `["get", "list"]` || backups() != 1 {
		t.Fatalf("links = %v backups = %d", selections, backups())
	}
}
