package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

const webhookDirectoryTable = "elitea_runtime.inbound_webhook_directory"

// webhookDirectoryStep removes the directory rows of webhooks that the switch
// removed (ADR-0069 decision 3). A webhook row names its agent and version by
// number; when the agent or the version no longer exists, the core removes the
// row (on_deleted remove-row), and the directory row that sends a call to its
// project would stay. The server refuses to start on a directory row that has
// no webhook, so the row goes with its webhook.
//
// It runs after the tenant tables are converted: it reads each project's table
// by the GUID form of the schema name.
type webhookDirectoryStep struct{}

func (webhookDirectoryStep) Name() string { return "webhook-directory" }

func (webhookDirectoryStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	return []Unit{{Key: "orphans", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, webhookDirectoryTable); err != nil || !exists {
			return map[string]any{"deleted": 0}, err
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT project_id::text FROM `+webhookDirectoryTable)
		if err != nil {
			return nil, fmt.Errorf("read the webhook directory: %w", err)
		}
		projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read the webhook directory: %w", err)
		}
		var deleted int64
		for _, project := range projects {
			name, err := tenantschema.GUIDName(project)
			if err != nil {
				continue
			}
			table := pgx.Identifier{name, "inbound_webhooks"}.Sanitize()
			if exists, err := tableExists(ctx, tx, table); err != nil {
				return nil, err
			} else if !exists {
				continue
			}
			tag, err := tx.Exec(ctx, fmt.Sprintf(`
DELETE FROM `+webhookDirectoryTable+` AS directory
 WHERE directory.project_id = $1::uuid
   AND NOT EXISTS (SELECT 1 FROM %s AS webhook WHERE webhook.id = directory.webhook_id)`, table), project)
			if err != nil {
				return nil, fmt.Errorf("remove the directory rows of the webhooks that are gone: %w", err)
			}
			deleted += tag.RowsAffected()
		}
		return map[string]any{"deleted": deleted}, nil
	}}}, nil
}
