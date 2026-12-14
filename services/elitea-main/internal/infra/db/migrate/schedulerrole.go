package migrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// elitea-scheduler's own role (issue 3579, shared 0389). It gets what the app
// role has, and it alone may run the audit retention sweep
// (elitea_runtime.audit_events_retention_batch): the grant takes that EXECUTE
// from the app role. elitea-migrate grants it as the OWNER after every run.
// The role is named directly, or read from the user of the scheduler's DSN;
// only the user is read.
const (
	SchedulerRoleEnv        = "ELITEA_SCHEDULER_ROLE"
	SchedulerDatabaseURLEnv = "ELITEA_SCHEDULER_DATABASE_URL"
)

// ErrSchedulerRoleIsAppRole reports a scheduler role that is the app role: the
// app role would keep the sweep, which is what the separate role takes away.
var ErrSchedulerRoleIsAppRole = errors.New("migrate: the scheduler role is the app role; " +
	"point ELITEA_SCHEDULER_ROLE or ELITEA_SCHEDULER_DATABASE_URL at a separate role, or unset both")

// ErrSchedulerRoleIsGatewayRole reports a scheduler role that is the LLM
// gateway's role: the gateway's narrow grant and the scheduler's DML grant
// would be one role's.
var ErrSchedulerRoleIsGatewayRole = errors.New("migrate: the scheduler role is the LLM gateway's role; " +
	"give elitea-scheduler a role of its own")

// ErrSchedulerRoleIsOwner reports a scheduler role that is the role this
// migration connects as: the scheduler would run with every owner right.
var ErrSchedulerRoleIsOwner = errors.New("migrate: the scheduler role is the role this migration connects as")

// SchedulerRoleFromEnv returns the scheduler role, or "" when neither
// variable is set (the scheduler keeps the app DSN, as before).
func SchedulerRoleFromEnv(lookup func(string) (string, bool)) (string, error) {
	return narrowRoleFromEnv(lookup, SchedulerRoleEnv, SchedulerDatabaseURLEnv)
}

// GrantSchedulerRole records role as elitea-scheduler's, grants it the app
// role's rights and the audit retention sweep, and takes the sweep from
// appRole. A no-op when role is "". appRole and gatewayRole are the roles of
// this run ("" for none): role must differ from both.
func GrantSchedulerRole(ctx context.Context, pool *pgxpool.Pool, role, appRole, gatewayRole string) (int, error) {
	if role == "" {
		return 0, nil
	}
	if role == appRole {
		return 0, ErrSchedulerRoleIsAppRole
	}
	if role == gatewayRole {
		return 0, ErrSchedulerRoleIsGatewayRole
	}
	var connected string
	if err := pool.QueryRow(ctx, `SELECT current_user`).Scan(&connected); err != nil {
		return 0, fmt.Errorf("migrate: read the connected role: %w", err)
	}
	if connected == role {
		return 0, fmt.Errorf("%w (scheduler role %s)", ErrSchedulerRoleIsOwner, role)
	}
	var granted int
	if err := pool.QueryRow(ctx, `SELECT elitea_runtime.grant_scheduler_role($1, $2)`, role, appRole).Scan(&granted); err != nil {
		return 0, fmt.Errorf("migrate: grant the scheduler role %s: %w", role, err)
	}
	return granted, nil
}

// RecordedSchedulerRole returns the scheduler role an earlier run recorded,
// or "" when none is (or shared 0389 has not run). elitea-migrate warns when
// one is recorded and none is configured: the app role then cannot run the
// audit retention sweep, and a scheduler on the app DSN deletes nothing.
func RecordedSchedulerRole(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	// Two statements: a call of a function that does not exist fails when
	// the statement is parsed, whatever guards it.
	var installed bool
	if err := pool.QueryRow(ctx, `SELECT to_regprocedure('elitea_runtime.scheduler_role()') IS NOT NULL`).Scan(&installed); err != nil {
		return "", fmt.Errorf("migrate: look for the recorded scheduler role: %w", err)
	}
	if !installed {
		return "", nil
	}
	var recorded *string
	if err := pool.QueryRow(ctx, `SELECT elitea_runtime.scheduler_role()::text`).Scan(&recorded); err != nil {
		return "", fmt.Errorf("migrate: read the recorded scheduler role: %w", err)
	}
	if recorded == nil {
		return "", nil
	}
	return *recorded, nil
}
