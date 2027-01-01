package admin_test

// The installation's Auto-discovery setting through the Configuration page
// (ADR-0080): the values are checked and stored, and the reader the start of a
// chat uses sees them. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestChatDiscoverySaveIsCheckedStoredAndRead(t *testing.T) {
	pool := newConfigPool(t)
	principal := auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), Email: "operator@example.com"}
	router := configRouter(admin.NewHandler(pool,
		admin.WithPermissionResolver(grantingResolver(adminaccess.PlatformConfigView, adminaccess.PlatformConfigManage))), &principal)
	const target = "/console/plugin_config_values/console/chat_discovery"
	save := func(values map[string]any) int {
		t.Helper()
		return configDo(t, router, http.MethodPut, target, map[string]any{"values": values}).Code
	}

	// A section never saved is today's behaviour.
	got, err := platformconfig.LoadChatDiscoverySettings(context.Background(), pool)
	if err != nil || got.Forbidden || got.Mode != chatdiscovery.ModeLegacy {
		t.Fatalf("defaults = %+v, %v; want allowed and legacy", got, err)
	}

	// A value outside the vocabulary is refused and nothing is stored.
	if code := save(map[string]any{"mode": "everything"}); code != http.StatusBadRequest {
		t.Fatalf("an unknown mode: status %d, want 400", code)
	}
	if code := save(map[string]any{"chat": "maybe"}); code != http.StatusBadRequest {
		t.Fatalf("an unknown chat value: status %d, want 400", code)
	}
	for _, launches := range []any{0, 13, 2.5, "3"} {
		if code := save(map[string]any{"launches_per_turn": launches}); code != http.StatusBadRequest {
			t.Fatalf("launches_per_turn %v: status %d, want 400", launches, code)
		}
	}
	if _, ok := storedValueSQL(t, pool, platformconfig.SectionChatDiscovery, platformconfig.KeyChatDiscoveryMode); ok {
		t.Fatal("a refused save stored a value")
	}

	if code := save(map[string]any{"chat": "forbidden", "mode": "governed", "launches_per_turn": 5}); code != http.StatusOK {
		t.Fatalf("save: status %d", code)
	}
	got, err = platformconfig.LoadChatDiscoverySettings(context.Background(), pool)
	if err != nil || !got.Forbidden || got.Mode != chatdiscovery.ModeGoverned || got.Limits.LaunchesPerTurn != 5 || got.Limits.SearchesPerTurn != 4 {
		t.Fatalf("saved = %+v, %v; want forbidden and governed", got, err)
	}
}
