package repos

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Without the erasure a deleted person stays named in the jobs, the archives and
// the passphrase attempts of the project backups.
func TestEraseProjectBackupPeopleRemovesTheNameAndKeepsTheJob(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(1)
	gone, kept := objectids.UserIDFromTestNumber(990201), objectids.UserIDFromTestNumber(990202)
	_, err := pool.Exec(ctx, `DELETE FROM centry.project_backup_jobs WHERE created_by IN ($1, $2)`, gone, kept)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM centry.project_backup_attempts WHERE person IN ($1, $2)`, gone, kept)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO centry.project_backup_jobs (project_guid, kind, state, created_by) VALUES
		($1, 'backup', 'succeeded', $2), ($1, 'backup', 'succeeded', $3)`, project, gone, kept)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO centry.project_backup_attempts (person) VALUES ($1), ($2)`, gone, kept)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM centry.project_backup_jobs WHERE created_by IN ($1, $2, $3)`, gone, kept, nobodyUUID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM centry.project_backup_attempts WHERE person IN ($1, $2)`, gone, kept)
	})

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = EraseProjectBackupPeople(ctx, tx, []objectids.UserID{gone})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	var named, left, attempts, keptAttempts int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_jobs WHERE created_by = $1`, gone).Scan(&named))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_jobs WHERE created_by = $1`, kept).Scan(&left))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_attempts WHERE person = $1`, gone).Scan(&attempts))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_attempts WHERE person = $1`, kept).Scan(&keptAttempts))
	require.Zero(t, named, "the deleted person is still named in a job")
	require.Equal(t, 1, left, "the job of another person was changed")
	require.Zero(t, attempts, "the attempts of the deleted person stay")
	require.Equal(t, 1, keptAttempts)
}
