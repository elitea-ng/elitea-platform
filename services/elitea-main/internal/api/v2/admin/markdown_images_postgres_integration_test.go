package admin_test

// The markdown image host list's save through the Configuration page
// (ADR-0058 E3.13, issue 2658): the values are checked, stored, and each save
// is one config.changed event in the same transaction; a save that switches
// the list to open or adds a host carries control_disabled:
// markdown_images_widened. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func markdownImagesEvents(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT (event->'data'->>'principal_ref') || ' ' ||
       array_to_string(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'reasons')), ',')
FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.config.changed'
  AND event->'data'->>'action' = 'config.markdown_images.changed'
ORDER BY seq`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMarkdownImagesSaveIsCheckedStoredAndAudited(t *testing.T) {
	pool := newConfigPool(t)
	applySecurityAuditOutbox(t, context.Background(), pool)
	principal := auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), Email: "operator@example.com"}
	router := configRouter(admin.NewHandler(pool,
		admin.WithPermissionResolver(grantingResolver(adminaccess.PlatformConfigView, adminaccess.PlatformConfigManage))), &principal)
	const target = "/admin/plugin_config_values/administration/markdown_images"
	save := func(values map[string]any) int {
		t.Helper()
		return configDo(t, router, http.MethodPut, target, map[string]any{"values": values}).Code
	}

	// A bad entry is refused and nothing is stored or audited.
	if code := save(map[string]any{"mode": "allowlist", "hosts": []any{"https://images.example.com"}}); code != http.StatusBadRequest {
		t.Fatalf("a host with a scheme: status %d, want 400", code)
	}
	if code := save(map[string]any{"mode": "closed"}); code != http.StatusBadRequest {
		t.Fatalf("an unknown mode: status %d, want 400", code)
	}
	if events := markdownImagesEvents(t, pool); len(events) != 0 {
		t.Fatalf("a refused save wrote events %q", events)
	}

	// The first save of a host widens: a section never saved is allowlist
	// with no host (issue 3938), so a listed host is new coverage.
	if code := save(map[string]any{"mode": "allowlist", "hosts": []any{"images.example.com"}}); code != http.StatusOK {
		t.Fatalf("switch on: status %d", code)
	}
	if raw, ok := storedValueSQL(t, pool, platformconfig.SectionMarkdownImages, platformconfig.KeyMarkdownImagesHosts); !ok || raw != `["images.example.com"]` {
		t.Fatalf("stored hosts = %s, %v", raw, ok)
	}
	// Adding a host widens; removing one narrows; switching off widens.
	if code := save(map[string]any{"hosts": []any{"images.example.com", "*.cdn.example.com"}}); code != http.StatusOK {
		t.Fatalf("add a host: status %d", code)
	}
	if code := save(map[string]any{"hosts": []any{"*.cdn.example.com"}}); code != http.StatusOK {
		t.Fatalf("remove a host: status %d", code)
	}
	if code := save(map[string]any{"mode": "open"}); code != http.StatusOK {
		t.Fatalf("switch off: status %d", code)
	}
	want := []string{
		"user:00000000-0000-0000-0000-000000000007 key:hosts,key:mode,mode:allowlist,control_disabled:markdown_images_widened",
		"user:00000000-0000-0000-0000-000000000007 key:hosts,mode:allowlist,control_disabled:markdown_images_widened",
		"user:00000000-0000-0000-0000-000000000007 key:hosts,mode:allowlist",
		"user:00000000-0000-0000-0000-000000000007 key:mode,mode:open,control_disabled:markdown_images_widened",
	}
	got := markdownImagesEvents(t, pool)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The events never hold a host.
	var all string
	if err := pool.QueryRow(context.Background(), `
SELECT string_agg(event::text, ' ') FROM elitea_runtime.security_audit_outbox
WHERE event->'data'->>'action' = 'config.markdown_images.changed'`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(all, "example.com") {
		t.Errorf("an event names a host: %s", all)
	}
}
