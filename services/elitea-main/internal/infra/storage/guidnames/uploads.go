package guidnames

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// UploadsClosedAt is the moment after which no upload address that a server gave
// out before lastWriterStopped can still be used: the address lives
// storage.UploadGrantTTL, and margin is added for a clock that is a little off.
//
// An old server does not record the addresses it gives out (uploads_until is
// written only by the wrapper), so the upgrade cannot ask which are open. It
// waits until this moment, and only a pass that starts after it proves that the
// two names are equal (Status.EqualSince).
func UploadsClosedAt(lastWriterStopped time.Time, margin time.Duration) time.Time {
	return lastWriterStopped.Add(storage.UploadGrantTTL + margin)
}

// WaitUntil waits until the clock reaches t and says so in its own line, so the
// window table shows what the time was spent on. It returns at once when t has
// passed, and with the cause of the context when that ends first.
func WaitUntil(ctx context.Context, logger *slog.Logger, now func() time.Time, t time.Time) error {
	left := t.Sub(now())
	if left <= 0 {
		return nil
	}
	logger.InfoContext(ctx, "stored objects: waiting for the upload addresses that the old servers gave out to expire",
		"until", t.UTC().Format(time.RFC3339), "seconds", int64(left.Seconds()))
	timer := time.NewTimer(left)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-timer.C:
			if rest := t.Sub(now()); rest > 0 {
				timer.Reset(rest) // a clock that was set back
				continue
			}
			return nil
		}
	}
}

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
		ref, err := storage.NewProjectRef(fmt.Sprint(id))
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
