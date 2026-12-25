package repos

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	indexmetaapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentIndexMetaScheduleRepositoryPostgresTenantParity(
	t *testing.T,
) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db := dbtest.On(pool)
	db.CreateProject(t, g7Project(2), "project 2")
	one := db.SeedToolkit(t, g7Project(1), dbtest.ToolkitSeed{ID: g7Toolkit(19), Name: "Project one source", AuthorID: objectids.UserIDFromTestNumber(1)})
	two := db.SeedToolkit(t, g7Project(2), dbtest.ToolkitSeed{ID: g7Toolkit(19), Name: "Project two source", AuthorID: objectids.UserIDFromTestNumber(1)})
	for schema, update := range map[string]struct {
		id   objectids.ToolkitID
		meta string
	}{
		g7Schema(1): {one, `{
       "indexes_meta":{
         "Docs":{"schedules":{"00000000-0000-0000-0000-000000000011":{"enabled":true},"00000000-0000-0000-0000-000000000012":{"enabled":false}}},
         "Other":{"schedules":{"00000000-0000-0000-0000-000000000011":{"enabled":true}}}
       },
       "unrelated":{"preserve":true}
     }`},
		g7Schema(2): {two, `{"indexes_meta":{"Docs":{"schedules":{"00000000-0000-0000-0000-000000000012":{"enabled":true}}}}}`},
	} {
		if _, err := pool.Exec(ctx, `UPDATE `+pgx.Identifier{schema}.Sanitize()+`.elitea_tools SET meta = $2::jsonb WHERE id = $1`, update.id, update.meta); err != nil {
			t.Fatal(err)
		}
	}

	repository, err := NewCurrentIndexMetaScheduleRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.DeleteCurrentIndexSchedule(
		ctx,
		g7Project(1),
		g7Toolkit(19),
		"Docs",
	); err != nil {
		t.Fatal(err)
	}

	projectOne := loadCurrentIndexScheduleMeta(t, ctx, pool, g7Schema(1), g7Toolkit(19))
	projectTwo := loadCurrentIndexScheduleMeta(t, ctx, pool, g7Schema(2), g7Toolkit(19))
	projectOneIndexes := projectOne["indexes_meta"].(map[string]any)
	projectTwoIndexes := projectTwo["indexes_meta"].(map[string]any)
	if _, present := projectOneIndexes["Docs"]; present ||
		projectOneIndexes["Other"] == nil ||
		projectOne["unrelated"] == nil {
		t.Fatalf("project-one metadata=%+v", projectOne)
	}
	if projectTwoIndexes["Docs"] == nil {
		t.Fatalf("cross-project metadata changed=%+v", projectTwo)
	}

	// The current cleanup is idempotent when the schedule entry is absent.
	if err := repository.DeleteCurrentIndexSchedule(
		ctx,
		g7Project(1),
		g7Toolkit(19),
		"Docs",
	); err != nil {
		t.Fatalf("absent schedule cleanup error=%v", err)
	}
	if err := repository.DeleteCurrentIndexSchedule(
		ctx,
		g7Project(1),
		g7Toolkit(999),
		"Docs",
	); !errors.Is(err, indexmetaapp.ErrCurrentIndexScheduleToolkitMissing) {
		t.Fatalf("missing toolkit error=%v", err)
	}
}

func loadCurrentIndexScheduleMeta(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	schema string,
	toolkitID objectids.ToolkitID,
) map[string]any {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(
		ctx,
		`SELECT meta FROM `+schema+`.elitea_tools WHERE id = $1`,
		toolkitID,
	).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil {
		t.Fatal(err)
	}
	return metadata
}
