package guidswitch

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFresh refuses to mark a database that already has a migration history
// or a started switch: such a database is an older installation, and a marker
// would make the upgrade take it for an empty one.
var ErrNotFresh = errors.New("guidswitch: the database has a migration history and no fresh-install marker; it is not a fresh installation")

const freshMarkerDDL = `
CREATE SCHEMA IF NOT EXISTS elitea_switch;
CREATE TABLE IF NOT EXISTS elitea_switch.fresh_install (
    only_row  boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    marked_at timestamptz NOT NULL DEFAULT clock_timestamp()
)`

// MarkFreshInstall records, before the first migration, that this database was
// empty when the first start began. A fresh installation runs the migrations and
// then the conversion in place; a start that is stopped between the two leaves a
// migration history and no finished marker, which is the picture of an older
// installation. The marker tells the two apart on the next start (FreshInstallMarked).
//
// It writes nothing and returns ErrNotFresh when the database has a migration
// history, or a started switch, and no marker yet: the marker is the one thing
// that turns "has a history" into "is fresh", so it is never added to a database
// that may hold data of an older release. A second call with the marker in place
// does nothing.
func MarkFreshInstall(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var has bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('elitea_switch.fresh_install') IS NOT NULL`).Scan(&has); err != nil {
			return fmt.Errorf("guidswitch: read the fresh-install marker: %w", err)
		}
		if has {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_switch.fresh_install)`).Scan(&has); err != nil {
				return fmt.Errorf("guidswitch: read the fresh-install marker: %w", err)
			}
			if has {
				return nil
			}
		}
		var history, started bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.schema_migrations') IS NOT NULL, to_regclass('elitea_switch.progress') IS NOT NULL`).
			Scan(&history, &started); err != nil {
			return fmt.Errorf("guidswitch: read the migration history: %w", err)
		}
		if history {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.schema_migrations)`).Scan(&history); err != nil {
				return fmt.Errorf("guidswitch: read the migration history: %w", err)
			}
		}
		if started {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_switch.progress)`).Scan(&started); err != nil {
				return fmt.Errorf("guidswitch: read the switch record: %w", err)
			}
		}
		if history || started {
			return ErrNotFresh
		}
		if _, err := tx.Exec(ctx, freshMarkerDDL); err != nil {
			return fmt.Errorf("guidswitch: create the fresh-install marker: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO elitea_switch.fresh_install DEFAULT VALUES ON CONFLICT DO NOTHING`); err != nil {
			return fmt.Errorf("guidswitch: write the fresh-install marker: %w", err)
		}
		return nil
	})
}

// FreshInstallMarked says that MarkFreshInstall ran on this database.
func FreshInstallMarked(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var has bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('elitea_switch.fresh_install') IS NOT NULL`).Scan(&has); err != nil || !has {
		return false, err
	}
	err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_switch.fresh_install)`).Scan(&has)
	return has, err
}
