package main

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"

func init() {
	// DB copies, guards, swaps and returns the databases. It connects with the
	// admin DSN (a role that may create databases), the one that keeps the state
	// of the run. The factory does no I/O: a converted deployment makes this part
	// and uses none of it.
	factories.DB = func(e *upgradeEnv) (upgrade.DBCopier, error) {
		dsn, _ := e.Lookup(envUpgradeAdminURL)
		if dsn == "" {
			dsn, _ = e.Lookup(envUpgradeAdminAlt)
		}
		return upgrade.NewPgCopierIn(dsn, upgrade.StateDatabaseFor(e.Databases)), nil
	}
}
