package toolkits

// A forked Inventory toolkit starts with automatic refresh off (issue 4213,
// review round 1): nobody confirmed it for the copy. Requires
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
)

func TestAForkedInventoryToolkitStartsWithAutoRefreshOff(t *testing.T) {
	pool := newToolkitsIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	repo := &pgRepo{pool: pool}
	source := objectids.ToolkitIDFromTestNumber(41).String()
	created, err := repo.CreateToolkit(ctx, testProject, map[string]any{
		"name": "kg", "type": "inventory", "_author_id": "00000000-0000-0000-0000-000000000007",
		"settings": map[string]any{"sources": []any{source}, "source_configs": map[string]any{
			source: map[string]any{"auto_refresh": true, "branch": "dev", "min_interval_minutes": 30}}},
	})
	if err != nil {
		t.Fatalf("CreateToolkit: %v", err)
	}
	forked, err := repo.ForkToolkit(ctx, testProject, map[string]any{"source_id": created["id"]})
	if err != nil {
		t.Fatalf("ForkToolkit: %v", err)
	}
	var raw string
	if err := pool.QueryRow(ctx, `SELECT settings::text FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1`, forked.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatal(err)
	}
	if got := refreshapp.ParseSettings(settings); len(got) != 0 {
		t.Fatalf("the fork follows its branch: %+v", got)
	}
	configs, _ := settings["source_configs"].(map[string]any)
	entry, _ := configs[source].(map[string]any)
	if entry["branch"] != "dev" || entry["min_interval_minutes"] == nil {
		t.Fatalf("the fork lost the rest of the scope: %v", entry)
	}
	// The original is untouched.
	if err := pool.QueryRow(ctx, `SELECT settings::text FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1`, created["id"]).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &settings); err != nil || len(refreshapp.ParseSettings(settings)) != 1 {
		t.Fatalf("the original lost its switch: %v %v", raw, err)
	}
}
