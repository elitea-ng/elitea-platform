package repos

import (
	"context"
	"testing"

	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// "Anything to find" over the real tenant tables: an empty project has
// nothing, a system application changes nothing, and an agent is something.
func TestPostgresChatDiscoveryFindable(t *testing.T) {
	db := newMigratedPostgresIntegrationDatabase(t)
	pool := db.Pool
	ctx := context.Background()
	repo, err := NewChatDiscoverySwitchRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	project := db.CreateProject(t, g7Project(2), "findable")
	insert := func(name, meta string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000002.applications (id, name, owner_id, meta, created_at, updated_at)
VALUES (gen_random_uuid(), $1, '00000000-0000-0000-0000-000000000002', $2::jsonb, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`, name, meta); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := repo.ProjectHasFindable(ctx, project, chatdiscovery.ModeGoverned); err != nil || found {
		t.Fatalf("empty project = %v, %v; want nothing", found, err)
	}
	insert("hidden", `{"system": "yes"}`)
	if found, err := repo.ProjectHasFindable(ctx, project, chatdiscovery.ModeGoverned); err != nil || found {
		t.Fatalf("a system application = %v, %v; want nothing", found, err)
	}
	insert("agent", `{}`)
	if found, err := repo.ProjectHasFindable(ctx, project, chatdiscovery.ModeGoverned); err != nil || found {
		t.Fatalf("an agent without a version = %v, %v; want nothing", found, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000002.application_versions (id, application_id, name, status, author_id, llm_settings, instructions, agent_type, meta, created_at)
SELECT gen_random_uuid(), id, 'base', 'draft', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, '', 'agent', '{}'::jsonb, now() AT TIME ZONE 'UTC'
FROM p_00000000000000000000000000000002.applications`); err != nil {
		t.Fatal(err)
	}
	if found, err := repo.ProjectHasFindable(ctx, project, chatdiscovery.ModeGoverned); err != nil || !found {
		t.Fatalf("an agent = %v, %v; want something", found, err)
	}
	if _, err := repo.ProjectHasFindable(ctx, g7Project(998), chatdiscovery.ModeGoverned); err != chatdiscoveryapp.ErrProjectNotFound {
		t.Fatalf("unknown project = %v, want ErrProjectNotFound", err)
	}
}
