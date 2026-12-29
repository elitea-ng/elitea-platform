package eliteacore_test

import (
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ADR-0073: "Keep ready" of a toolkit link (entity_tool_mapping.keep_ready) and of
// a built-in module (meta.keep_ready_modules of the version) are carried by a
// backup and a restore, in the order of the links, and a link that was off stays
// off. The column is also in the registry of the backup (projectbackup.TenantTables),
// whose test refuses a column nobody has decided on.
func TestRoundTripKeepsKeepReadyOfToolkitsAndModulesInOrder(t *testing.T) {
	h := newHostileHarness(t)
	ctx := context.Background()
	seedFrozenRoundTripAgent(t, h.pool, true)
	versionID := seedSkillRoundTripVersion(t, ctx, h.pool, seedKeepReadyAgent(t, h), "kept", "30 seconds")
	roundTripExec(t, h.pool, `UPDATE `+schemaOf(1)+`.application_versions SET meta = '{"keep_ready_modules": ["planner"]}'::jsonb WHERE id = $1`, versionID)
	// Three links, in this order: on, off, on. The names are not in alphabetical order.
	for index, link := range []struct {
		name string
		kept bool
	}{{"zeta toolkit", true}, {"alpha toolkit", false}, {"mid toolkit", true}} {
		var toolID objectids.ToolkitID
		if err := h.pool.QueryRow(ctx, `INSERT INTO `+schemaOf(1)+`.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
			VALUES ($1, 'github', '{"url": "https://example.invalid"}'::jsonb, '00000000-0000-0000-0000-000000000001', $2, 'kept', '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`,
			link.name, importLinkPrincipal).Scan(&toolID); err != nil {
			t.Fatalf("seed toolkit %d: %v", index, err)
		}
		roundTripExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
			SELECT $1, application_id, 'agent', $2, '[]'::jsonb, $3, now() AT TIME ZONE 'UTC' FROM `+schemaOf(1)+`.application_versions WHERE id = $1`,
			versionID, toolID, link.kept)
	}
	defs := h.backupDefinitions(t)
	if state, err := h.restore(t, defs); err != nil || state != "succeeded" {
		t.Fatalf("restore: %s %v", state, err)
	}
	links := `SELECT string_agg(t.name || '=' || m.keep_ready::text, ',' ORDER BY m.id)
		FROM %s.entity_tool_mapping m JOIN %s.elitea_tools t ON t.id = m.tool_id
		JOIN %s.application_versions v ON v.id = m.entity_version_id WHERE v.name = 'kept'`
	source, target := backupRowsOf(t, h, 1, links), backupRowsOf(t, h, 2, links)
	if want := "zeta toolkit=true,alpha toolkit=false,mid toolkit=true"; source != want || target != want {
		t.Fatalf("the links: source %q, restored %q, want %q", source, target, want)
	}
	modules := `SELECT COALESCE(v.meta->>'keep_ready_modules', '') FROM %s.application_versions v WHERE v.name = 'kept'`
	if got := backupRowsOf(t, h, 2, modules); !strings.Contains(got, "planner") {
		t.Fatalf("the restored version lost its modules kept ready: %q", got)
	}
}

func seedKeepReadyAgent(t *testing.T, h *hostileHarness) objectids.ApplicationID {
	t.Helper()
	var id objectids.ApplicationID
	if err := h.pool.QueryRow(context.Background(), `INSERT INTO `+schemaOf(1)+`.applications (name, description, owner_id, created_at, updated_at)
		VALUES ('keep ready agent', 'seeded', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
