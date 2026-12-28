package upgrade

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
)

// Environment variables that name the databases in scope. The main one is the
// DSN of every service; the others exist when a deployment gives them a
// database of their own. A provider that shares the platform database needs no
// entry: it is the main database.
const (
	EnvMainDatabaseURL      = "DATABASE_URL"
	EnvAgentStateURL        = "AGENTSTATE_DATABASE_URL"
	EnvDeepWikiDatabaseURL  = "ELITEA_DEEPWIKI_DATABASE_URL"
	EnvInventoryDatabaseURL = "ELITEA_INVENTORY_DATABASE_URL"
)

// DatabasesFromEnv lists the databases that the upgrade copies and converts:
// the main one first, then the agent-state database and the databases of
// DeepWiki and Inventory when they differ from it. A name is listed once.
//
// Only database names are read from the DSNs. A message never holds a DSN.
func DatabasesFromEnv(lookup func(string) (string, bool)) ([]Database, error) {
	var out []Database
	seen := map[string]bool{}
	for _, s := range []struct{ role, env string }{
		{RoleMain, EnvMainDatabaseURL}, {RoleAgentState, EnvAgentStateURL},
		{RoleDeepWiki, EnvDeepWikiDatabaseURL}, {RoleInventory, EnvInventoryDatabaseURL},
	} {
		dsn, ok := lookup(s.env)
		if !ok || dsn == "" {
			if s.role == RoleMain {
				return nil, fmt.Errorf("%w: %s is required", ErrUsage, s.env)
			}
			continue
		}
		cfg, err := pgconn.ParseConfig(dsn)
		if err != nil {
			// The cause of a parse error can hold the DSN, so it is not wrapped.
			return nil, fmt.Errorf("%w: %s is not a valid PostgreSQL URL", ErrUsage, s.env)
		}
		if cfg.Database == "" {
			return nil, fmt.Errorf("%w: %s names no database", ErrUsage, s.env)
		}
		if seen[cfg.Database] {
			continue
		}
		seen[cfg.Database] = true
		d := Database{Role: s.role, Name: cfg.Database}
		if err := d.Validate(); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}
