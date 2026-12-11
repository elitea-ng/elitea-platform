package migrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The narrow roles of issue 2966. The LLM gateway gets the tables its queries
// name and nothing else (shared 0377, elitea_runtime.grant_gateway_role); the
// worker gets the agent-state database only (agentstate 0018,
// elitea_runtime.grant_worker_role). elitea-migrate grants each one as the
// OWNER after every run. Each role is named directly, or read from the user
// of the DSN that service connects with; only the user is read.
const (
	GatewayRoleEnv        = "ELITEA_GATEWAY_ROLE"
	GatewayDatabaseURLEnv = "ELITEA_GATEWAY_DATABASE_URL"
	WorkerRoleEnv         = "ELITEA_WORKER_ROLE"
	WorkerDatabaseURLEnv  = "ELITEA_WORKER_DATABASE_URL"
)

// ErrNarrowRoleMismatch reports a named role that is not the user of the DSN
// given beside it: the grants would go to a role nobody connects as.
var ErrNarrowRoleMismatch = errors.New("migrate: the named role is not the user of its database URL")

// ErrGatewayRoleIsAppRole reports a gateway role that is the app role. The
// gateway grant revokes the project vault from its role, which would break
// elitea-main, and the app role has DML on every table anyway.
var ErrGatewayRoleIsAppRole = errors.New("migrate: the gateway role is the app role; " +
	"point ELITEA_GATEWAY_ROLE or ELITEA_GATEWAY_DATABASE_URL at a separate role, or unset both")

// ErrNarrowRoleIsOwner reports a narrow role that is the role this migration
// connects as: that service would then run with every owner right.
var ErrNarrowRoleIsOwner = errors.New("migrate: the gateway or worker role is the role this migration connects as")

// GatewayRoleFromEnv returns the gateway role, or "" when neither variable
// is set (the gateway keeps the app DSN, as before).
func GatewayRoleFromEnv(lookup func(string) (string, bool)) (string, error) {
	return narrowRoleFromEnv(lookup, GatewayRoleEnv, GatewayDatabaseURLEnv)
}

// WorkerRoleFromEnv returns the worker role, or "" when neither variable is
// set (the agent-state DSN keeps the migrating role, as before).
func WorkerRoleFromEnv(lookup func(string) (string, bool)) (string, error) {
	return narrowRoleFromEnv(lookup, WorkerRoleEnv, WorkerDatabaseURLEnv)
}

func narrowRoleFromEnv(lookup func(string) (string, bool), roleEnv, urlEnv string) (string, error) {
	named, _ := lookup(roleEnv)
	named = strings.TrimSpace(named)
	var fromURL string
	if dsn, ok := lookup(urlEnv); ok && strings.TrimSpace(dsn) != "" {
		parsed, err := url.Parse(strings.TrimSpace(dsn))
		if err != nil || parsed.User == nil || parsed.User.Username() == "" {
			return "", fmt.Errorf("migrate: %s must be a postgres:// URL with a user name", urlEnv)
		}
		fromURL = parsed.User.Username()
	}
	role := named
	switch {
	case named == "":
		role = fromURL
	case fromURL != "" && fromURL != named:
		return "", fmt.Errorf("%w: %s is %q, the user of %s is %q", ErrNarrowRoleMismatch, roleEnv, named, urlEnv, fromURL)
	}
	if role == "" {
		return "", nil
	}
	if !roleName.MatchString(role) {
		return "", fmt.Errorf("migrate: the role %q in %s or %s is not a plain role name", role, roleEnv, urlEnv)
	}
	return role, nil
}

// GrantGatewayRole grants role the gateway's rights on what the connected
// owner owns, every existing tenant schema's configuration table included,
// and records it for tenant schemas created later. A no-op when role is "".
// appRole is the app role of this run ("" for none): the two must differ.
func GrantGatewayRole(ctx context.Context, pool *pgxpool.Pool, role, appRole string) (int, error) {
	if role == "" {
		return 0, nil
	}
	if role == appRole {
		return 0, ErrGatewayRoleIsAppRole
	}
	return grantNarrowRole(ctx, pool, role, `SELECT elitea_runtime.grant_gateway_role($1)`, "gateway")
}

// GrantWorkerRole grants role DML on the agent-state tables the connected
// owner owns. pool must be connected to the AGENT-STATE database. A no-op
// when role is "".
func GrantWorkerRole(ctx context.Context, pool *pgxpool.Pool, role string) (int, error) {
	if role == "" {
		return 0, nil
	}
	return grantNarrowRole(ctx, pool, role, `SELECT elitea_runtime.grant_worker_role($1)`, "worker")
}

func grantNarrowRole(ctx context.Context, pool *pgxpool.Pool, role, statement, kind string) (int, error) {
	var connected string
	if err := pool.QueryRow(ctx, `SELECT current_user`).Scan(&connected); err != nil {
		return 0, fmt.Errorf("migrate: read the connected role: %w", err)
	}
	if connected == role {
		return 0, fmt.Errorf("%w (%s role %s)", ErrNarrowRoleIsOwner, kind, role)
	}
	var granted int
	if err := pool.QueryRow(ctx, statement, role).Scan(&granted); err != nil {
		return 0, fmt.Errorf("migrate: grant the %s role %s: %w", kind, role, err)
	}
	return granted, nil
}

// WithServerWarnings logs every WARNING the server raises on config's
// connections. pgx drops notices by default, and grant_gateway_role raises one
// when it revokes a project-vault right the gateway role really had (shared
// 0377): a gateway that still reads the vault then fails every keyed call, and
// the migrate Job's log is where an operator looks first.
func WithServerWarnings(config *pgxpool.Config, logger *slog.Logger) {
	config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Severity == "WARNING" {
			logger.Warn("database warning", "message", notice.Message, "sqlstate", notice.Code)
		}
	}
}
