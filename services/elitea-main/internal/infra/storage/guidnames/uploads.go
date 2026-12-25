package guidnames

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// Project is a project's number and the GUID it has now.
type Project struct {
	ID   int64
	GUID uuid.UUID
}

// Projects lists the projects of the database, by number. It reads the number
// and the GUID, which both exist until the conversion removes the number.
func Projects(ctx context.Context, pool *pgxpool.Pool) ([]Project, error) {
	rows, err := pool.Query(ctx, `SELECT id::bigint, uuid FROM centry.project ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("guid copies: list the projects: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Project, error) {
		var p Project
		return p, row.Scan(&p.ID, &p.GUID)
	})
}

// ProjectNumbers lists the numbers of the projects. It reads the number only, so
// it works on a database from before the GUIDs.
func ProjectNumbers(ctx context.Context, pool *pgxpool.Pool) ([]int64, error) {
	rows, err := pool.Query(ctx, `SELECT id::bigint FROM centry.project ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("guid copies: list the project numbers: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// CountObjects counts the objects of the given projects in one physical store
// with a listing, and so tells the upgrade how large the pass is (A2). It only
// reads.
func CountObjects(ctx context.Context, raw storage.ObjectStore, cfg storage.Config, projects []int64) (int64, error) {
	one := &store{ObjectStore: raw, set: &Set{pageSize: 1000}, name: storeName(cfg), keyPrefix: cfg.KeyPrefix}
	var total int64
	for _, id := range projects {
		ref, err := storage.NewPreSwitchProjectRef(fmt.Sprint(id))
		if err != nil {
			return 0, err
		}
		list := &listing{store: one, project: ref}
		for {
			_, ok, err := list.next(ctx)
			if err != nil {
				return 0, fmt.Errorf("count the objects of project %d: %w", id, err)
			}
			if !ok {
				break
			}
			total++
		}
	}
	return total, nil
}
