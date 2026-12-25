// Package identityrepo persists authenticated identity provisioning against the
// current auth_core tables.
package identityrepo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/rolegrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/identity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const projectViewerRole = "viewer"

const rollbackTimeout = 5 * time.Second

var _ identity.Repository = (*PostgresRepository)(nil)

// PostgresRepository owns the single transaction that maps an IdP identity,
// updates its current user, and applies the new_ai_user project policy.
type PostgresRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresRepository(pool *pgxpool.Pool) (*PostgresRepository, error) {
	if pool == nil {
		return nil, errors.New("identityrepo: PostgreSQL pool is required")
	}
	return &PostgresRepository{pool: pool}, nil
}

func (r *PostgresRepository) Provision(
	ctx context.Context,
	command identity.ProvisionCommand,
) (identity.ProvisionResult, error) {
	if r == nil || r.pool == nil {
		return identity.ProvisionResult{}, errors.New("identityrepo: PostgreSQL pool is unavailable")
	}
	// This plane matches a link by its reference ALONE. That is sound only
	// for the references it owns: the bare login of a Form user, configured by
	// an operator. A federated link (`oidc:`, `saml:`) is bound to a provider
	// and issuer (issue 2558, shared migration 0258) and resolves only through
	// resolveProvisionedUserFor in api/v2/auth, which checks that binding. So
	// this plane refuses to read or write one, and can never become a second,
	// unbound way to sign in to a federated account.
	if IsFederatedProviderRef(command.ProviderReference) {
		return identity.ProvisionResult{}, identity.ErrIdentityConflict
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return identity.ProvisionResult{}, fmt.Errorf("identityrepo: begin provisioning: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()

	queries := sqlcgen.New(tx)
	if err := queries.AcquireAuthProviderAdvisoryLock(ctx, command.ProviderReference); err != nil {
		return identity.ProvisionResult{}, fmt.Errorf("identityrepo: lock provider identity: %w", err)
	}

	user, _, err := resolveProvisioningUser(ctx, tx, queries, command)
	if err != nil {
		return identity.ProvisionResult{}, err
	}
	if user.Suspended {
		return identity.ProvisionResult{UserID: user.ID, Suspended: true}, nil
	}

	// The legacy runtime also added every new user to root group 1
	// (auth_core__user_group). That write is deliberately not ported: this
	// service's RBAC never reads the group tables (internal/infra/legacyrbac
	// resolves from user_role and project_user_role only), and a database
	// built by elitea-migrate alone has no such table, so the insert rolled
	// back every first login there. See admin/user_invite.go for the same
	// decision on the invite path.

	touched, err := queries.TouchProvisionedAuthUser(ctx, sqlcgen.TouchProvisionedAuthUserParams{
		Name:   command.Name,
		UserID: user.ID,
	})
	if err != nil {
		return identity.ProvisionResult{}, fmt.Errorf("identityrepo: update provisioned user: %w", err)
	}
	user = provUser(touched)

	if err := reconcileProjectEnrollment(ctx, queries, user.ID, command.ProjectEnrollment); err != nil {
		return identity.ProvisionResult{}, err
	}
	// The current event delivery races with the subsequent initial-admin write.
	// Resolve that race deterministically in source-call order and least-
	// privilege order: project reconciliation observes only roles that existed
	// before this login. A newly configured initial admin receives additional
	// project-admin roles on a later login.
	if err := applyInitialAdministrationRole(ctx, tx, user.ID, command); err != nil {
		return identity.ProvisionResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return identity.ProvisionResult{}, fmt.Errorf("identityrepo: commit provisioning: %w", err)
	}
	return identity.ProvisionResult{UserID: user.ID}, nil
}

// provUser is the part of a user row that provisioning reads: every query it
// uses answers these columns.
type provUser = sqlcgen.GetAuthUserByProviderForProvisioningRow

func resolveProvisioningUser(
	ctx context.Context,
	tx pgx.Tx,
	queries *sqlcgen.Queries,
	command identity.ProvisionCommand,
) (provUser, bool, error) {
	row, err := queries.GetAuthUserByProviderForProvisioning(ctx, command.ProviderReference)
	if err == nil {
		return provUser(row), false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return provUser{}, false, fmt.Errorf("identityrepo: resolve provider identity: %w", err)
	}

	user, created, err := resolveProvisioningUserByEmail(ctx, queries, command.Email, command.Name)
	if err != nil {
		return provUser{}, false, err
	}
	if user.Suspended {
		return user, created, nil
	}
	// An EXISTING row is adopted only under the shared rule (adoption.go): no
	// other federated subject holds it, and a SCIM-provisioned row only when
	// this plane is configured to adopt those. This path used to link any row
	// whose address matched.
	if !created {
		adoptable, err := accountAdoptable(ctx, tx, user.ID, command.AdoptSCIMUsers)
		if err != nil {
			return provUser{}, false, err
		}
		if !adoptable {
			return provUser{}, false, identity.ErrIdentityConflict
		}
	}

	if _, err := queries.LinkAuthProviderIfMissing(ctx, sqlcgen.LinkAuthProviderIfMissingParams{
		UserID:      user.ID,
		ProviderRef: command.ProviderReference,
	}); err != nil {
		return provUser{}, false, fmt.Errorf("identityrepo: link provider identity: %w", err)
	}
	linkedRow, err := queries.GetAuthUserByProviderForProvisioning(ctx, command.ProviderReference)
	if err != nil {
		return provUser{}, false, fmt.Errorf("identityrepo: reselect provider identity: %w", err)
	}
	linkedUser := provUser(linkedRow)
	if linkedUser.ID != user.ID {
		return provUser{}, false, errors.New("identityrepo: provider identity changed during provisioning")
	}
	return linkedUser, created, nil
}

func resolveProvisioningUserByEmail(
	ctx context.Context,
	queries *sqlcgen.Queries,
	email string,
	name string,
) (provUser, bool, error) {
	row, err := queries.GetAuthUserByEmailForProvisioning(ctx, email)
	if err == nil {
		return provUser(row), false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return provUser{}, false, fmt.Errorf("identityrepo: resolve user email: %w", err)
	}

	created, err := queries.CreateAuthUserByEmailIfMissing(ctx, sqlcgen.CreateAuthUserByEmailIfMissingParams{
		Email: email,
		Name:  name,
	})
	if err == nil {
		return provUser(created), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return provUser{}, false, fmt.Errorf("identityrepo: create user: %w", err)
	}

	// A different provider reference can race for the same globally unique
	// email. The unique constraint chooses the owner; reselect it under lock.
	row, err = queries.GetAuthUserByEmailForProvisioning(ctx, email)
	if err != nil {
		return provUser{}, false, fmt.Errorf("identityrepo: reselect user email: %w", err)
	}
	return provUser(row), false, nil
}

func applyInitialAdministrationRole(
	ctx context.Context,
	db sqlcgen.DBTX,
	userID objectids.UserID,
	command identity.ProvisionCommand,
) error {
	// This plane matches by provider reference only (identity.IsInitialGlobalAdmin
	// passes no verified address), so the entry is always a reference.
	return ApplyInitialAdministrationRole(
		ctx, db, userID,
		command.InitialAdministrationMode, command.InitialAdministrationRole,
		identity.InitialGlobalAdminShapeReference,
	)
}

// ApplyInitialAdministrationRole is the single implementation of the
// `initial_global_admins` grant, shared by the two provisioning planes.
//
// It is exported for internal/api/v2/auth, the browser plane that is mounted
// when single sign-on is configured and that provisions through its own
// transaction. Duplicating this there would give "who is an initial admin" two
// definitions, and the second one would drift.
//
// The grant is idempotent and one-shot per user: a user who ALREADY holds any
// role in the administration mode is left exactly as the operator left them, so
// a demotion is never silently undone by the next login.
//
// The list is a BOOTSTRAP (issue 2589, ADR-0059 decision 5): it applies only
// while the deployment has no unsuspended holder of
// admin.auth.users.super_admin. Once one exists, anyone who could edit the
// list and own an identity-provider account could otherwise make themselves
// global administrator at first sign-in. A skipped entry logs a warning that
// names the entry's shape (`entryShape`, never the address) and the command
// that replaces the list.
//
// The grant and its final check run under adminaccess.LockRoleWrites, so a
// global administrator made by another role write cannot appear between them.
// The lock is taken only when a grant is due: a listed account that holds no
// administration role, on a deployment with no global administrator. That is
// a bootstrap sign-in, so ordinary sign-ins never wait on it. The lock is NOT
// this transaction's first statement, unlike every other role write: the
// sign-in has already locked its provider identity and account rows. A role
// write that waits on one of those rows (deleting this very account during
// its first sign-in) and this sign-in can deadlock. PostgreSQL detects it and
// fails one of the two; when the sign-in is the one, it fails and the person
// signs in again. Nothing retries it automatically.
//
// The grant goes through rolegrants, so it writes one history row with source
// `bootstrap` and no actor (issue 2499) in the same transaction. `db` is that
// transaction; `queries` is bound to it.
func ApplyInitialAdministrationRole(
	ctx context.Context,
	db sqlcgen.DBTX,
	userID objectids.UserID,
	mode string,
	role string,
	entryShape string,
) error {
	if mode == "" || role == "" {
		return nil
	}
	// The two checks run first WITHOUT the lock, so the sign-in of a listed
	// account that already holds a role, or of any listed account once the
	// bootstrap is over, never waits on role writes. Only a sign-in that may
	// grant takes the lock, and then repeats both checks under it.
	proceed, err := initialAdministrationRoleDue(ctx, db, userID, mode, entryShape)
	if err != nil || !proceed {
		return err
	}
	if err := adminaccess.LockRoleWrites(ctx, db); err != nil {
		return fmt.Errorf("identityrepo: %w", err)
	}
	if proceed, err = initialAdministrationRoleDue(ctx, db, userID, mode, entryShape); err != nil || !proceed {
		return err
	}
	// Grant reports false only when the row is already there: a concurrent
	// first sign-in of the same account committed it (and its history row)
	// first. The user then holds the role, which is what this grant is for, so
	// that is not an error.
	before, err := adminaccess.UserCentralRoles(ctx, db, userID, mode)
	if err != nil {
		return fmt.Errorf("identityrepo: %w", err)
	}
	granted, err := rolegrants.Grant(ctx, db, userID, mode, role,
		rolegrants.Origin{Source: rolegrants.SourceBootstrap})
	if errors.Is(err, rolegrants.ErrRoleNotFound) {
		return errors.New("identityrepo: initial administration role is unavailable")
	}
	if err != nil {
		return fmt.Errorf("identityrepo: assign initial administration role: %w", err)
	}
	if !granted {
		return nil
	}
	return appendBootstrapRoleAssignment(ctx, db, userID, mode, before)
}

// bootstrapEventSource is the CloudEvents source of the first sign-in's
// admin.access.changed event.
const bootstrapEventSource = "elitea-main/identity"

// appendBootstrapRoleAssignment appends the admin.access.changed event of the
// bootstrap grant (ADR-0059 R1.5): a role_assignment with source bootstrap
// and no actor, in the sign-in's transaction, so a failed append fails the
// sign-in and no administrator is made without its evidence. The DBTX of
// both provisioning planes is a transaction; anything else is refused.
func appendBootstrapRoleAssignment(ctx context.Context, db sqlcgen.DBTX, userID objectids.UserID, mode string, before []string) error {
	tx, ok := db.(pgx.Tx)
	if !ok {
		return errors.New("identityrepo: the initial administration role is granted inside a transaction only")
	}
	after, err := adminaccess.UserCentralRoles(ctx, tx, userID, mode)
	if err != nil {
		return fmt.Errorf("identityrepo: %w", err)
	}
	appender, err := securityaudit.NewPostgresAppender(bootstrapEventSource)
	if err != nil {
		return fmt.Errorf("identityrepo: %w", err)
	}
	change, err := adminaccess.WithLockedRoles(ctx, tx, securityaudit.AdminAccessChanged{
		SubjectType: "user",
		SubjectID:   userID.String(),
		Change: securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: mode, Source: rolegrants.SourceBootstrap,
			Before: sortedRoles(before), After: sortedRoles(after),
		},
	})
	if err != nil {
		return fmt.Errorf("identityrepo: %w", err)
	}
	if err := appender.Append(ctx, tx, securityaudit.NewAdminAccessChanged(change)); err != nil {
		return fmt.Errorf("identityrepo: record the initial administration role: %w", err)
	}
	return nil
}

func sortedRoles(roles []string) []string {
	out := append([]string{}, roles...)
	slices.Sort(out)
	return slices.Compact(out)
}

func reconcileProjectEnrollment(
	ctx context.Context,
	queries *sqlcgen.Queries,
	userID objectids.UserID,
	decision identity.ProjectEnrollmentDecision,
) error {
	if !decision.Eligible || decision.ProjectID.IsZero() {
		return nil
	}

	roles := []string{projectViewerRole}
	if len(decision.AdditionalGlobalAdminRoles) != 0 {
		globalAdmin, err := queries.HasAuthAdministrationAdminRole(ctx, userID)
		if err != nil {
			return fmt.Errorf("identityrepo: resolve administration roles: %w", err)
		}
		if globalAdmin {
			roles = append(roles, decision.AdditionalGlobalAdminRoles...)
		}
	}
	if _, err := queries.AssignExistingProjectRoles(ctx, sqlcgen.AssignExistingProjectRolesParams{
		ProjectID: decision.ProjectID,
		UserID:    objectids.PG(userID),
		RoleNames: roles,
	}); err != nil {
		return fmt.Errorf("identityrepo: reconcile project roles: %w", err)
	}
	return nil
}
