package api

// The people facts of plan_user_lifecycle: the rows of the Users page and the
// question the console's own routes ask before they suspend or remove accounts.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
)

type userFacts struct{ pool *pgxpool.Pool }

func newUserFacts(pool *pgxpool.Pool) userFacts { return userFacts{pool: pool} }

// projectSystemEmailPattern is the address of a project's system identity: the
// pattern of the token validator (infra/authsvc, projectSystemEmail) and of the
// token posture, which also accepts the numeric form of an older install. The
// domain centry.user is reserved, so no person can hold such an address. There is
// no function that both share, and the address is matched case-insensitively here
// because the stored address is not lower-cased.
const projectSystemEmailPattern = `^system_user_([0-9]+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})@centry[.]user$`

// User reads one account by id or by address. The system accounts are the ones
// the Users page's own predicate calls system; the reserved account is the one
// no console write touches.
func (f userFacts) User(ctx context.Context, ref adminmcp.UserRef) (adminmcp.UserRow, bool, error) {
	var row adminmcp.UserRow
	query := `
SELECT u.id, COALESCE(u.name, u.email, ''), COALESCE(u.email, ''), u.suspended,
       (lower(u.email) = 'system@centry.user' OR lower(u.email) ~ $3),
       lower(u.email) = $2,
       ARRAY(SELECT r.role_id::text FROM public.auth_core__user_role r WHERE r.user_id = u.id ORDER BY r.role_id)
  FROM public.auth_core__user u
 WHERE `
	args := []any{nil, adminaccess.ReservedBreakGlassEmail, projectSystemEmailPattern}
	if ref.ID.Valid() {
		query += `u.id = $1`
		args[0] = ref.ID
	} else {
		query += `lower(u.email) = $1`
		args[0] = ref.Email
	}
	if err := f.pool.QueryRow(ctx, query, args...).Scan(&row.ID, &row.Name, &row.Email, &row.Suspended, &row.System, &row.Reserved, &row.Roles); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return adminmcp.UserRow{}, false, nil
		}
		return adminmcp.UserRow{}, false, fmt.Errorf("read the account: %w", err)
	}
	return row, true, nil
}

// LastAdministrator asks the guard of the routes in a transaction that is rolled
// back: it takes the role-writes lock for the length of the question, writes
// nothing and answers the route's own refusal.
func (f userFacts) LastAdministrator(ctx context.Context, ids []objectids.UserID) (*adminaccess.Refusal, error) {
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	guard, err := adminaccess.BeginLastAdministratorGuard(ctx, tx)
	if err != nil {
		return nil, err
	}
	return guard.CheckWithout(ctx, tx, ids...)
}
