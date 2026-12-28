package notify

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Erasure counts what removing deleted users changed.
type Erasure struct {
	// Routes is the number of routes whose named recipients lost an id.
	Routes int64
	// Deliveries, Counters and Digests are the deleted users' rows removed.
	Deliveries int64
	Counters   int64
	Digests    int64
}

const (
	removeRouteUsersSQL = `
UPDATE elitea_runtime.security_signal_notification_routes
   SET recipient_user_ids = ARRAY(
           SELECT t.id FROM unnest(recipient_user_ids) WITH ORDINALITY AS t(id, n)
            WHERE t.id <> ALL($1::uuid[])
            ORDER BY t.n),
       updated_at = clock_timestamp()
 WHERE recipient_user_ids && $1::uuid[]`
	removeUserDeliveriesSQL = `
DELETE FROM elitea_runtime.security_signal_notification_deliveries
 WHERE recipient_user_id = ANY($1::uuid[])`
	removeUserCountersSQL = `
DELETE FROM elitea_runtime.security_signal_notification_counters
 WHERE recipient_user_id = ANY($1::uuid[])`
	removeUserDigestsSQL = `
DELETE FROM elitea_runtime.security_signal_notification_digests
 WHERE recipient_user_id = ANY($1::uuid[])`
)

// RemoveUsers removes the user ids from every route's named recipients and
// deletes their deliveries, counters and digests, so no row of the four
// tables resolves to a deleted person (ADR-0058 decision 7). It runs in the account
// delete's transaction: an error rolls the delete back.
func RemoveUsers(ctx context.Context, db DB, userIDs []objectids.UserID) (Erasure, error) {
	var out Erasure
	if len(userIDs) == 0 {
		return out, nil
	}
	tag, err := db.Exec(ctx, removeRouteUsersSQL, userIDs)
	if err != nil {
		return Erasure{}, fmt.Errorf("%w: remove route recipients: %w", ErrStore, err)
	}
	out.Routes = tag.RowsAffected()
	if tag, err = db.Exec(ctx, removeUserDeliveriesSQL, userIDs); err != nil {
		return Erasure{}, fmt.Errorf("%w: remove deliveries: %w", ErrStore, err)
	}
	out.Deliveries = tag.RowsAffected()
	if tag, err = db.Exec(ctx, removeUserCountersSQL, userIDs); err != nil {
		return Erasure{}, fmt.Errorf("%w: remove counters: %w", ErrStore, err)
	}
	out.Counters = tag.RowsAffected()
	if tag, err = db.Exec(ctx, removeUserDigestsSQL, userIDs); err != nil {
		return Erasure{}, fmt.Errorf("%w: remove digests: %w", ErrStore, err)
	}
	out.Digests = tag.RowsAffected()
	return out, nil
}

// RecipientEraser is the account delete's step (the admin handler's
// RouteRecipientEraser).
type RecipientEraser struct{}

// EraseRouteRecipients removes the deleted users from the routes in tx.
func (RecipientEraser) EraseRouteRecipients(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) error {
	_, err := RemoveUsers(ctx, tx, userIDs)
	return err
}
