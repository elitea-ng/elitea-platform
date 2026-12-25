package repos

// The Inventory auto-refresh poller's two stores (issue 4213): the tenant
// side, which reads the Inventory toolkits and writes the one display note a
// source's row shows, and the shared side, the poller's memory per source.
// No credential, token or repository content passes through either.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

// maxRefreshToolkitsPerProject bounds the Inventory toolkits one project's
// scan reads.
const maxRefreshToolkitsPerProject = 256

// InventoryRefreshRepository implements inventoryrefresh.Catalog and Store.
type InventoryRefreshRepository struct {
	pool     *pgxpool.Pool
	projects projectStore
}

// NewInventoryRefreshRepository builds the repository.
func NewInventoryRefreshRepository(pool *pgxpool.Pool) (*InventoryRefreshRepository, error) {
	if pool == nil {
		return nil, errors.New("inventory refresh database is required")
	}
	projects, err := newPostgresProjectStore(pool)
	if err != nil {
		return nil, err
	}
	return &InventoryRefreshRepository{pool: pool, projects: projects}, nil
}

var (
	_ refreshapp.Catalog    = (*InventoryRefreshRepository)(nil)
	_ refreshapp.Store      = (*InventoryRefreshRepository)(nil)
	_ refreshapp.GrantStore = (*InventoryRefreshRepository)(nil)
)

// Projects lists the projects whose schemas exist, after one, in order.
func (r *InventoryRefreshRepository) Projects(ctx context.Context, after objectids.ProjectID, limit int) ([]objectids.ProjectID, error) {
	if limit <= 0 || limit > 1024 {
		return nil, errors.New("inventory refresh: invalid project page")
	}
	rows, err := r.pool.Query(ctx, `
SELECT id FROM centry.project WHERE create_success IS TRUE AND id > $1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[objectids.ProjectID])
}

// Enabled lists the sources of one project whose auto_refresh is on.
func (r *InventoryRefreshRepository) Enabled(ctx context.Context, project objectids.ProjectID) ([]refreshapp.Key, error) {
	var keys []refreshapp.Key
	err := r.projects.WithinProjectTx(ctx, project, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			// The text prefilter keeps the parse to toolkits that mention the
			// key at all; the parse is what decides.
			rows, err := tx.Query(ctx, `
SELECT id, settings::text FROM elitea_tools
WHERE type = 'inventory' AND settings::text LIKE '%auto_refresh%'
ORDER BY created_at, id LIMIT $1`, maxRefreshToolkitsPerProject)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id objectids.ToolkitID
				var raw string
				if err := rows.Scan(&id, &raw); err != nil {
					return err
				}
				for _, setting := range refreshapp.ParseSettings(decodeSettings(raw)) {
					if len(keys) >= refreshapp.MaxSourcesPerProject {
						// One project follows at most this many sources, so it
						// cannot crowd the others out of a pass.
						return rows.Err()
					}
					keys = append(keys, refreshapp.Key{ProjectID: project, ToolkitID: id, SourceID: setting.SourceID})
				}
			}
			return rows.Err()
		})
	if err != nil {
		return nil, fmt.Errorf("list auto-refresh sources: %w", err)
	}
	return keys, nil
}

// Source reads one source's toolkit entry now, with the person who confirmed
// it. The person comes from the table the toolkit handler writes from the
// authenticated principal (inventory_refresh_grants), never from the settings,
// which a client writes, and never from the toolkit's author. A source whose
// scope is not the one the person confirmed is read as not confirmed.
// found is false when the project or the toolkit is gone; a source that is
// not switched on is found with Enabled false.
func (r *InventoryRefreshRepository) Source(ctx context.Context, key refreshapp.Key) (refreshapp.Source, bool, error) {
	var exists bool
	if err := r.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1 AND create_success IS TRUE)`, key.ProjectID).Scan(&exists); err != nil {
		return refreshapp.Source{}, false, fmt.Errorf("read project: %w", err)
	}
	if !exists {
		return refreshapp.Source{}, false, nil
	}
	var found refreshapp.Source
	var ok bool
	err := r.projects.WithinProjectTx(ctx, key.ProjectID, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			var raw string
			err := tx.QueryRow(ctx, `SELECT settings::text FROM elitea_tools WHERE id = $1 AND type = 'inventory'`, key.ToolkitID).Scan(&raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			settings := decodeSettings(raw)
			ok = true
			found = refreshapp.Source{Key: key, Settings: settings}
			for _, setting := range refreshapp.ParseSettings(settings) {
				if setting.SourceID == key.SourceID {
					found.Enabled, found.Branch, found.MinInterval = true, setting.Branch, setting.MinInterval
				}
			}
			return nil
		})
	if err != nil {
		return refreshapp.Source{}, false, fmt.Errorf("read auto-refresh source: %w", err)
	}
	if !ok || !found.Enabled {
		return found, ok, nil
	}
	grant, held, err := r.Grant(ctx, key)
	if err != nil {
		return refreshapp.Source{}, false, err
	}
	if held && grant.ScopeHash == refreshapp.ScopeHash(found.Settings, key.SourceID) {
		found.ActorUserID, found.Fingerprint, found.ScopeHash, found.Confirmed = grant.ActorUserID, grant.Fingerprint, grant.ScopeHash, true
	}
	return found, true, nil
}

