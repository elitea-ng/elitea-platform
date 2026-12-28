package repos

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestCurrentToolkitTypesRepositoryPostgresParity(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentToolkitTypesProjects(t, pool)

	repository, err := NewCurrentToolkitTypesRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	tests := []struct {
		name              string
		projectID         objectids.ProjectID
		filterMCP         bool
		filterApplication bool
		want              []string
	}{
		{
			name:      "default excludes MCP and application",
			projectID: g7Project(1),
			want:      []string{"github"},
		},
		{
			name:      "MCP filter remains independent",
			projectID: g7Project(1),
			filterMCP: true,
			want:      []string{"mcp", "mcp_flag"},
		},
		{
			name:              "application filter remains independent",
			projectID:         g7Project(1),
			filterApplication: true,
			want:              []string{"app_flag", "application"},
		},
		{
			name:              "both filters require both classifications",
			projectID:         g7Project(1),
			filterMCP:         true,
			filterApplication: true,
			want:              []string{"application", "both_flag", "mcp"},
		},
		{
			name:      "tenant project remains isolated",
			projectID: g7Project(2),
			want:      []string{"private_type"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rows, err := repository.ListCurrentToolkitTypes(
				ctx,
				test.projectID,
				test.filterMCP,
				test.filterApplication,
			)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rows, test.want) {
				t.Fatalf("rows=%v want=%v", rows, test.want)
			}
		})
	}
}

func prepareCurrentToolkitTypesProjects(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dbtest.On(pool).CreateProject(t, g7Project(2), "project 2")
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, owner_id, name, type, settings, author_id, meta, created_at)
SELECT gen_random_uuid(), $1, 't-' || gen_random_uuid()::text, v.type, '{}'::jsonb, '00000000-0000-0000-0000-000000000001', v.meta::jsonb, now() AT TIME ZONE 'UTC'
FROM (VALUES
    ('github', '{}'), ('mcp', '{}'), ('mcp_flag', '{"mcp":true}'), ('application', '{}'),
    ('app_flag', '{"application":true}'), ('both_flag', '{"mcp":true,"application":true}'),
    ('mcp', '{"application":true}'), ('application', '{"mcp":true}')) AS v(type, meta)`,
		g7Project(1)); err != nil {
		t.Fatalf("prepare current toolkit types projects: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000002.elitea_tools (id, owner_id, name, type, settings, author_id, meta, created_at)
VALUES (gen_random_uuid(), $1, 'private', 'private_type', '{}'::jsonb, '00000000-0000-0000-0000-000000000002', '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
		g7Project(2)); err != nil {
		t.Fatalf("prepare current toolkit types projects: %v", err)
	}
}
