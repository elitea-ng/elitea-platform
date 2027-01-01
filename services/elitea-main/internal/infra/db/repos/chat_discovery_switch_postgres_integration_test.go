package repos

import (
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
)

// A project's Auto-discovery switch over the real tenant table (ADR-0080):
// no row is on, off creates one row, on writes the same row back, a write is a
// configuration mutation with one lifecycle event and its actor, and an
// unknown project is refused.
func TestPostgresChatDiscoverySwitch(t *testing.T) {
	db := newMigratedPostgresIntegrationDatabase(t)
	pool := db.Pool
	ctx := context.Background()
	other := db.CreateProject(t, g7Project(2), "other")
	if _, err := pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS centry.secrets_key (id TEXT PRIMARY KEY, data BYTEA, key_id TEXT);
CREATE TABLE IF NOT EXISTS centry.secrets_data (id TEXT PRIMARY KEY, data BYTEA);`); err != nil {
		t.Fatal(err)
	}
	repo, err := NewChatDiscoverySwitchRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	actor := objectids.UserIDFromTestNumber(77)

	// Absent means on, and writing "on" over nothing creates nothing.
	if on, err := repo.ProjectEnabled(ctx, g7Project(1)); err != nil || !on {
		t.Fatalf("no row = %v, %v; want on", on, err)
	}
	if err := repo.SetProjectEnabled(ctx, g7Project(1), actor, true); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.configuration WHERE type = 'chat_discovery'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("on over nothing created %d rows (%v)", rows, err)
	}
	// No acting user, no write.
	if err := repo.SetProjectEnabled(ctx, g7Project(1), objectids.UserID{}, false); err == nil {
		t.Fatal("a write without an actor was accepted")
	}

	// Concurrent first writes of "off" create exactly one row.
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		go func() { errs <- repo.SetProjectEnabled(ctx, g7Project(1), actor, false) }()
	}
	for i := 0; i < 6; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var title, rowUUID, section string
	if err := pool.QueryRow(ctx, `SELECT count(*) OVER (), elitea_title, id::text, section FROM p_00000000000000000000000000000001.configuration
WHERE type = 'chat_discovery'`).Scan(&rows, &title, &rowUUID, &section); err != nil || rows != 1 {
		t.Fatalf("rows = %d, %v; want one", rows, err)
	}
	if !strings.HasPrefix(title, "chat_discovery_") || len(title) != len("chat_discovery_")+12 || section != "project_settings" {
		t.Fatalf("title %q, section %q", title, section)
	}
	if on, err := repo.ProjectEnabled(ctx, g7Project(1)); err != nil || on {
		t.Fatalf("after off = %v, %v; want off", on, err)
	}
	// Another project is untouched.
	if on, err := repo.ProjectEnabled(ctx, other); err != nil || !on {
		t.Fatalf("another project = %v, %v; want on", on, err)
	}

	// On writes the same row back; every write has one event by the actor.
	if err := repo.SetProjectEnabled(ctx, g7Project(1), actor, true); err != nil {
		t.Fatal(err)
	}
	if on, err := repo.ProjectEnabled(ctx, g7Project(1)); err != nil || !on {
		t.Fatalf("after on = %v, %v; want on", on, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.configuration WHERE type = 'chat_discovery'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows after on = %d (%v), want the same one", rows, err)
	}
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.configuration_lifecycle_outbox
WHERE resource_project_id = '00000000-0000-0000-0000-000000000001' AND configuration_uuid = $1::uuid AND actor_id = $2`,
		rowUUID, actor).Scan(&events); err != nil || events != 7 {
		t.Fatalf("events = %d (%v); want a create, five rewrites and the switch back on", events, err)
	}

	// A row whose data does not carry the key is on; one that is not an object
	// is an error, never a silent on.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.configuration SET data = '{}'::jsonb WHERE type = 'chat_discovery'`); err != nil {
		t.Fatal(err)
	}
	if on, err := repo.ProjectEnabled(ctx, g7Project(1)); err != nil || !on {
		t.Fatalf("a row with no key = %v, %v; want on", on, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.configuration SET data = '"off"'::jsonb WHERE type = 'chat_discovery'`); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ProjectEnabled(ctx, g7Project(1)); err == nil {
		t.Fatal("a row that is not an object read as on")
	}

	// A project with no tenant schema.
	if _, err := repo.ProjectEnabled(ctx, g7Project(999)); err != chatdiscoveryapp.ErrProjectNotFound {
		t.Fatalf("unknown project read = %v, want ErrProjectNotFound", err)
	}
	if err := repo.SetProjectEnabled(ctx, g7Project(999), actor, false); err != chatdiscoveryapp.ErrProjectNotFound {
		t.Fatalf("unknown project write = %v, want ErrProjectNotFound", err)
	}
}
