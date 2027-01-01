package toolkits

// The Auto-discovery switch of an MCP toolkit does not travel (ADR-0080): a
// fork, or a toolkit made with the meta of another one, starts off. Requires
// ELITEA_TEST_DATABASE_URL.

import (
	"encoding/json"
	"testing"
)

func TestACopyOfAnMCPToolkitStartsWithAutoDiscoveryOff(t *testing.T) {
	pool := newToolkitsIntegrationPool(t)
	repo := &pgRepo{pool: pool}
	stored := func(id any) map[string]any {
		t.Helper()
		var raw string
		if err := pool.QueryRow(t.Context(), `SELECT meta::text FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(raw), &meta); err != nil {
			t.Fatal(err)
		}
		return meta
	}
	created, err := repo.CreateToolkit(t.Context(), testProject, map[string]any{
		"name": "notes", "type": "mcp", "_author_id": "00000000-0000-0000-0000-000000000007", "settings": map[string]any{},
		"meta": map[string]any{"note": "x", "discovery_off": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if meta := stored(created["id"]); created["discovery_off"] != true || meta["note"] != "x" || len(meta) != 1 {
		t.Fatalf("a created toolkit carries the switch: %v, shown %v", meta, created["discovery_off"])
	}
	for value, want := range map[string]any{"false": nil, "true": true} {
		if _, err := pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.elitea_tools SET meta = meta || jsonb_build_object('discovery_off', $2::boolean) WHERE id = $1`, created["id"], value == "true"); err != nil {
			t.Fatal(err)
		}
		fork, err := repo.ForkToolkit(t.Context(), testProject, map[string]any{"source_id": created["id"]})
		if err != nil {
			t.Fatal(err)
		}
		if meta := stored(fork.ID); meta["discovery_off"] != want || meta["note"] != "x" {
			t.Errorf("fork of a toolkit with %s: %v, want %v", value, meta, want)
		}
	}
}
