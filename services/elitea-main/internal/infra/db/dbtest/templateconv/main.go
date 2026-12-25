// Command templateconv builds the catalog of a converted (GUID) database for
// the PostgreSQL tests. It is the fresh install of the upgrade program, in
// place, on the empty database named by DATABASE_URL:
//
//  1. the legacy-era schema, every migration and the conversion in place, as
//     internal/freshdb does them (the fresh mode of elitea-migrate upgrade);
//  2. between the two, the one project and the one account that the legacy-era
//     schema creates get the GUIDs that the tests expect
//     (objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(1)),
//     before anything reads them.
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

	return freshdb.Build(ctx, pool, quiet, func(ctx context.Context, pool *pgxpool.Pool) error {
		if _, err := pool.Exec(ctx, `UPDATE centry.project SET uuid = $1 WHERE id = 1`, objectids.ProjectIDFromTestNumber(1)); err != nil {
			return fmt.Errorf("give the default project its test GUID: %w", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE public.auth_core__user SET uuid = $1 WHERE id = 1`, objectids.UserIDFromTestNumber(1)); err != nil {
			return fmt.Errorf("give the seed account its test GUID: %w", err)
		}
		// The seed roles keep their number as a test GUID (role 1 is GUID 1),
		// so a test can name one by a constant.
		for _, table := range []string{"public.auth_core__role", "public.auth_core__project_role"} {
			if _, err := pool.Exec(ctx, `UPDATE `+table+` SET uuid = ('00000000-0000-0000-0000-' || lpad(id::text, 12, '0'))::uuid`); err != nil {
				return fmt.Errorf("give the seed roles of %s their test GUIDs: %w", table, err)
			}
		}
		return nil
	})
}
