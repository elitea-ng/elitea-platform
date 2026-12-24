package main

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshdb"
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
