package freshdb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// DetectMode reads what kind of database the main DSN points to (A3). It is the one
// function that elitea-migrate upgrade and the development bootstrap of the server
// both ask:
//   - the database does not exist (3D000), or refuses connections (55000, the
//     guard of the window: ALLOW_CONNECTIONS false): ModeMissing. Both are the
//     middle of a run, and only the run record can explain them;
//   - the finished marker of the switch is there: ModeConverted;
//   - the fresh-install marker (guidswitch.MarkFreshInstall, written before the first
//     migration of a fresh start) and no finished marker: ModeFresh, also when the
//     migrations ran and the conversion did not (or not to its end). Only a database that
//     had no history when the marker was written has one;
//   - no migration history (the table is missing or empty) and no project, or
//     only the project that the base schema seeds (id 1, "Default Project"):
//     ModeFresh. Nothing we released ever ran on such a database. The compose
//     service db-init and the native stack apply the base schema (001_initial.sql)
//     before this command runs, and that file seeds the one project, so the seed
//     is no data. An interrupted first start leaves the same picture, with the
//     history table there and empty;
//   - no migration history and other data (another project, or the first one
//     renamed): refused. No release produced such a database, and a conversion
//     in place has no copy to go back to;
//   - a migration history, or the record of a started switch: ModeLegacy, which
//     needs the window.
func DetectMode(ctx context.Context, dsn string) (upgrade.Mode, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return "", fmt.Errorf("%w: DATABASE_URL is not a valid PostgreSQL URL", upgrade.ErrUsage)
	}
	defer pool.Close()
	return DetectModeOn(ctx, pool)
}

// DetectModeOn is DetectMode on a pool that is open already (the development
// bootstrap of the server has one; a pool knows its database, a URL string may name another).
func DetectModeOn(ctx context.Context, pool *pgxpool.Pool) (upgrade.Mode, error) {
	var hasLedger, hasProject bool
	err := pool.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.schema_migrations') IS NOT NULL, to_regclass('centry.project') IS NOT NULL`).
		Scan(&hasLedger, &hasProject)
	var pgErr *pgconn.PgError
	// 3D000: the database does not exist (the middle of a swap). 55000: it
	// refuses connections, which is the guard of an open window. A job that was
	// killed in the window finds its original like that.
	if errors.As(err, &pgErr) && (pgErr.Code == "3D000" || pgErr.Code == "55000") {
		return upgrade.ModeMissing, nil
	}
	if err != nil {
		return "", fmt.Errorf("read the database: %w", err)
	}
	finished, err := guidswitch.Finished(ctx, pool)
	if err != nil {
		return "", fmt.Errorf("read the finished marker: %w", err)
	}
	if finished {
		return upgrade.ModeConverted, nil
	}
	// A fresh installation that was stopped after its first migration has a history and no
	// finished marker, which is what an older installation looks like. The marker that the
	// upgrade writes before the first migration tells them apart; an old database never has one.
	marked, err := guidswitch.FreshInstallMarked(ctx, pool)
	if err != nil {
		return "", fmt.Errorf("read the fresh-install marker: %w", err)
	}
	if marked {
		return upgrade.ModeFresh, nil
	}
	hasHistory := false
	if hasLedger {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.schema_migrations)`).Scan(&hasHistory); err != nil {
			return "", fmt.Errorf("read the migration history: %w", err)
		}
	}
	if hasHistory {
		return upgrade.ModeLegacy, nil
	}
	// A switch that started has recorded steps: it only ever runs on a database that has a history,
	// so what it left is an old database in the middle of the conversion, and the window decides.
	var switchStarted bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('elitea_switch.progress') IS NOT NULL`).Scan(&switchStarted); err != nil {
		return "", fmt.Errorf("read the switch record: %w", err)
	}
	if switchStarted {
		return upgrade.ModeLegacy, nil
	}
	// id is compared as text: on a database of the old shape it is the number 1, and a database
	// that is already converted (a GUID id) is then refused by the count below, not by a type error.
	var projects int64
	var seeded bool
	if hasProject {
		if err := pool.QueryRow(ctx, `SELECT count(*), COALESCE(bool_and(id::text = '1' AND to_jsonb(p) ->> 'name' = 'Default Project'), false) FROM centry.project AS p`).Scan(&projects, &seeded); err != nil {
			return "", fmt.Errorf("read the projects: %w", err)
		}
	}
	if projects == 0 || (projects == 1 && seeded) {
		return upgrade.ModeFresh, nil
	}
	return "", upgrade.Refusef("the database has %d project(s) and no migration history. No release of this platform leaves a database like that, "+
		"and a conversion in place has no copy to go back to. Nothing was written. Restore the database from a backup of a released version, "+
		"or start from an empty database", projects)
}
