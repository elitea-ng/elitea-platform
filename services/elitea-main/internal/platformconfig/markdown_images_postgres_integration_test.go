package platformconfig_test

// Shared 0351 and the markdown image host list's audit (ADR-0058 E3.13,
// issue 2658) against a real PostgreSQL. The database is built from the
// bootstrap schema and every migration but 0351, set up as one of four
// installs, then upgraded by the real runner, as a deployment is:
//
//   - a fresh database (the untouched bootstrap seed account only) gets
//     mode allowlist with an empty host list;
//   - a database with a real user, one that already has a markdown_images
//     row, and one whose bootstrap account has signed in get no row, so
//     Main's default (open) applies.
//
// Then a save that switches the fresh install's list to open, or adds a
// host, writes one config.changed event marked markdown_images_widened (the
// mark platform.control_disabled is raised from), and a save that narrows
// writes one without it. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	markdownImagesDatabaseURLEnv = "ELITEA_TEST_DATABASE_URL"
	markdownImagesMigration      = "shared/0351_markdown_images_default.sql"
	markdownImagesBootstrap      = "../infra/db/migrations/001_initial.sql"
)

// corpusWithout is the migration corpus without the file under test.
type corpusWithout struct {
	fs.FS
	skip string
}

func (c corpusWithout) Open(name string) (fs.File, error) {
	if name == c.skip {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return c.FS.Open(name)
}

func (c corpusWithout) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(c.FS, name)
	if err != nil {
		return nil, err
	}
	kept := entries[:0:0]
	for _, entry := range entries {
		if name+"/"+entry.Name() != c.skip {
			kept = append(kept, entry)
		}
	}
	return kept, nil
}

var (
	preMarkdownImagesOnce     sync.Once
	preMarkdownImagesTemplate string
	preMarkdownImagesErr      error
)

// newPreMarkdownImagesPool is a database built from the bootstrap schema and
// every migration but 0351.
func newPreMarkdownImagesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(markdownImagesDatabaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the markdown image host list integration tests", markdownImagesDatabaseURLEnv)
	}
	preMarkdownImagesOnce.Do(func() {
		bootstrap, err := os.ReadFile(markdownImagesBootstrap)
		if err != nil {
			preMarkdownImagesErr = err
			return
		}
		ctx, cancel := dbtest.BuildContext(context.Background())
		defer cancel()
		adminPool, err := pgxpool.New(ctx, databaseURL)
		if err != nil {
			preMarkdownImagesErr = err
			return
		}
		defer adminPool.Close()
		preMarkdownImagesTemplate, preMarkdownImagesErr = dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{
			Files: corpusWithout{FS: platformmigrations.Files, skip: markdownImagesMigration},
			Seed:  string(bootstrap),
		})
	})
	if preMarkdownImagesErr != nil {
		t.Fatalf("build the pre-0351 template: %v", preMarkdownImagesErr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_markdown_images_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := dbtest.CreateFromTemplate(ctx, adminPool, preMarkdownImagesTemplate, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

// applyMarkdownImagesMigration applies 0351 through the ledgered runner, then
// executes the file once more, so every case also proves it idempotent.
func applyMarkdownImagesMigration(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply 0351: %v", err)
	}
	body, err := fs.ReadFile(platformmigrations.Files, markdownImagesMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("re-apply 0351: %v", err)
	}
}

// markdownImagesRows answers the stored rows of the section, key=value.
func markdownImagesRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT key || '=' || value::text FROM centry.platform_config WHERE section = 'markdown_images' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMarkdownImagesDefaultIsWrittenOnAFreshInstallOnly(t *testing.T) {
	cases := []struct {
		name  string
		setup string
		want  []string
	}{
		{"fresh database", ``, []string{`hosts=[]`, `mode="allowlist"`}},
		{"a real user", `INSERT INTO auth_core__user (email, name) VALUES ('person@example.com', 'Person')`, nil},
		{"an existing row", `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('markdown_images', 'mode', '"open"'::jsonb, now() AT TIME ZONE 'UTC')`,
			[]string{`mode="open"`}},
		{"the bootstrap account signed in", `UPDATE auth_core__user SET last_login = now() AT TIME ZONE 'UTC' WHERE id = 1`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := newPreMarkdownImagesPool(t)
			ctx := context.Background()
			var accounts int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth_core__user`).Scan(&accounts); err != nil || accounts != 1 {
				t.Fatalf("the bootstrap schema seeds %d accounts (%v); this test assumes the one seed account", accounts, err)
			}
			if tc.setup != "" {
				if _, err := pool.Exec(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			applyMarkdownImagesMigration(t, pool)
			if got := markdownImagesRows(t, pool); !slices.Equal(got, tc.want) {
				t.Fatalf("rows = %q, want %q", got, tc.want)
			}
			// What Main applies: allowlist with no host whether or not the
			// migration wrote the rows (issue 3938: a deployment that never
			// saved the section is allowlist too). Only a saved open opens.
			settings, err := platformconfig.LoadMarkdownImageSettings(ctx, pool)
			if err != nil {
				t.Fatal(err)
			}
			wantMode := platformconfig.MarkdownImagesAllowlist
			if tc.name == "an existing row" {
				wantMode = platformconfig.MarkdownImagesOpen
			}
			if settings.Mode != wantMode || len(settings.Hosts) != 0 {
				t.Fatalf("settings = %+v, want mode %s and no host", settings, wantMode)
			}
			// The seeded values pass the write check.
			for _, row := range storedSaveBodies(t, pool) {
				if reason := platformconfig.ValidateMarkdownImageValues(row); reason != "" {
					t.Fatalf("a seeded row fails the write check: %s", reason)
				}
			}
		})
	}
}

// storedSaveBodies answers each stored row of the section as a one-key save
// body.
func storedSaveBodies(t *testing.T, pool *pgxpool.Pool) []map[string]any {
	t.Helper()
	values, err := platformconfig.Load(context.Background(), pool, platformconfig.SectionMarkdownImages)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]map[string]any, 0, len(values))
	for key, value := range values {
		out = append(out, map[string]any{key: value})
	}
	return out
}

// saveMarkdownImages writes keys of the section and its config.changed event
// in one transaction, as the admin Configuration save does.
func saveMarkdownImages(t *testing.T, pool *pgxpool.Pool, values map[string]any) {
	t.Helper()
	ctx := context.Background()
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
		return signalconfig.RecordMarkdownImagesConfigChangeTx(ctx, tx, prior, saved, "user:7")
	}); err != nil {
		t.Fatalf("save %v: %v", values, err)
	}
}

func markdownImagesAuditReasons(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT array_to_string(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'reasons')), ',')
FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.config.changed'
  AND event->'data'->>'action' = $1
ORDER BY seq`, signalconfig.ActionMarkdownImagesConfigChanged)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// On a fresh install, adding a host or switching the list to open is
// audited and marked as a detection-weakening change; removing a host is
// audited without the mark.
func TestMarkdownImagesWideningIsAuditedAndMarked(t *testing.T) {
	pool := newPreMarkdownImagesPool(t)
	applyMarkdownImagesMigration(t, pool)
	saveMarkdownImages(t, pool, map[string]any{"hosts": []string{"images.example.com"}})
	saveMarkdownImages(t, pool, map[string]any{"hosts": []string{}})
	saveMarkdownImages(t, pool, map[string]any{"mode": "open"})
	want := []string{
		"key:hosts,mode:allowlist,control_disabled:markdown_images_widened",
		"key:hosts,mode:allowlist",
		"key:mode,mode:open,control_disabled:markdown_images_widened",
	}
	if got := markdownImagesAuditReasons(t, pool); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
