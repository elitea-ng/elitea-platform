package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The application role (issue 2965). elitea-migrate runs as the OWNER role and
// grants the app role DML on what it owns, plus default privileges for what
// it creates later (shared 0374, elitea_runtime.grant_app_role). The app role
// itself is the role elitea-main, elitea-scheduler and the other services
// connect as.
const (
	// AppRoleEnv names the app role directly.
	AppRoleEnv = "ELITEA_APP_ROLE"
	// AppDatabaseURLEnv is the app DSN; the app role is its user. Only the
	// user is read: the migration never connects with it.
	AppDatabaseURLEnv = "ELITEA_APP_DATABASE_URL"
	// AppRoleSetting is the PostgreSQL setting shared 0374 reads.
	AppRoleSetting = "elitea.app_role"
)

// roleName is what this binary accepts as a role name: a plain PostgreSQL
// identifier. The function quotes it anyway; this keeps a typo or a DSN
// fragment out of a GRANT.
var roleName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$-]{0,62}$`)

// ErrAppRoleMismatch reports an ELITEA_APP_ROLE that is not the user of
// ELITEA_APP_DATABASE_URL: the grants would go to a role nobody connects as.
var ErrAppRoleMismatch = errors.New("migrate: ELITEA_APP_ROLE is not the user of ELITEA_APP_DATABASE_URL")

// AppRoleFromEnv returns the app role, or "" when neither variable is set (one
// role for everything, as before).
func AppRoleFromEnv(lookup func(string) (string, bool)) (string, error) {
	named, _ := lookup(AppRoleEnv)
	named = strings.TrimSpace(named)
	var fromURL string
	if dsn, ok := lookup(AppDatabaseURLEnv); ok && strings.TrimSpace(dsn) != "" {
		parsed, err := url.Parse(strings.TrimSpace(dsn))
		if err != nil || parsed.User == nil || parsed.User.Username() == "" {
			return "", fmt.Errorf("migrate: %s must be a postgres:// URL with a user name", AppDatabaseURLEnv)
		}
		fromURL = parsed.User.Username()
	}
	role := named
	switch {
	case named == "":
		role = fromURL
	case fromURL != "" && fromURL != named:
		return "", ErrAppRoleMismatch
	}
	if role == "" {
		return "", nil
	}
	if !roleName.MatchString(role) {
		return "", fmt.Errorf("migrate: the app role %q is not a plain role name", role)
	}
	return role, nil
}

// WithAppRoleSetting sets elitea.app_role on every connection of config, so
// shared 0374 sees the role when it runs.
func WithAppRoleSetting(config *pgxpool.Config, role string) {
	if role == "" {
		return
	}
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = map[string]string{}
	}
	config.ConnConfig.RuntimeParams[AppRoleSetting] = role
}

// ErrAppRoleIsOwner reports an app role that is the role the migration
// connects as: the services would then run with every owner right, while the
// configuration says they run with DML only.
var ErrAppRoleIsOwner = errors.New("migrate: the app role is the role this migration connects as; " +
	"point ELITEA_APP_ROLE or ELITEA_APP_DATABASE_URL at a separate DML-only role, or unset both for one role")

// GrantAppRole grants role the app rights on everything the connected owner
// owns, and the default privileges for what it creates later. It is run after
// every migration, so tables a later file creates in an existing schema, and
// an install that switched to two roles after 0374 ran, are covered. A no-op
// when role is "". ErrAppRoleIsOwner when role is the connected role: an app
// role configured on purpose that is the owner is a misconfiguration, not a
// single-role install.
func GrantAppRole(ctx context.Context, pool *pgxpool.Pool, role string) (int, error) {
	if role == "" {
		return 0, nil
	}
	var connected string
	if err := pool.QueryRow(ctx, `SELECT current_user`).Scan(&connected); err != nil {
		return 0, fmt.Errorf("migrate: read the connected role: %w", err)
	}
	if connected == role {
		return 0, ErrAppRoleIsOwner
	}
	var granted int
	if err := pool.QueryRow(ctx, `SELECT elitea_runtime.grant_app_role($1)`, role).Scan(&granted); err != nil {
		return 0, fmt.Errorf("migrate: grant the app role %s: %w", role, err)
	}
	return granted, nil
}
