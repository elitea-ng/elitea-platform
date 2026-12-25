package repos

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestCurrentToolkitsRepositoryPostgresParity(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentToolkitProjects(t, pool)

	repository, err := NewCurrentToolkitsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	projectOne, err := repository.Get(ctx, g7Project(1), g7Toolkit(1))
	if err != nil {
		t.Fatalf("get project-one toolkit: %v", err)
	}
	projectTwo, err := repository.Get(ctx, g7Project(2), g7Toolkit(1))
	if err != nil {
		t.Fatalf("get project-two toolkit: %v", err)
	}
	if projectOne.Name == nil || *projectOne.Name != "project-one" || projectOne.Type != "confluence" ||
		projectOne.Description == nil || *projectOne.Description != "Project one source" ||
		projectOne.AuthorID != objectids.UserIDFromTestNumber(11) || projectOne.SharedOwnerID == nil || *projectOne.SharedOwnerID != g7Project(71) ||
		projectOne.SharedID == nil || *projectOne.SharedID != g7Toolkit(81) || projectOne.CreatedAt.IsZero() ||
		projectOne.UpdatedAt == nil {
		t.Fatalf("project-one toolkit=%#v", projectOne)
	}
	if projectTwo.Name == nil || *projectTwo.Name != "project-two" || projectTwo.Type != "jira" ||
		projectTwo.Description != nil || projectTwo.AuthorID != objectids.UserIDFromTestNumber(12) || projectTwo.SharedOwnerID != nil ||
		projectTwo.SharedID != nil || projectTwo.CreatedAt.IsZero() || projectTwo.UpdatedAt != nil {
		t.Fatalf("project-two toolkit=%#v", projectTwo)
	}

	wantSettings := map[string]any{
		"large_id": json.Number("9007199254740993"),
		"nested":   map[string]any{"enabled": true},
	}
	if !reflect.DeepEqual(projectTwo.Settings, wantSettings) {
		t.Fatalf("project-two settings=%#v", projectTwo.Settings)
	}
	if !reflect.DeepEqual(projectOne.Meta, map[string]any{"source": "current"}) ||
		!reflect.DeepEqual(projectTwo.Meta, map[string]any{"source": "current"}) {
		t.Fatalf("metadata project_one=%#v project_two=%#v", projectOne.Meta, projectTwo.Meta)
	}

	if _, err := repository.Get(ctx, g7Project(2), g7Toolkit(999)); !errors.Is(err, ErrCurrentToolkitNotFound) {
		t.Fatalf("missing toolkit error=%v", err)
	}

	// The social folder feature is optional. Its absence keeps project RBAC as
	// the authority. Once the complete projection exists, a no_access override
	// hides the toolkit only from the named actor.
	if toolkit, err := repository.GetMCPVisible(ctx, g7Project(1), objectids.UserIDFromTestNumber(11), g7Toolkit(1)); err != nil || toolkit.ID != g7Toolkit(1) {
		t.Fatalf("MCP read without social projection toolkit=%#v error=%v", toolkit, err)
	}
	if _, err := pool.Exec(ctx, `
CREATE TABLE p_00000000000000000000000000000001.entity_folders (
    id INTEGER PRIMARY KEY,
    entity_type VARCHAR(32) NOT NULL
);
CREATE TABLE p_00000000000000000000000000000001.social_folder_items (
    id INTEGER PRIMARY KEY,
    folder_id INTEGER NOT NULL,
    entity VARCHAR(32) NOT NULL,
    entity_id UUID NOT NULL
);
CREATE TABLE p_00000000000000000000000000000001.folder_access_overrides (
    id INTEGER PRIMARY KEY,
    folder_id INTEGER NOT NULL,
    user_id UUID NOT NULL,
    access_level VARCHAR(16) NOT NULL
);
INSERT INTO p_00000000000000000000000000000001.entity_folders (id, entity_type) VALUES (3, 'toolkit');
INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id)
VALUES (5, 3, 'toolkit', '00000000-0000-0000-0000-000000000001');
INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level)
VALUES (7, 3, '00000000-0000-0000-0000-000000000011', 'no_access');`); err != nil {
		t.Fatalf("prepare folder access projection: %v", err)
	}
	if _, err := repository.GetMCPVisible(ctx, g7Project(1), objectids.UserIDFromTestNumber(11), g7Toolkit(1)); !errors.Is(err, ErrCurrentToolkitNotFound) {
		t.Fatalf("restricted MCP toolkit error=%v", err)
	}
	if toolkit, err := repository.GetMCPVisible(ctx, g7Project(1), objectids.UserIDFromTestNumber(12), g7Toolkit(1)); err != nil || toolkit.ID != g7Toolkit(1) {
		t.Fatalf("unrestricted MCP toolkit=%#v error=%v", toolkit, err)
	}
}

func prepareCurrentToolkitProjects(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dbtest.On(pool).CreateProject(t, g7Project(2), "project 2")
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.elitea_tools (
    id, owner_id, created_at, updated_at, type, name, description, settings, author_id,
    shared_owner_id, shared_id, meta
) VALUES (
    $1, $2, '2026-07-22 08:00:00', '2026-07-22 09:00:00', 'confluence', 'project-one',
    'Project one source', '{"large_id":9007199254740992}'::jsonb, '00000000-0000-0000-0000-000000000011', $3, $4,
    '{"source":"current"}'::jsonb
)`, g7Toolkit(1), g7Project(1), g7Project(71), g7Toolkit(81)); err != nil {
		t.Fatalf("prepare current toolkit projects: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000002.elitea_tools (
    id, owner_id, type, name, description, settings, author_id, shared_owner_id, shared_id, meta, created_at
) VALUES (
    $1, $2, 'jira', 'project-two', NULL,
    '{"large_id":9007199254740993,"nested":{"enabled":true}}'::jsonb,
    '00000000-0000-0000-0000-000000000012', NULL, NULL, '{"source":"current"}'::jsonb, now() AT TIME ZONE 'UTC')`,
		g7Toolkit(1), g7Project(2)); err != nil {
		t.Fatalf("prepare current toolkit projects: %v", err)
	}
}
