package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// ResolveCanvas proves that canvasID names a canvas item INSIDE the tenant
// schema of projectID, and returns the canvas's id together with the id of the
// message it belongs to, both as canonical GUID text.
//
// This is the cross-project control for #622's presence route, and it is the
// reason the route cannot be served from the {projectID} segment alone: a
// heartbeat for a canvas that is not in this project answers 404. A canvas is
// named by its GUID only (ADR-0068); any other text answers 404 and never
// reaches Postgres.
//
// The item_type check is load-bearing on its own: chat_message_items holds text,
// tool-call, attachment and context items on the same table, so without it a
// TEXT item's id would resolve and presence would be announced for something
// that is not a canvas at all. The join to chat_messages_canvas is the second
// half of the same claim: the payload row has to exist.
func (r *ConversationsRepo) ResolveCanvas(ctx context.Context, projectID, canvasID string) (string, string, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return "", "", err
	}
	id, ok := objectids.Param[objectids.ObjectID](canvasID)
	if !ok {
		return "", "", apierr.NotFound("canvas not found")
	}
	var messageID objectids.MessageID
	if err := r.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT mg.id
		FROM %[1]s.chat_message_items mi
		JOIN %[1]s.chat_message_group mg ON mg.id = mi.message_group_id
		JOIN %[1]s.chat_messages_canvas mc ON mc.id = mi.id
		WHERE mi.id = $1 AND mi.item_type = 'canvas_message'`, s), id).Scan(&messageID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", apierr.NotFound("canvas not found")
		}
		return "", "", fmt.Errorf("resolve canvas: %w", err)
	}
	return id.String(), messageID.String(), nil
}
