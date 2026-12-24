package pipelinetriggers

// The boot check of the webhook directory (ADR-0069 decision 3).
//
// A webhook row and its directory row are written in one transaction and
// removed together, so the two sides always agree. This reads both at boot and
// fails when they do not: a webhook the route can never find (its address
// answers the single refusal and the sender is told nothing), or a directory
// row that sends a call to a project that has no such webhook.
//
// It names only a count and a few ids. A webhook id is an address and not a
// secret, but a log line has no use for more.

import (
	"context"
	"fmt"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// maxReportedWebhookIDs bounds the ids a failure names.
const maxReportedWebhookIDs = 10

// WebhookDirectoryError is a disagreement between the webhooks of the tenant
// schemas and the directory.
type WebhookDirectoryError struct {
	// WithoutDirectoryRow counts the webhooks that have no directory row, or a
	// directory row that names another project.
	WithoutDirectoryRow int
	// DirectoryWithoutWebhook counts the directory rows whose project has no
	// such webhook.
	DirectoryWithoutWebhook int
	// Examples are the first ids of either kind.
	Examples []string
}

func (e *WebhookDirectoryError) Error() string {
	return fmt.Sprintf(
		"the webhook directory and the webhooks disagree: %d webhook(s) have no directory row, "+
			"%d directory row(s) have no webhook (for example %s)",
		e.WithoutDirectoryRow, e.DirectoryWithoutWebhook, strings.Join(e.Examples, ", "))
}

// CheckWebhookDirectory reads every tenant schema that has the webhook table
// and the directory, and returns a *WebhookDirectoryError when they disagree.
// A database that has neither table yet has nothing to check.
func (h *Handler) CheckWebhookDirectory(ctx context.Context) error {
	if h == nil || h.pool == nil {
		return nil
	}
	directory, err := h.readWebhookDirectory(ctx)
	if err != nil {
		if platformconfig.UndefinedTable(err) {
			return nil
		}
		return err
	}
	schemas, err := h.webhookSchemas(ctx)
	if err != nil {
		return err
	}

	failure := &WebhookDirectoryError{}
	note := func(id string) {
		if len(failure.Examples) < maxReportedWebhookIDs {
			failure.Examples = append(failure.Examples, id)
		}
	}
	seen := map[string]bool{}
	for _, project := range schemas {
		quoted, err := tenantschema.Quote(project.String())
		if err != nil {
			return err
		}
		ids, err := h.readSchemaWebhooks(ctx, quoted)
		if err != nil {
			return err
		}
		for _, id := range ids {
			seen[id] = true
			if owner, ok := directory[id]; !ok || owner != project {
				failure.WithoutDirectoryRow++
				note(id)
			}
		}
	}
	for id := range directory {
		if !seen[id] {
			failure.DirectoryWithoutWebhook++
			note(id)
		}
	}
	if failure.WithoutDirectoryRow == 0 && failure.DirectoryWithoutWebhook == 0 {
		return nil
	}
	return failure
}

// readWebhookDirectory reads the whole directory: webhook id to project.
func (h *Handler) readWebhookDirectory(ctx context.Context) (map[string]objectids.ProjectID, error) {
	rows, err := h.pool.Query(ctx,
		`SELECT webhook_id::text, project_id FROM elitea_runtime.inbound_webhook_directory`)
	if err != nil {
		return nil, fmt.Errorf("pipelinetriggers: read the webhook directory: %w", err)
	}
	defer rows.Close()
	directory := map[string]objectids.ProjectID{}
	for rows.Next() {
		var id string
		var project objectids.ProjectID
		if err := rows.Scan(&id, &project); err != nil {
			return nil, fmt.Errorf("pipelinetriggers: read the webhook directory: %w", err)
		}
		directory[id] = project
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pipelinetriggers: read the webhook directory: %w", err)
	}
	return directory, nil
}

// webhookSchemas lists the projects whose tenant schema has the webhook table.
func (h *Handler) webhookSchemas(ctx context.Context) ([]objectids.ProjectID, error) {
	rows, err := h.pool.Query(ctx, `
SELECT namespace.nspname
  FROM pg_namespace AS namespace
  JOIN pg_class AS relation
    ON relation.relnamespace = namespace.oid AND relation.relname = 'inbound_webhooks' AND relation.relkind = 'r'
 WHERE `+tenantschema.SQLIsSchema("namespace.nspname"))
	if err != nil {
		return nil, fmt.Errorf("pipelinetriggers: list the webhook schemas: %w", err)
	}
	defer rows.Close()
	var projects []objectids.ProjectID
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("pipelinetriggers: list the webhook schemas: %w", err)
		}
		text, ok := tenantschema.ProjectID(name)
		if !ok {
			// Not a project schema of this deployment: nothing here writes
			// it, so nothing here checks it.
			continue
		}
		project, err := objectids.ParseProjectID(text)
		if err != nil {
			continue
		}
		projects = append(projects, project)
	}
	return projects, rows.Err()
}

// readSchemaWebhooks lists the ids of the webhooks of one tenant schema.
func (h *Handler) readSchemaWebhooks(ctx context.Context, quotedSchema string) ([]string, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`SELECT id::text FROM %s.inbound_webhooks`, quotedSchema))
	if err != nil {
		return nil, fmt.Errorf("pipelinetriggers: read the webhooks of a project: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("pipelinetriggers: read the webhooks of a project: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pipelinetriggers: read the webhooks of a project: %w", err)
	}
	return ids, nil
}
