// Command templateconv builds the catalog of a converted (GUID) database for
// the PostgreSQL tests. It is the fresh install of the upgrade program, in
// place, on the empty database named by DATABASE_URL:
//
//  1. the legacy-era schema, every migration and the conversion in place, as
//     internal/freshdb does them (the fresh mode of elitea-migrate upgrade);
//  2. between the two, the one project and the one account that the legacy-era
//     schema creates get the GUIDs that the tests expect
//     (objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(1)),
//     before anything reads them;
//  3. after them, the seed account and the seed roles get their number as a test GUID.
//
// It is a command of its own, not a package, because the conversion needs
// internal/guidswitch, which needs internal/infra/db/repos: a test helper that
// imported it could not be used by the tests of repos or of any package that
// guidswitch imports. The dbtest package builds this command and runs it once
// for each fingerprint of the conversion, then keeps the result as a template
// database. Nothing here runs in production.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshdb"
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "templateconv:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer pool.Close()
	quiet := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	err = freshdb.Build(ctx, pool, quiet, func(ctx context.Context, pool *pgxpool.Pool) error {
		if _, err := pool.Exec(ctx, `UPDATE centry.project SET uuid = $1 WHERE id = 1`, objectids.ProjectIDFromTestNumber(1)); err != nil {
			return fmt.Errorf("give the default project its test GUID: %w", err)
		}
		// The converter keeps one map for every kind, so two objects must not have
		// one GUID while it runs. The seed account and the seed roles get a prefix
		// of their own here and lose it after the conversion.
		for table, prefix := range seedPrefixes {
			if _, err := pool.Exec(ctx, `UPDATE `+table+` SET uuid = ($1 || '-0000-0000-0000-' || lpad(id::text, 12, '0'))::uuid`, prefix); err != nil {
				return fmt.Errorf("give the seed rows of %s their GUIDs: %w", table, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return numberSeeds(ctx, pool)
}

// seedPrefixes are the first eight digits that mark the GUIDs of the seed rows
// of a table while the converter runs.
var seedPrefixes = map[string]string{
	"public.auth_core__user":         "0000000a",
	"public.auth_core__role":         "0000000b",
	"public.auth_core__project_role": "0000000c",
}

// numberSeeds gives the seed rows of the converted database their test GUIDs
// (role 1 is GUID 1), so a test can name one by a constant. Every column that
// holds one of them changes in one transaction with the triggers off, so the two
// ends of a foreign key change together.
func numberSeeds(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `
DO $$
DECLARE
    c record;
BEGIN
    SET LOCAL session_replication_role = replica;
    FOR c IN
        SELECT a.attrelid::regclass AS tab, a.attname AS col
          FROM pg_attribute AS a
          JOIN pg_class AS r ON r.oid = a.attrelid AND r.relkind = 'r'
          JOIN pg_namespace AS n ON n.oid = r.relnamespace
         WHERE a.atttypid = 'uuid'::regtype AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
           AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
    LOOP
        EXECUTE format($q$UPDATE %1$s SET %2$I = ('00000000' || substr(%2$I::text, 9))::uuid
 WHERE %2$I::text ~ '^0000000[abc]-0000-0000-0000-'$q$, c.tab, c.col);
    END LOOP;
END
$$`); err != nil {
		return fmt.Errorf("number the seed rows: %w", err)
	}
	return nil
}
