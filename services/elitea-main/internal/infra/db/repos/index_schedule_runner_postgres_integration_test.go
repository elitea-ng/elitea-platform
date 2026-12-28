package repos

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	indexscheduleapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexschedule"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentIndexScheduleCatalogPostgresKeysetAndDeleteWins(t *testing.T) {
	db := newMigratedPostgresIntegrationDatabase(t)
	pool := db.Pool
	prepareCurrentIndexSchedulePatchProjects(t, db)
	prepareCurrentIndexScheduleRunnerFixtures(t, db)

	catalog, err := NewCurrentIndexScheduleCatalog(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	firstProjects, err := catalog.ListProjectPage(ctx, objectids.ProjectIDFromTestNumber(0), 1)
	if err != nil || len(firstProjects) != 1 || firstProjects[0] != objectids.ProjectIDFromTestNumber(1) {
		t.Fatalf("first project page=%v error=%v", firstProjects, err)
	}
	secondProjects, err := catalog.ListProjectPage(ctx, firstProjects[0], 1)
	if err != nil || len(secondProjects) != 1 || secondProjects[0] != objectids.ProjectIDFromTestNumber(2) {
		t.Fatalf("second project page=%v error=%v", secondProjects, err)
	}
	lastProjects, err := catalog.ListProjectPage(ctx, secondProjects[0], 1)
	if err != nil || len(lastProjects) != 0 {
		t.Fatalf("last project page=%v error=%v", lastProjects, err)
	}

	firstToolkits, err := catalog.ListToolkitSchedulePage(ctx, g7Project(1), objectids.ToolkitIDFromTestNumber(0), 1)
	if err != nil || len(firstToolkits) != 1 || firstToolkits[0].ToolkitID != g7Toolkit(1) ||
		len(firstToolkits[0].Candidates) != 2 {
		t.Fatalf("first toolkit page=%+v error=%v", firstToolkits, err)
	}
	secondToolkits, err := catalog.ListToolkitSchedulePage(ctx, g7Project(1), objectids.ToolkitIDFromTestNumber(1), 1)
	if err != nil || len(secondToolkits) != 1 || secondToolkits[0].ToolkitID != g7Toolkit(3) ||
		len(secondToolkits[0].Candidates) != 1 {
		t.Fatalf("second toolkit page=%+v error=%v", secondToolkits, err)
	}
	projectTwo, err := catalog.ListToolkitSchedulePage(ctx, g7Project(2), objectids.ToolkitIDFromTestNumber(0), 2)
	if err != nil || len(projectTwo) != 1 ||
		projectTwo[0].Candidates[0].ProjectID != g7Project(2) {
		t.Fatalf("project-two page=%+v error=%v", projectTwo, err)
	}

	candidate := firstToolkits[0].Candidates[0]
	markedAt := time.Date(2026, 7, 28, 3, 0, 0, 123456000, time.UTC)
	updated, err := catalog.MarkLastRun(ctx, candidate, markedAt)
	if err != nil || !updated {
		t.Fatalf("MarkLastRun() updated=%v error=%v", updated, err)
	}
	stored := readRunnerSchedule(t, pool, "p_00000000000000000000000000000001", g7Toolkit(1), candidate.IndexMetaID, "-1")
	if stored.LastRun != "2026-07-28T03:00:00.123456+00:00" {
		t.Fatalf("last_run=%q", stored.LastRun)
	}
	rawStored := readRunnerScheduleObject(
		t,
		pool,
		"p_00000000000000000000000000000001",
		g7Toolkit(1),
		candidate.IndexMetaID,
		"-1",
	)
	if rawStored["future_schedule_field"] != "preserve-me" {
		t.Fatalf("unknown schedule field was dropped: %#v", rawStored)
	}

	// Reusing the stale candidate must not overwrite the first committed mark.
	updated, err = catalog.MarkLastRun(ctx, candidate, markedAt.Add(time.Minute))
	if err != nil || updated {
		t.Fatalf("stale MarkLastRun() updated=%v error=%v", updated, err)
	}

	edited := secondToolkits[0].Candidates[0]
	if _, err := pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.elitea_tools
SET meta = jsonb_set(
    meta,
    '{indexes_meta,wiki,schedules,-1,cron}',
    '"15 5 * * *"'::jsonb
)
WHERE id = $1`, g7Toolkit(3)); err != nil {
		t.Fatalf("edit live schedule: %v", err)
	}
	updated, err = catalog.MarkLastRun(ctx, edited, markedAt)
	if err != nil || updated {
		t.Fatalf("edited MarkLastRun() updated=%v error=%v", updated, err)
	}
	liveEdited := readRunnerSchedule(t, pool, "p_00000000000000000000000000000001", g7Toolkit(3), "wiki", "-1")
	if liveEdited.Cron != "15 5 * * *" {
		t.Fatalf("last_run CAS overwrote a live edit: %+v", liveEdited)
	}

	deleteRunnerSchedule(t, pool, "p_00000000000000000000000000000001", g7Toolkit(1), candidate.IndexMetaID, "00000000-0000-0000-0000-000000000012")
	refreshed := firstToolkits[0].Candidates[1]
	updated, err = catalog.MarkLastRun(ctx, refreshed, markedAt)
	if err != nil || updated {
		t.Fatalf("deleted MarkLastRun() updated=%v error=%v", updated, err)
	}
}

func prepareCurrentIndexScheduleRunnerFixtures(
	t *testing.T,
	db *dbtest.Database,
) {
	t.Helper()
	pool := db.Pool
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db.SeedToolkit(t, g7Project(1), dbtest.ToolkitSeed{ID: g7Toolkit(2), Name: "without-indexes", AuthorID: objectids.UserIDFromTestNumber(11)})
	db.SeedToolkit(t, g7Project(1), dbtest.ToolkitSeed{ID: g7Toolkit(3), Name: "scheduled", AuthorID: objectids.UserIDFromTestNumber(11)})
	meta3 := `{
      "indexes_meta": {
        "wiki": {
          "schedules": {
            "-1": {
              "cron":"0 5 * * *","enabled":true,"credentials":null,
              "created_by":"00000000-0000-0000-0000-000000000011","timezone":"UTC",
              "last_run":"2026-07-27T05:00:00+00:00"
            }
          }
        }
      }
    }`
	if _, err := pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.elitea_tools
SET settings = '{"pgvector_configuration":{"private":false}}'::jsonb,
    meta = '{
      "indexes_meta": {
        "docs": {
          "schedules": {
            "-1": {
              "cron":"0 3 * * *","enabled":true,"credentials":null,
              "created_by":"00000000-0000-0000-0000-000000000011","timezone":"UTC",
              "last_run":"2026-07-27T03:00:00+00:00",
              "future_schedule_field":"preserve-me"
            },
            "00000000-0000-0000-0000-000000000012": {
              "cron":"0 4 * * *","enabled":false,"credentials":null,
              "created_by":"00000000-0000-0000-0000-000000000012","timezone":"UTC",
              "last_run":"2026-07-27T04:00:00+00:00"
            }
          }
        }
      }
    }'::jsonb
WHERE id = '00000000-0000-0000-0000-000000000001';

UPDATE p_00000000000000000000000000000002.elitea_tools
SET settings = '{"pgvector_configuration":{"private":true}}'::jsonb,
    meta = '{
      "indexes_meta": {
        "private-docs": {
          "schedules": {
            "00000000-0000-0000-0000-000000000012": {
              "cron":"0 6 * * *","enabled":true,
              "credentials":{"private":true,"elitea_title":"personal"},
              "created_by":"00000000-0000-0000-0000-000000000012","timezone":"UTC",
              "last_run":"2026-07-27T06:00:00+00:00"
            }
          }
        }
      }
    }'::jsonb
WHERE id = '00000000-0000-0000-0000-000000000001';`); err != nil {
		t.Fatalf("prepare schedule runner fixtures: %v", err)
	}
	if _, err := pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.elitea_tools
