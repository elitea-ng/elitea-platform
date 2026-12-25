package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"sync"
	"testing"
	"time"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentConfigurationLifecycleEffectsPostgresParity(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentConfigurationLifecycleEffectsPostgres(t, pool)
	repository := mustCurrentConfigurationLifecycleEffectsPostgresRepository(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	updated, err := repository.SetCurrentConfigurationLifecycleStatus(ctx, configurationapp.CurrentConfigurationLifecycleStatusTarget{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ConfigurationID: objectids.ConfigurationIDFromTestNumber(11),
		ConfigurationUUID: "11111111-1111-4111-8111-111111111111",
		StatusOK:          false,
	})
	if err != nil || !updated {
		t.Fatalf("set exact status updated=%t error=%v", updated, err)
	}
	updated, err = repository.SetCurrentConfigurationLifecycleStatus(ctx, configurationapp.CurrentConfigurationLifecycleStatusTarget{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ConfigurationID: objectids.ConfigurationIDFromTestNumber(11),
		ConfigurationUUID: "22222222-2222-4222-8222-222222222222",
		StatusOK:          true,
	})
	if err != nil || updated {
		t.Fatalf("stale status updated=%t error=%v", updated, err)
	}
	var statusOK bool
	var label string
	if err := pool.QueryRow(ctx, `SELECT status_ok, label FROM p_00000000000000000000000000000001.configuration WHERE id = 11`).Scan(&statusOK, &label); err != nil {
		t.Fatal(err)
	}
	if statusOK || label != "preserved-label" {
		t.Fatalf("status_ok=%t label=%q", statusOK, label)
	}

	toolkits, err := repository.ListCurrentConfigurationRenameToolkits(
		ctx,
		g7Project(1),
		configurationapp.CurrentConfigurationRenameScanLimits{MaxRows: 3, MaxSettingsBytes: 1024, MaxTotalBytes: 2048},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(toolkits) != 2 || toolkits[0].ToolkitID != objectids.ToolkitIDFromTestNumber(2) || toolkits[1].ToolkitID != objectids.ToolkitIDFromTestNumber(5) {
		t.Fatalf("toolkits=%#v", toolkits)
	}

	projectIDs, err := repository.ListActiveCurrentProjectIDs(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(projectIDs) != 2 || projectIDs[0] != objectids.ProjectIDFromTestNumber(1) || projectIDs[1] != objectids.ProjectIDFromTestNumber(4) {
		t.Fatalf("active projects=%v", projectIDs)
	}

	replaced, err := repository.ReplaceCurrentDeletedLLMApplicationReferences(
		ctx,
		configurationapp.CurrentDeletedLLMReferenceReplacement{
			ProjectID: objectids.ProjectIDFromTestNumber(1), DeletedModelName: "old-model", DefaultModelName: "default-model",
			DefaultModelProjectID: objectids.ProjectIDFromTestNumber(4), MaxRows: 10,
		},
	)
	if err != nil || replaced != 2 {
		t.Fatalf("replaced=%d error=%v", replaced, err)
	}
	rows, err := pool.Query(ctx, `SELECT id, llm_settings FROM p_00000000000000000000000000000001.application_versions ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	wantNames := []string{"default-model", "default-model", "old-model-extra"}
	index := 0
	for rows.Next() {
		var id objectids.ApplicationVersionID
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatal(err)
		}
		var settings map[string]any
		if err := json.Unmarshal(raw, &settings); err != nil {
			t.Fatal(err)
		}
		if index >= len(wantNames) || settings["model_name"] != wantNames[index] || settings["temperature"] != float64(index+1) {
			t.Fatalf("id=%s settings=%v", id, settings)
		}
		if index < 2 && settings["model_project_id"] != g7Project(4).String() {
			t.Fatalf("id=%s model_project_id=%v", id, settings["model_project_id"])
		}
		index++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if index != 3 {
		t.Fatalf("application version rows=%d", index)
	}
}

func TestCurrentConfigurationLifecycleEffectsPostgresOverflowMakesNoPartialUpdate(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentConfigurationLifecycleEffectsPostgres(t, pool)
	repository := mustCurrentConfigurationLifecycleEffectsPostgresRepository(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := repository.ListCurrentConfigurationRenameToolkits(
		ctx,
		g7Project(1),
		configurationapp.CurrentConfigurationRenameScanLimits{MaxRows: 3, MaxSettingsBytes: 8, MaxTotalBytes: 2048},
	)
	if !errors.Is(err, configurationapp.ErrCurrentConfigurationLifecycleInternalLimit) {
		t.Fatalf("oversized toolkit error=%v", err)
	}

	replaced, err := repository.ReplaceCurrentDeletedLLMApplicationReferences(
		ctx,
		configurationapp.CurrentDeletedLLMReferenceReplacement{
			ProjectID: objectids.ProjectIDFromTestNumber(1), DeletedModelName: "old-model", DefaultModelName: "default-model",
			DefaultModelProjectID: objectids.ProjectIDFromTestNumber(4), MaxRows: 1,
		},
	)
	if !errors.Is(err, configurationapp.ErrCurrentConfigurationLifecycleInternalLimit) || replaced != 0 {
		t.Fatalf("overflow replaced=%d error=%v", replaced, err)
	}
	var unchanged int
	if err := pool.QueryRow(ctx, `
SELECT count(*)
FROM p_00000000000000000000000000000001.application_versions
WHERE llm_settings ->> 'model_name' = 'old-model'
  AND llm_settings ->> 'model_project_id' = $1`, g7Project(1).String()).Scan(&unchanged); err != nil {
		t.Fatal(err)
	}
	if unchanged != 2 {
		t.Fatalf("overflow changed rows; unchanged=%d", unchanged)
	}
}

func TestCurrentConfigurationLifecycleEffectsPostgresCASConcurrency(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentConfigurationLifecycleEffectsPostgres(t, pool)
	repository := mustCurrentConfigurationLifecycleEffectsPostgresRepository(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	toolkit, found, err := repository.GetCurrentConfigurationRenameToolkit(ctx, g7Project(1), g7Toolkit(2))
	if err != nil || !found {
		t.Fatalf("get toolkit found=%t error=%v", found, err)
	}

	start := make(chan struct{})
	results := make(chan bool, 2)
	errorsSeen := make(chan error, 2)
	settings := []json.RawMessage{
		json.RawMessage(`{"winner":"one"}`),
		json.RawMessage(`{"winner":"two"}`),
	}
	var workers sync.WaitGroup
	for index := range settings {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			updated, err := repository.CompareAndSwapCurrentConfigurationRenameToolkit(
				ctx,
				configurationapp.CurrentConfigurationRenameToolkitUpdate{
					ProjectID: objectids.ProjectIDFromTestNumber(1), ToolkitID: objectids.ToolkitIDFromTestNumber(2), ExpectedVersion: toolkit.Version,
					Settings: settings[index],
				},
			)
			results <- updated
			errorsSeen <- err
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	close(errorsSeen)
	for err := range errorsSeen {
		if err != nil {
			t.Fatal(err)
		}
	}
	winners := 0
	for updated := range results {
		if updated {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("CAS winners=%d", winners)
	}

	current, found, err := repository.GetCurrentConfigurationRenameToolkit(ctx, g7Project(1), g7Toolkit(2))
	if err != nil || !found {
		t.Fatalf("get winning toolkit found=%t error=%v", found, err)
	}
	var winningSettings map[string]string
	if err := json.Unmarshal(current.Settings, &winningSettings); err != nil {
		t.Fatal(err)
	}
	if winningSettings["winner"] != "one" && winningSettings["winner"] != "two" {
		t.Fatalf("winning settings=%v", winningSettings)
	}
}

func mustCurrentConfigurationLifecycleEffectsPostgresRepository(
	t *testing.T,
	pool *pgxpool.Pool,
) *CurrentConfigurationLifecycleEffectsRepository {
	t.Helper()
	repository, err := NewCurrentConfigurationLifecycleEffectsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	return repository
}

func prepareCurrentConfigurationLifecycleEffectsPostgres(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db := dbtest.On(pool)
	for _, number := range []uint64{2, 3, 4} {
		db.CreateProject(t, g7Project(number), fmt.Sprintf("project-%d", number))
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
UPDATE centry.project SET create_success = false WHERE id = '%[2]s';
UPDATE centry.project SET suspended = true WHERE id = '%[3]s';
INSERT INTO p_00000000000000000000000000000001.configuration (
    id, uuid, project_id, label, elitea_title, type, section, data, meta,
    shared, status_ok, source, created_at) VALUES (
    11, '11111111-1111-4111-8111-111111111111', '%[1]s', 'preserved-label',
    'configuration-one', 'openai', 'credentials', '{}', '{}', false, true, 'user', now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, owner_id, settings, author_id, meta, created_at) VALUES
    ('%[4]s', 'jira', 'later-id', '%[1]s', '{"configuration":{"elitea_title":"before","private":true}}', '00000000-0000-0000-0000-000000000001', '{}', now() AT TIME ZONE 'UTC'),
    ('%[5]s', 'github', 'earlier-id', '%[1]s', '{"configuration":{"elitea_title":"before","private":true}}', '00000000-0000-0000-0000-000000000001', '{}', now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('%[6]s', 'one', '%[1]s', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('%[7]s', 'two', '%[1]s', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000001.application_versions (
    id, application_id, name, status, author_id, llm_settings,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES
    ('%[8]s', '%[6]s', 'v1', 'active', '00000000-0000-0000-0000-000000000001', '{"model_name":"old-model","model_project_id":"%[1]s","temperature":1}', '[]', '', 'agent', '{}', '{}', now() AT TIME ZONE 'UTC'),
    ('%[9]s', '%[6]s', 'v2', 'draft', '00000000-0000-0000-0000-000000000001', '{"model_name":"old-model","model_project_id":"%[1]s","temperature":2}', '[]', '', 'agent', '{}', '{}', now() AT TIME ZONE 'UTC'),
    ('%[10]s', '%[7]s', 'v1', 'active', '00000000-0000-0000-0000-000000000001', '{"model_name":"old-model-extra","model_project_id":"%[1]s","temperature":3}', '[]', '', 'agent', '{}', '{}', now() AT TIME ZONE 'UTC');
`,
		g7Project(1), g7Project(2), g7Project(3), g7Toolkit(5), g7Toolkit(2), g7App(1), g7App(2), g7Version(1), g7Version(2), g7Version(3))); err != nil {
		t.Fatalf("prepare configuration lifecycle effects PostgreSQL: %v", err)
	}
}
