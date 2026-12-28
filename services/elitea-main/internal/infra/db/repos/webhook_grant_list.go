package repos

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// LatestForWebhooks reads the newest grant, in any state, of each webhook of
// the list, so a list of webhooks can say which ones hold a grant without one
// read for each row. A webhook with no grant is absent from the answer.
func (s *WebhookGrantStore) LatestForWebhooks(
	ctx context.Context, projectID objectids.ProjectID, webhookIDs []uuid.UUID,
) (map[uuid.UUID]WebhookGrant, error) {
	out := map[uuid.UUID]WebhookGrant{}
	if len(webhookIDs) == 0 {
		return out, nil
	}
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
SELECT DISTINCT ON (binding_id) %s FROM %s.inbound_webhook_grants
 WHERE binding_kind = 'webhook' AND binding_id = ANY($1::uuid[])
 ORDER BY binding_id, created_at DESC`, webhookGrantColumns, schema), webhookIDs)
	if grantTableAbsent(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		grant, err := scanWebhookGrant(rows)
		if err != nil {
			return nil, err
		}
		out[grant.WebhookID] = grant
	}
	return out, rows.Err()
}