// Grant reads the confirmation of one source.
func (r *InventoryRefreshRepository) Grant(ctx context.Context, key refreshapp.Key) (refreshapp.Grant, bool, error) {
	var grant refreshapp.Grant
	var actor string
	err := r.pool.QueryRow(ctx, `
SELECT actor_user_id, scope_hash, source_fingerprint, enabled_at FROM elitea_runtime.inventory_refresh_grants
WHERE project_id = $1 AND toolkit_id = $2 AND source_id = $3`,
		key.ProjectID.String(), key.ToolkitID.String(), key.SourceID.String()).Scan(&actor, &grant.ScopeHash, &grant.Fingerprint, &grant.EnabledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return refreshapp.Grant{}, false, nil
	}
	if err != nil {
		return refreshapp.Grant{}, false, fmt.Errorf("read inventory refresh grant: %w", err)
	}
	owner, ok := objectids.Param[objectids.UserID](actor)
	if !ok {
		return refreshapp.Grant{}, false, errors.New("read inventory refresh grant: the grant names no person")
	}
	grant.Key, grant.ActorUserID = key, owner
	return grant, true, nil
}

// Put records a confirmation.
func (r *InventoryRefreshRepository) Put(ctx context.Context, grant refreshapp.Grant) error {
	_, err := r.pool.Exec(ctx, `
INSERT INTO elitea_runtime.inventory_refresh_grants (project_id, toolkit_id, source_id, actor_user_id, scope_hash, source_fingerprint, enabled_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (project_id, toolkit_id, source_id) DO UPDATE
SET actor_user_id = EXCLUDED.actor_user_id, scope_hash = EXCLUDED.scope_hash,
    source_fingerprint = EXCLUDED.source_fingerprint, enabled_at = EXCLUDED.enabled_at`,
		grant.Key.ProjectID.String(), grant.Key.ToolkitID.String(), grant.Key.SourceID.String(), grant.ActorUserID.String(),
		grant.ScopeHash, grant.Fingerprint, grant.EnabledAt.UTC())
	if err != nil {
		return fmt.Errorf("record inventory refresh grant: %w", err)
	}
	return nil
}

// Keep deletes the grants of the toolkit's sources that are not in keep.
func (r *InventoryRefreshRepository) Keep(ctx context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID, keep []objectids.ToolkitID) error {
	kept := make([]string, 0, len(keep))
	for _, id := range keep {
		kept = append(kept, id.String())
	}
	_, err := r.pool.Exec(ctx, `
DELETE FROM elitea_runtime.inventory_refresh_grants
WHERE project_id = $1 AND toolkit_id = $2 AND NOT (source_id = ANY($3::text[]))`,
		project.String(), toolkit.String(), kept)
	if err != nil {
		return fmt.Errorf("forget inventory refresh grants: %w", err)
	}
	return nil
}

// SourceRow reads a toolkit's type and stored settings, for the fingerprint.
func (r *InventoryRefreshRepository) SourceRow(ctx context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID) (string, map[string]any, bool, error) {
	var toolkitType string
	var settings map[string]any
	var found bool
	err := r.projects.WithinProjectTx(ctx, project, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			var raw string
			err := tx.QueryRow(ctx, `SELECT type, settings::text FROM elitea_tools WHERE id = $1`, toolkit).Scan(&toolkitType, &raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			settings, found = decodeSettings(raw), true
			return nil
		})
	if err != nil {
		return "", nil, false, fmt.Errorf("read source toolkit row: %w", err)
	}
	return toolkitType, settings, found, nil
}

// Note writes what the source's row shows (`auto_refresh_reason`,
// `auto_refresh_checked_at`) into the source's `source_configs` entry, as one
// targeted update that touches no other key and none of the toolkit's
// metadata. A source whose entry is gone is left alone.
func (r *InventoryRefreshRepository) Note(ctx context.Context, key refreshapp.Key, outcome string, at time.Time) error {
	id := key.SourceID.String()
	return r.projects.WithinProjectTx(ctx, key.ProjectID, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx sqlExecutor) error {
		_, err := tx.Exec(ctx, `
UPDATE elitea_tools SET settings = jsonb_set(jsonb_set(settings,
        ARRAY['source_configs', $2::text, 'auto_refresh_reason'], to_jsonb($3::text), true),
        ARRAY['source_configs', $2::text, 'auto_refresh_checked_at'], to_jsonb($4::text), true)
WHERE id = $1 AND type = 'inventory'
  AND jsonb_typeof(settings #> ARRAY['source_configs', $2::text]) = 'object'`,
			key.ToolkitID, id, outcome, at.UTC().Format(time.RFC3339))
		return err
	})
}

func decodeSettings(raw string) map[string]any {
	var settings map[string]any
	if json.Unmarshal([]byte(raw), &settings) != nil || settings == nil {
		return map[string]any{}
	}
	return settings
}

// ReadBudget reads one credential's shared rate budget.
func (r *InventoryRefreshRepository) ReadBudget(ctx context.Context, credentialKey string) (externalwait.Budget, error) {
	return readRateBudget(ctx, r.pool, credentialKey)
}
