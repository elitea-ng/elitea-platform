package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// tenantOwnerDatabaseURLEnv is the DSN of the database OWNER role (issue
// 2965). elitea-main holds owner credentials for two purposes only: the
// tenant schema DDL of project provisioning (create_tenant_schema, the tenant
// corpus, DROP SCHEMA), and the save of the platform admin_audit retention
// policy, which shared 0389 refuses to the app role (issue 3579). Every other
// statement runs on DATABASE_URL, the app role.
const tenantOwnerDatabaseURLEnv = "DATABASE_OWNER_URL"

// tenantOwnerPoolMaxConns bounds the owner pool. Provisioning is rare and
// serialised per project; two connections cover a create and a journal drop
// at the same time. The chart's connection budget counts them.
const tenantOwnerPoolMaxConns = 2

// openTenantOwnerPool opens the owner pool, or returns nil when
// DATABASE_OWNER_URL is unset (one role for everything, or an install that
// pre-provisions its projects).
func openTenantOwnerPool(ctx context.Context, lookup func(string) (string, bool), logger *slog.Logger) (*pgxpool.Pool, error) {
	dsn, _ := lookup(tenantOwnerDatabaseURLEnv)
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		logger.Warn("DATABASE_OWNER_URL is not set: tenant provisioning runs its schema DDL as the DATABASE_URL role. " +
			"Set it when DATABASE_URL is a DML-only app role, or project creation fails")
		return nil, nil
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		// Never the DSN or pgx's message in the error: both can carry the password.
		return nil, fmt.Errorf("parse %s: the value is not a valid PostgreSQL connection string", tenantOwnerDatabaseURLEnv)
	}
	config.MaxConns = tenantOwnerPoolMaxConns
	config.MinConns = 0
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create the tenant owner pool (%s): %w", tenantOwnerDatabaseURLEnv, err)
	}
	// Connect now, like the other pools: a wrong password or host must stop
	// the start, not the first project create days later.
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect the tenant owner pool (%s): %w", tenantOwnerDatabaseURLEnv, err)
	}
	logger.Info("tenant owner pool configured: project provisioning runs its schema DDL as the owner role",
		"max_conns", tenantOwnerPoolMaxConns, "owner_role", config.ConnConfig.User)
	return pool, nil
}

// warnWhenOwnerIsTheAppRole logs a warning when the owner pool and the app
// pool connect as one role: the configuration then reads as two roles while
// every statement runs with owner rights.
func warnWhenOwnerIsTheAppRole(ctx context.Context, owner, app *pgxpool.Pool, logger *slog.Logger) {
	if owner == nil || app == nil {
		return
	}
	if owner.Config().ConnConfig.User == app.Config().ConnConfig.User {
		logger.WarnContext(ctx, "DATABASE_OWNER_URL and DATABASE_URL connect as the same role: the services run with owner "+
			"rights. Point DATABASE_URL at a DML-only app role, or unset DATABASE_OWNER_URL",
			"role", app.Config().ConnConfig.User)
	}
}
