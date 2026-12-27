package assistantproject

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ensureLockKey keys the advisory lock the bootstrap serialises on ("ADMASST").
const ensureLockKey int64 = 0x0ADA5517

// Provisioner makes and removes the project. The platform's project pipeline
// satisfies it through an adapter. ProvisionHidden writes the marker row in the
// transaction that inserts the project (Request.Hidden), so a project it
// started is hidden even when it stops half way; Remove is the pipeline's own
// removal of such a project.
type Provisioner interface {
	ProvisionHidden(ctx context.Context, name string, owner objectids.UserID) (objectids.ProjectID, error)
	Remove(ctx context.Context, project objectids.ProjectID) error
}

// ErrHalfMadeProjectRemains is returned when the removal of the project of an
// interrupted start reported success and the marker is still in place.
var ErrHalfMadeProjectRemains = errors.New("assistantproject: the half-made project is still there after its removal")

// ErrNoProvisioner is returned when no pipeline is configured.
var ErrNoProvisioner = errors.New("assistantproject: no project provisioner configured")

// Ensure returns the READY hidden project, creating it the first time. N replicas
// that call it together create ONE project: the bootstrap holds an advisory
// transaction lock and re-reads the singleton inside it. It never cancels
// with its caller: provisioning is many statements over several connections
// and a half-made project is the failure the lock exists to prevent.
func Ensure(ctx context.Context, pool *pgxpool.Pool, provisioner Provisioner) (objectids.ProjectID, error) {
	if id, ok, err := ID(ctx, pool); err != nil || ok {
		return id, err
	}
	if provisioner == nil {
		return objectids.ProjectID{}, ErrNoProvisioner
	}
	ctx = context.WithoutCancel(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return objectids.ProjectID{}, fmt.Errorf("assistantproject: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, ensureLockKey); err != nil {
		return objectids.ProjectID{}, fmt.Errorf("assistantproject: lock: %w", err)
	}
	// Re-read INSIDE the lock: the replica that waited must see the winner's row.
	if id, ok, err := ID(ctx, tx); err != nil || ok {
		return id, err
	}
	// A project of an interrupted start: hidden already, never ready. It is
	// removed by the pipeline's own removal and made again, so the deployment
	// never holds two.
	if half, ok, err := Pending(ctx, tx); err != nil {
		return objectids.ProjectID{}, err
	} else if ok {
		if err := provisioner.Remove(ctx, half); err != nil {
			return objectids.ProjectID{}, fmt.Errorf("assistantproject: remove the half-made project: %w", err)
		}
		// The removal commits on its own connection, so this read sees it. A
		// marker that is still there means the project was not removed (a
		// pipeline that found nothing to do): the insert of the next project
		// would then hit the singleton key and say nothing of why.
		if left, ok, err := Pending(ctx, tx); err != nil {
			return objectids.ProjectID{}, err
		} else if ok {
			return objectids.ProjectID{}, fmt.Errorf("%w: project %s", ErrHalfMadeProjectRemains, left)
		}
	}
	owner, err := systemUser(ctx, pool)
	if err != nil {
		return objectids.ProjectID{}, err
	}
	created, err := provisioner.ProvisionHidden(ctx, Name, owner)
	if err != nil {
		return objectids.ProjectID{}, fmt.Errorf("assistantproject: provision: %w", err)
	}
	if err := MarkReady(ctx, pool, created); err != nil {
		return objectids.ProjectID{}, err
	}
	return created, nil
}

// systemUser resolves the platform system identity that owns the project,
// creating it when the deployment has none (the same race-free upsert the
// support assistant uses).
func systemUser(ctx context.Context, pool *pgxpool.Pool) (objectids.UserID, error) {
	var id objectids.UserID
	err := pool.QueryRow(ctx, `
WITH created AS (
    INSERT INTO public.auth_core__user (email, name)
    VALUES ($1, $2)
    ON CONFLICT (email) DO NOTHING
    RETURNING id
)
SELECT id FROM created
UNION ALL
SELECT id FROM public.auth_core__user WHERE email = $1
LIMIT 1`, SystemUserEmail, "System").Scan(&id)
	if err != nil {
		return objectids.UserID{}, fmt.Errorf("assistantproject: resolve the system user: %w", err)
	}
	return id, nil
}