SET type = 'confluence', meta = $1::jsonb
WHERE id = $2`, meta3, g7Toolkit(3)); err != nil {
		t.Fatalf("prepare scheduled toolkit: %v", err)
	}
}

func readRunnerSchedule(
	t *testing.T,
	pool *pgxpool.Pool,
	schema string,
	toolkitID objectids.ToolkitID,
	indexMetaID, userID string,
) indexscheduleapp.Schedule {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var raw []byte
	query := "SELECT meta FROM " + schema + ".elitea_tools WHERE id = $1"
	if err := pool.QueryRow(ctx, query, toolkitID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	meta, err := decodeCurrentScheduleObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	indexes, _ := scheduleObjectValue(meta["indexes_meta"])
	index, _ := scheduleObjectValue(indexes[indexMetaID])
	schedules, _ := scheduleObjectValue(index["schedules"])
	schedule, err := decodeCurrentStoredSchedule(schedules[userID])
	if err != nil {
		t.Fatal(err)
	}
	return schedule
}

func readRunnerScheduleObject(
	t *testing.T,
	pool *pgxpool.Pool,
	schema string,
	toolkitID objectids.ToolkitID,
	indexMetaID, userID string,
) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var raw []byte
	query := "SELECT meta #> ARRAY['indexes_meta', $2, 'schedules', $3] FROM " +
		schema + ".elitea_tools WHERE id = $1"
	if err := pool.QueryRow(
		ctx,
		query,
		toolkitID,
		indexMetaID,
		userID,
	).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	value, err := decodeCurrentScheduleObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func deleteRunnerSchedule(
	t *testing.T,
	pool *pgxpool.Pool,
	schema string,
	toolkitID objectids.ToolkitID,
	indexMetaID, userID string,
) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	query := `
UPDATE ` + schema + `.elitea_tools
SET meta = jsonb_set(
    meta,
    ARRAY['indexes_meta', $2::text, 'schedules'],
    (meta #> ARRAY['indexes_meta', $2::text, 'schedules']) - $3::text
)
WHERE id = $1`
	if _, err := pool.Exec(ctx, query, toolkitID, indexMetaID, userID); err != nil {
		t.Fatal(err)
	}
}
