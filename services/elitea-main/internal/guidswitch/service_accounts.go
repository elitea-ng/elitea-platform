package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const userTable = "public.auth_core__user"

// ServiceAccountsStep renames the system account of every project from
// "system_user_<number>@centry.user" to "system_user_<GUID>@centry.user", with
// the GUID as lower-case text with hyphens (the form every other text key of the
// switch uses). The account itself, its id and its tokens stay: only the address
// that names the project changes (ADR-0068, section 9). An account of a project
// that is gone keeps its address; the count is in the detail.
//
// It runs after the conversion, while the map of numbers to GUIDs exists. It is
// idempotent: an address that holds a GUID is not read again.
type ServiceAccountsStep struct{}

// Name implements Step.
func (ServiceAccountsStep) Name() string { return "service-accounts" }

// Units implements Step.
func (ServiceAccountsStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "rename", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, userTable); err != nil || !exists {
			return map[string]any{"renamed": 0, "left": 0}, err
		}
		tag, err := tx.Exec(ctx, `
UPDATE `+userTable+` AS account
   SET email = 'system_user_' || map.guid::text || '@centry.user'
  FROM elitea_switch.guid_map AS map
 WHERE map.kind = 'project'
   AND account.email ~ '^system_user_[0-9]{1,18}@centry[.]user$'
   AND map.old_id = substring(account.email FROM '^system_user_([0-9]{1,18})@')::bigint`)
		if err != nil {
			return nil, fmt.Errorf("guidswitch: rename the service accounts: %w", err)
		}
		var left int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+userTable+` WHERE email ~ '^system_user_[0-9]+@centry[.]user$'`).Scan(&left); err != nil {
			return nil, err
		}
		return map[string]any{"renamed": tag.RowsAffected(), "left": left}, nil
	}}}, nil
}
