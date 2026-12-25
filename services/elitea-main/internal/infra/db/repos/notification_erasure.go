package repos

// A deleted person's notifications (ADR-0058 decision 7
// "centry.notifications", story E11.5b, issue 2712; shared 0325).
//
// The account delete calls EraseUserNotifications in its own transaction,
// so a failure rolls the delete back. A row an active legal hold covers
// (centry.notification_held: a `project` hold on its project or a `user`
// hold on its person) is kept, and a deleted sender a `user` hold names
// stays in other people's mention meta; elitea-scheduler's notification
// retention routine finishes both once the hold is released. Each delete
// writes its sync tombstone through shared 0144's trigger.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// NotificationEraseExecer is the part of a pgx.Tx the erasure writes with.
type NotificationEraseExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// NotificationErasure counts what EraseUserNotifications did.
type NotificationErasure struct {
	// Deleted is the deleted people's notifications removed.
	Deleted int64
	// Unnamed is other people's notifications whose meta no longer names a
	// deleted sender.
	Unnamed int64
}

// EraseUserNotifications deletes the people's notifications, seen or not,
// and removes meta.sender_user_id and meta.sender from every notification
// whose sender is one of them. Held rows and held senders are skipped (see
// the file comment). Every deployment has the hold tests of shared 0325
// (the migrations run before Main serves); a fixture built from part of the
// history, which has no legal holds either, deletes without them.
func EraseUserNotifications(ctx context.Context, tx NotificationEraseExecer, userIDs []objectids.UserID) (NotificationErasure, error) {
	var out NotificationErasure
	ids := make([]objectids.UserID, 0, len(userIDs))
	texts := make([]string, 0, len(userIDs))
	for _, id := range userIDs {
		if id.Valid() {
			ids = append(ids, id)
			texts = append(texts, id.String())
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var present, holds bool
	if err := tx.QueryRow(ctx, `
SELECT to_regclass('centry.notifications') IS NOT NULL,
       to_regclass('elitea_runtime.legal_holds') IS NOT NULL`).Scan(&present, &holds); err != nil {
		return out, fmt.Errorf("erase user notifications: table lookup: %w", err)
	}
	if !present {
		return out, nil
	}
	held, senderHeld := "false", "false"
	if holds {
		held = `(centry.notification_held(project_id, NULL::bigint) OR EXISTS (
       SELECT 1 FROM elitea_runtime.legal_holds AS lh
        WHERE lh.scope = 'user' AND lh.user_guid = notifications.user_id AND lh.released_at IS NULL))`
		senderHeld = `EXISTS (
       SELECT 1 FROM elitea_runtime.legal_holds AS lh
        WHERE lh.scope = 'user' AND lh.user_guid::text = meta->>'sender_user_id' AND lh.released_at IS NULL)`
	}
	tag, err := tx.Exec(ctx, `
DELETE FROM centry.notifications
 WHERE user_id = ANY ($1::uuid[])
   AND NOT `+held, ids)
	if err != nil {
		return out, fmt.Errorf("erase user notifications: delete: %w", err)
	}
	out.Deleted = tag.RowsAffected()
	// The UPDATE fires 0144's stamp trigger, which moves sync_at: clients
	// sync on sync_at, so one holding the notification gets the unnamed copy.
	tag, err = tx.Exec(ctx, `
UPDATE centry.notifications
   SET meta = meta - 'sender_user_id' - 'sender'
 WHERE meta ? 'sender_user_id'
   AND (meta->>'sender_user_id') = ANY ($1::text[])
   AND NOT `+senderHeld, texts)
	if err != nil {
		return out, fmt.Errorf("erase user notifications: unname the sender: %w", err)
	}
	out.Unnamed = tag.RowsAffected()
	return out, nil
}
