package assistantproject_test

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/projectaccess"
)

// fakePipeline stands for the project pipeline: ProvisionHidden writes the
// project row and its marker in ONE transaction, as the real step does, and can
// stop right after, as a process that dies does.
type fakePipeline struct {
	pool    *pgxpool.Pool
	stopped bool
	removed []objectids.ProjectID
	owner   objectids.UserID
	// keep makes Remove report success and remove nothing, as a pipeline does
	// that found nothing to do.
	keep bool
}

func (f *fakePipeline) ProvisionHidden(ctx context.Context, name string, owner objectids.UserID) (objectids.ProjectID, error) {
	id, err := objectids.ParseProjectID(uuid.NewString())
	if err != nil {
		return objectids.ProjectID{}, err
	}
	f.owner = owner
	err = pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO centry.project (id, name, owner_id, plugins, create_success, keycloak_groups)
VALUES ($1, $2, $3, '{}', false, '{}')`, id, name, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO `+assistantproject.Table+` (singleton, project_guid) VALUES (true, $1)`, id)
		return err
	})
	if err != nil {
		return objectids.ProjectID{}, err
	}
	if f.stopped {
		return objectids.ProjectID{}, errors.New("the process died after the project row")
	}
	return id, nil
}

func (f *fakePipeline) Remove(ctx context.Context, project objectids.ProjectID) error {
	f.removed = append(f.removed, project)
	if f.keep {
		return nil
	}
	_, err := f.pool.Exec(ctx, `DELETE FROM centry.project WHERE id = $1`, project)
	return err
}

func count(t *testing.T, pool *pgxpool.Pool, name string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM centry.project WHERE name = $1`, name).Scan(&n))
	return n
}

// An interrupted first start leaves a project that is hidden and opened by
// nobody, and the next start leaves exactly one project.
func TestAnInterruptedFirstStartIsHiddenAndTheNextStartLeavesOneProject(t *testing.T) {
	pool := dbtest.New(t).Pool
	ctx := t.Context()
	pipeline := &fakePipeline{pool: pool, stopped: true}

	_, err := assistantproject.Ensure(ctx, pool, pipeline)
	require.Error(t, err)
	half, ok, err := assistantproject.Pending(ctx, pool)
	require.NoError(t, err)
	require.True(t, ok, "the half-made project is named by its marker")
	_, ready, err := assistantproject.ID(ctx, pool)
	require.NoError(t, err)
	require.False(t, ready, "a half-made project is not one a turn may run in")
	hidden, err := assistantproject.IsHidden(ctx, pool, half)
	require.NoError(t, err)
	require.True(t, hidden)

	var super objectids.UserID
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'super') RETURNING id`,
		"half-"+uuid.NewString()+"@autotest.local").Scan(&super))
	_, err = pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = 'super_admin' AND mode = 'administration'`, super)
	require.NoError(t, err)
	var passes bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT `+projectaccess.Membership(1, 2), half, super).Scan(&passes))
	require.False(t, passes, "a super_admin opened the half-made hidden project")

	pipeline.stopped = false
	id, err := assistantproject.Ensure(ctx, pool, pipeline)
	require.NoError(t, err)
	require.Equal(t, []objectids.ProjectID{half}, pipeline.removed, "the half-made project is removed by the pipeline")
	require.NotEqual(t, half, id)
	require.Equal(t, 1, count(t, pool, assistantproject.Name), "exactly one project")
	got, ready, err := assistantproject.ID(ctx, pool)
	require.NoError(t, err)
	require.True(t, ready)
	require.Equal(t, id, got)

	// A later start finds it ready and makes nothing.
	again, err := assistantproject.Ensure(ctx, pool, pipeline)
	require.NoError(t, err)
	require.Equal(t, id, again)
	require.Equal(t, 1, count(t, pool, assistantproject.Name))
}

// The removal of a half-made project is finished before the next one is
// inserted: when the pipeline says it removed it and the marker is still there,
// the start says so, and does not run into the singleton key.
func TestARemovalThatLeavesTheMarkerIsReportedAndNotMetAsASingletonConflict(t *testing.T) {
	pool := dbtest.New(t).Pool
	ctx := t.Context()
	pipeline := &fakePipeline{pool: pool, stopped: true}
	_, err := assistantproject.Ensure(ctx, pool, pipeline)
	require.Error(t, err)

	pipeline.stopped, pipeline.keep = false, true
	_, err = assistantproject.Ensure(ctx, pool, pipeline)
	require.ErrorIs(t, err, assistantproject.ErrHalfMadeProjectRemains)
	require.Equal(t, 1, count(t, pool, assistantproject.Name), "nothing was inserted beside the half-made project")

	// With a removal that works, the next start makes the one project.
	pipeline.keep = false
	_, err = assistantproject.Ensure(ctx, pool, pipeline)
	require.NoError(t, err)
	require.Equal(t, 1, count(t, pool, assistantproject.Name))
}
