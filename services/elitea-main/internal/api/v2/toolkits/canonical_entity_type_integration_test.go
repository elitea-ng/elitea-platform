package toolkits

// #3349: a pipeline's toolkit node refused to start with "not attached to this
// pipeline" while the editor listed the toolkit. The relation route stored the
// caller's `entity_type: "pipeline"`, the editor's read takes every mapping
// row, and the run's projection reads only `agent` rows. These tests attach
// and start through the same two pieces a run uses: the projection a run
// resolves the version from (ResolveCurrentApplicationVersionDetails) and the
// start check of a pipeline (pipelinelimits.CheckStart).
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// toolkitNodePipeline is a pipeline whose one node calls create_file on the
// fixture's toolkit by name, as the reporter's WriteFile node does.
const toolkitNodePipeline = "entry_point: WriteFile\nnodes:\n" +
	"  - id: WriteFile\n    type: toolkit\n    toolkit_name: selected-tools-fixture\n" +
	"    tool: create_file\n    transition: END\n"

// makePipeline turns the fixture's version into a pipeline with the toolkit
// node above.
func (f *relationFixture) makePipeline(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE p_1.application_versions SET agent_type = 'pipeline', instructions = $2 WHERE id = $1`,
		f.versionID, toolkitNodePipeline); err != nil {
		t.Fatalf("make the fixture a pipeline: %v", err)
	}
}

// runToolNames resolves the version as a run does and answers the names a
// direct tool node may bind to (the stored tools' names, as
// agentexecution.attachedToolkitNames collects them).
func (f *relationFixture) runToolNames(t *testing.T) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(ctx, tx, tenant.Project{ID: 1}); err != nil {
		t.Fatal(err)
	}
	row, err := sqlcgen.New(tx).ResolveCurrentApplicationVersionDetails(ctx, sqlcgen.ResolveCurrentApplicationVersionDetailsParams{
		ApplicationVersionID: int32(f.versionID), ApplicationID: int32(f.applicationID),
	})
	if err != nil {
		t.Fatalf("resolve the version as a run does: %v", err)
	}
	var details struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(row.ApplicationVersionDetailsJson), &details); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tool := range details.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func (f *relationFixture) requireStarts(t *testing.T) {
	t.Helper()
	names := f.runToolNames(t)
	if err := pipelinelimits.CheckStart(toolkitNodePipeline, names); err != nil {
		var refusal *apierr.APIError
		if errors.As(err, &refusal) {
			t.Fatalf("the pipeline refused to start: %s %s (run tools %v)", refusal.Code, refusal.Message, names)
		}
		t.Fatalf("the pipeline refused to start: %v (run tools %v)", err, names)
	}
}

func (f *relationFixture) storedEntityTypes(t *testing.T) []string {
	t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT entity_type FROM p_1.entity_tool_mapping WHERE entity_version_id = $1 AND tool_id = $2 ORDER BY id`,
		f.versionID, f.toolkitID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	types := []string{}
	for rows.Next() {
		var entityType string
		if err := rows.Scan(&entityType); err != nil {
			t.Fatal(err)
		}
		types = append(types, entityType)
	}
	return types
}

func TestRelationAttachStoresTheCanonicalEntityTypeAndThePipelineStarts(t *testing.T) {
	for _, sent := range []string{`"pipeline"`, `"application"`, `"agent"`, `"anything"`} {
		t.Run(sent, func(t *testing.T) {
			f := newRelationFixture(t)
			f.makePipeline(t)
			body := `{"entity_version_id": ` + strconv.FormatInt(f.versionID, 10) +
				`, "entity_id": ` + strconv.FormatInt(f.applicationID, 10) +
				`, "entity_type": ` + sent + `, "has_relation": true}`
			if recorder := f.patchRelation(t, body); recorder.Code != http.StatusCreated {
				t.Fatalf("attach = %d %s, want 201", recorder.Code, recorder.Body)
			}
			if got := f.storedEntityTypes(t); len(got) != 1 || got[0] != "agent" {
				t.Fatalf("stored entity types = %v, want one agent row", got)
			}
			f.requireStarts(t)
		})
	}
}

// Rows stored before the fix: a `pipeline` row from the relation route and an
// `application` row from the import or the fork. The run does not see them
// until tenant migration 0361 rewrites them; then it does, and running the
// migration a second time changes nothing.
func TestMigration0361LetsExistingNonCanonicalAttachmentsRun(t *testing.T) {
	for _, stored := range []string{"pipeline", "application"} {
		t.Run(stored, func(t *testing.T) {
			f := newRelationFixture(t)
			f.makePipeline(t)
			f.insertMapping(t, stored)
			if names := f.runToolNames(t); len(names) != 0 {
				t.Fatalf("before the migration the run already sees %v; the fixture does not reproduce #3349", names)
			}
			var refusal *apierr.APIError
			if err := pipelinelimits.CheckStart(toolkitNodePipeline, f.runToolNames(t)); !errors.As(err, &refusal) ||
				refusal.Code != pipelinelimits.CodeToolkitNotAttached {
				t.Fatalf("before the migration CheckStart = %v, want %s", err, pipelinelimits.CodeToolkitNotAttached)
			}

			f.applyMigration0361(t)
			f.applyMigration0361(t)
			if got := f.storedEntityTypes(t); len(got) != 1 || got[0] != "agent" {
				t.Fatalf("stored entity types after the migration = %v, want one agent row", got)
			}
			f.requireStarts(t)
		})
	}
}

// A pair that already has an `agent` row keeps that row; the duplicates of
// other types would collide with _entity_tool_unique and are removed.
func TestMigration0361KeepsTheAgentRowOfAPair(t *testing.T) {
	f := newRelationFixture(t)
	f.insertMapping(t, "application")
	f.insertMapping(t, "agent")
	f.insertMapping(t, "pipeline")
	f.applyMigration0361(t)
	if got := f.storedEntityTypes(t); len(got) != 1 || got[0] != "agent" {
		t.Fatalf("stored entity types = %v, want the one agent row", got)
	}
}

func (f *relationFixture) insertMapping(t *testing.T, entityType string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO p_1.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at)
		VALUES ($1, $2, $3, $4, '[]'::jsonb, now() AT TIME ZONE 'UTC')`,
		f.versionID, f.applicationID, entityType, f.toolkitID); err != nil {
		t.Fatalf("insert a %s mapping row: %v", entityType, err)
	}
}

func (f *relationFixture) applyMigration0361(t *testing.T) {
	t.Helper()
	raw, err := platformmigrations.Files.ReadFile("tenant/0361_canonical_tool_mapping_entity_type.sql")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL search_path TO p_1`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(raw)); err != nil {
		t.Fatalf("apply 0361: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
