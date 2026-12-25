package securitysignal_test

// The markdown image host list's weakening (ADR-0058 E3.13, issue 2658)
// against a real migrated PostgreSQL, through the real writer: switching the
// list to open, or adding a host in allowlist mode, gives one config.changed
// event and exactly one platform.control_disabled with the label
// change:markdown_images_widened in the write's transaction; narrowing gives
// the event and no signal. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// saveMarkdownImagesSection writes keys of the markdown_images section and
// its config.changed event in one transaction, as the admin Configuration
// save does (read the prior values, store, record).
func saveMarkdownImagesSection(t *testing.T, pool *pgxpool.Pool, values map[string]any) {
	t.Helper()
	ctx := t.Context()
	raw, _ := json.Marshal(values)
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if reason := platformconfig.ValidateMarkdownImageValues(saved); reason != "" {
		t.Fatalf("the save is refused: %s", reason)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		prior, err := platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
			return tx.Query(ctx, sql, args...)
		}, platformconfig.SectionMarkdownImages)
		if err != nil {
			return err
		}
		for key, value := range saved {
			encoded, _ := json.Marshal(value)
			if _, err := tx.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), 'operator')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
				platformconfig.SectionMarkdownImages, key, string(encoded)); err != nil {
				return err
			}
		}
		return signalconfig.RecordMarkdownImagesConfigChangeTx(ctx, tx, prior, saved, "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007")
	}); err != nil {
		t.Fatalf("save %v: %v", values, err)
	}
}

func TestMarkdownImagesWideningRaisesControlDisabled(t *testing.T) {
	const action = signalconfig.ActionMarkdownImagesConfigChanged
	pool := securitysignal.LedgerPoolForTest(t)
	securitysignal.InstallAuditSignalsForTest(t, nil)
	// The fresh-install state (shared 0351), whatever the template holds.
	if _, err := pool.Exec(t.Context(), `
DELETE FROM centry.platform_config WHERE section = 'markdown_images';
INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES
    ('markdown_images', 'mode', '"allowlist"'::jsonb, now() AT TIME ZONE 'UTC'),
    ('markdown_images', 'hosts', '[]'::jsonb, now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	widened := securitysignal.ChangeMarkdownImagesWidened

	saveMarkdownImagesSection(t, pool, map[string]any{"hosts": []string{"images.example.com"}})
	n := expectStep(t, pool, "add a host", action, 0, []string{widened})
	saveMarkdownImagesSection(t, pool, map[string]any{"hosts": []string{}})
	n = expectStep(t, pool, "remove the host", action, n, []string{widened})
	saveMarkdownImagesSection(t, pool, map[string]any{"mode": "open"})
	n = expectStep(t, pool, "switch to open", action, n, []string{widened, widened})
	saveMarkdownImagesSection(t, pool, map[string]any{"mode": "allowlist"})
	expectStep(t, pool, "switch back on", action, n, []string{widened, widened})

	if !slices.ContainsFunc(securitysignal.WeakeningKinds(), func(k securitysignal.WeakeningKind) bool { return k.Kind == widened }) {
		t.Fatal("markdown_images_widened is not in the catalog")
	}
}
