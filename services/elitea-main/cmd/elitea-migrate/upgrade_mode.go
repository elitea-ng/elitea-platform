package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshdb"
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

// pgMode reads what kind of database the main DSN points to (A3). The reading is
// freshdb.DetectMode, which the development bootstrap of the server asks too.
type pgMode struct{ dsn string }

func (m pgMode) Detect(ctx context.Context) (upgrade.Mode, error) {
	return freshdb.DetectMode(ctx, m.dsn)
}

var _ upgrade.FreshMarker = pgMode{}

// MarkFresh writes the marker of a fresh installation before its first migration.
func (m pgMode) MarkFresh(ctx context.Context) error {
	return m.withPool(ctx, func(pool *pgxpool.Pool) error {
		err := guidswitch.MarkFreshInstall(ctx, pool)
		if errors.Is(err, guidswitch.ErrNotFresh) {
			return upgrade.Refuse(err)
		}
		return err
	})
}

// ConversionStarted says that the conversion of the fresh installation recorded a unit.
func (m pgMode) ConversionStarted(ctx context.Context) (bool, error) {
	var started bool
	err := m.withPool(ctx, func(pool *pgxpool.Pool) (err error) {
		started, err = guidswitch.Started(ctx, pool)
		return err
	})
	return started, err
}

func (m pgMode) withPool(ctx context.Context, fn func(*pgxpool.Pool) error) error {
	pool, err := pgxpool.New(ctx, m.dsn)
	if err != nil {
		return fmt.Errorf("%w: DATABASE_URL is not a valid PostgreSQL URL", upgrade.ErrUsage)
	}
	defer pool.Close()
	return fn(pool)
}
