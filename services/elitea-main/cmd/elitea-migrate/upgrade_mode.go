package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func init() {
	factories.Mode = func(e *upgradeEnv) (upgrade.ModeDetector, error) {
		dsn, ok := e.Lookup(upgrade.EnvMainDatabaseURL)
		if !ok || dsn == "" {
			return nil, fmt.Errorf("%w: %s is required", upgrade.ErrUsage, upgrade.EnvMainDatabaseURL)
		}
		return pgMode{dsn: dsn}, nil
	}
}

// pgMode reads what kind of database the main DSN points to (A3).
type pgMode struct{ dsn string }

// Detect:
//   - the database does not exist (3D000), or refuses connections (55000, the
//     guard of the window: ALLOW_CONNECTIONS false): ModeMissing. Both are the
//     middle of a run, and only the run record can explain them;
//   - the finished marker of the switch is there: ModeConverted;
//   - no migration history and no project: ModeFresh. The compose bootstrap and
//     the legacy-era base schema make an empty centry.project before the first
//     migration, so an empty table is no data;
//   - no migration history but a project: an unmigrated old database, ModeLegacy;
//   - anything else: ModeLegacy, which needs the window.
func (m pgMode) Detect(ctx context.Context) (upgrade.Mode, error) {
	pool, err := pgxpool.New(ctx, m.dsn)
	if err != nil {
		return "", fmt.Errorf("%w: DATABASE_URL is not a valid PostgreSQL URL", upgrade.ErrUsage)
	}
	defer pool.Close()
	var hasLedger, hasProject bool
	err = pool.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.schema_migrations') IS NOT NULL, to_regclass('centry.project') IS NOT NULL`).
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
	hasHistory := false
	if hasLedger {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.schema_migrations)`).Scan(&hasHistory); err != nil {
			return "", fmt.Errorf("read the migration history: %w", err)
		}
	}
	hasProjectRow := false
	if hasProject {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.project)`).Scan(&hasProjectRow); err != nil {
			return "", fmt.Errorf("read the projects: %w", err)
		}
	}
	if !hasHistory && !hasProjectRow {
		return upgrade.ModeFresh, nil
	}
	return upgrade.ModeLegacy, nil
}
