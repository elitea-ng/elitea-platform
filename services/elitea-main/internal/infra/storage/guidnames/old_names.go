package guidnames

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// The clean-up after the upgrade (ADR-0068, story 28). Both functions work on a
// store that is NOT wrapped: they delete under one name and never touch the
// other.

// RemovedOld says what RemoveOldNames did.
type RemovedOld struct {
	Projects int
	Objects  int64
}

// RemoveOldNames deletes the objects that are still under the old project
// number, for every project that the state table lists for the store, and then
// drops the three state tables. It is the step that the migration 0408 names.
//
// A project is only touched when the upgrade proved its two names equal: the row
// has a clean comparison and no failure. A write after the switch goes under the
// GUID name only, so the lists cannot be compared again now; the proof that the
// upgrade recorded is the one that counts. A project without that proof stops the
// step, and nothing of it is deleted. The tables are dropped only when every
// project was done.
func RemoveOldNames(ctx context.Context, pool *pgxpool.Pool, raw storage.ObjectStore, cfg storage.Config, logger *slog.Logger) (RemovedOld, error) {
	if logger == nil {
		logger = slog.Default()
	}
	var done RemovedOld
	set := NewSet(pool, ModeOff, logger)
	one := &store{ObjectStore: raw, set: set, name: storeName(cfg), keyPrefix: cfg.KeyPrefix, countRunes: cfg.Backend == "azure"}
	rows, err := pool.Query(ctx, `
SELECT project_id, guid, clean_started_at IS NOT NULL AND failed = 0 AND last_error = ''
  FROM elitea_storage.guid_projects WHERE store = $1 ORDER BY project_id`, one.name)
	if err != nil {
		if isUndefinedTable(err) {
			return done, nil // the tables are gone: an earlier run finished the step
		}
		return done, fmt.Errorf("guid copies: list the projects: %w", err)
	}
	type row struct {
		id    int64
		guid  uuid.UUID
		clean bool
	}
	projects, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var p row
		return p, r.Scan(&p.id, &p.guid, &p.clean)
	})
	if err != nil {
		if isUndefinedTable(err) {
			return done, nil // pgx reports a missing table while the rows are read
		}
		return done, fmt.Errorf("guid copies: list the projects: %w", err)
	}
	for _, p := range projects {
		if !p.clean {
			return done, fmt.Errorf("guid copies: project %d has no clean comparison of its two names from the upgrade: its old names stay until a person looks at it", p.id)
		}
	}
	for _, p := range projects {
		old, err := storage.NewPreSwitchProjectRef(fmt.Sprint(p.id))
		if err != nil {
			return done, err
		}
		n, err := one.deleteAll(ctx, old)
		done.Objects += n
		if err != nil {
			return done, fmt.Errorf("remove the old names of project %d: %w", p.id, err)
		}
		done.Projects++
		logger.InfoContext(ctx, "stored objects: the old names of a project are removed", "store", one.name, "objects", n)
	}
	return done, nil
}

// DropState drops the three state tables of the copy. Call it when every store
// is done: the tables say which numbers hold old names.
func DropState(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS elitea_storage.guid_copies, elitea_storage.guid_projects, elitea_storage.guid_stores`); err != nil {
		return fmt.Errorf("guid copies: drop the state tables: %w", err)
	}
	return nil
}

// RemoveAbandoned deletes the objects under project GUIDs that belong to no
// project: copies that an upgrade that never finished made. keep holds the GUIDs
// that a project uses. It answers the number of objects deleted.
func RemoveAbandoned(ctx context.Context, pool *pgxpool.Pool, raw storage.ObjectStore, cfg storage.Config, prefixes []uuid.UUID, keep map[uuid.UUID]bool, logger *slog.Logger) (int64, error) {
	if logger == nil {
		logger = slog.Default()
	}
	set := NewSet(pool, ModeOff, logger)
	one := &store{ObjectStore: raw, set: set, name: storeName(cfg), keyPrefix: cfg.KeyPrefix, countRunes: cfg.Backend == "azure"}
	base, err := storage.NewPreSwitchProjectRef("1")
	if err != nil {
		return 0, err
	}
	var total int64
	for _, guid := range prefixes {
		if keep[guid] {
			continue
		}
		n, err := one.deleteAll(ctx, base.WithProjectGUID(guid))
		total += n
		if err != nil {
			return total, fmt.Errorf("remove the objects of an upgrade that did not finish: %w", err)
		}
		if n > 0 {
			logger.InfoContext(ctx, "stored objects: copies of an upgrade that did not finish are removed", "store", one.name, "objects", n)
		}
	}
	return total, nil
}
