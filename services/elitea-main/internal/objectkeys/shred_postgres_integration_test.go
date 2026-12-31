package objectkeys

// The destruction of project keys against a real PostgreSQL (ADR-0063, issue
// 4522). Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

type recordingEvidence struct {
	mu     sync.Mutex
	shreds []Shred
	err    error
}

func (r *recordingEvidence) Record(_ context.Context, shred Shred) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.shreds = append(r.shreds, shred)
	return nil
}

func ledgerRows(t *testing.T, db *dbtest.Database, p objectids.ProjectID) (rows int, evidence int) {
	t.Helper()
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT count(*), count(evidence_at) FROM elitea_storage.key_shreds WHERE project_guid = $1`, p).Scan(&rows, &evidence))
	return rows, evidence
}

func TestShredDestroysTheKeysOfADeletedProjectOnceAndRecordsIt(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	_, err := replica(t, db.Pool, legacyRing()).ForWrite(ctx, p)
	require.NoError(t, err)
	evidence := &recordingEvidence{}
	shredder, err := NewShredder(db.Pool, evidence, DefaultTTL)
	require.NoError(t, err)

	// The project still has a row: nothing is destroyed. A restored project, or
	// one made again under the same id, keeps its key.
	destroyed, recorded, err := shredder.ShredProject(ctx, p)
	require.NoError(t, err)
	require.Zero(t, destroyed)
	require.Zero(t, recorded)
	require.Equal(t, 1, countKeys(t, db.Pool, p))

	db.Exec(t, `DELETE FROM centry.project WHERE id = $1`, p)
	require.Equal(t, 1, countKeys(t, db.Pool, p), "the key outlives the project row")

	destroyed, recorded, err = shredder.ShredProject(ctx, p)
	require.NoError(t, err)
	require.Equal(t, 1, destroyed)
	require.Equal(t, 1, recorded)
	require.Zero(t, countKeys(t, db.Pool, p))
	require.Len(t, evidence.shreds, 1)
	require.Equal(t, []int32{1}, evidence.shreds[0].Versions)
	rows, marked := ledgerRows(t, db, p)
	require.Equal(t, 1, rows)
	require.Equal(t, 1, marked)

	// Repeatable: nothing more happens, and no second record is written.
	destroyed, recorded, err = shredder.ShredProject(ctx, p)
	require.NoError(t, err)
	require.Zero(t, destroyed+recorded)
	require.Len(t, evidence.shreds, 1)
	rows, _ = ledgerRows(t, db, p)
	require.Equal(t, 1, rows)
}

func TestShredWritesNoRecordForAProjectThatNeverHadAKey(t *testing.T) {
	db := dbtest.New(t)
	p := db.CreateProject(t, project(1), "")
	db.Exec(t, `DELETE FROM centry.project WHERE id = $1`, p)
	shredder, err := NewShredder(db.Pool, &recordingEvidence{}, DefaultTTL)
	require.NoError(t, err)
	destroyed, recorded, err := shredder.ShredProject(context.Background(), p)
	require.NoError(t, err)
	require.Zero(t, destroyed+recorded)
	rows, _ := ledgerRows(t, db, p)
	require.Zero(t, rows)
}

// A crash between the destruction and the record: the keys are gone, the row says
// the record is owed, and the next call writes it, once.
func TestShredMakesGoodARecordThatWasOwed(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	_, err := replica(t, db.Pool, legacyRing()).ForWrite(ctx, p)
	require.NoError(t, err)
	db.Exec(t, `DELETE FROM centry.project WHERE id = $1`, p)
	evidence := &recordingEvidence{err: errors.New("the bucket is down")}
	shredder, err := NewShredder(db.Pool, evidence, DefaultTTL)
	require.NoError(t, err)

	destroyed, _, err := shredder.ShredProject(ctx, p)
	require.Error(t, err)
	require.Equal(t, 1, destroyed, "the keys are destroyed before the record is tried")
	require.Zero(t, countKeys(t, db.Pool, p))
	rows, marked := ledgerRows(t, db, p)
	require.Equal(t, 1, rows)
	require.Zero(t, marked)

	evidence.err = nil
	destroyed, recorded, err := shredder.ShredProject(ctx, p)
	require.NoError(t, err)
	require.Zero(t, destroyed)
	require.Equal(t, 1, recorded)
	require.Len(t, evidence.shreds, 1)
	_, marked = ledgerRows(t, db, p)
	require.Equal(t, 1, marked)
}

func TestFinishSettledWaitsForTheCacheTimeAndTheRecord(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	_, err := replica(t, db.Pool, legacyRing()).ForWrite(ctx, p)
	require.NoError(t, err)
	db.Exec(t, `DELETE FROM centry.project WHERE id = $1`, p)
	shredder, err := NewShredder(db.Pool, &recordingEvidence{}, DefaultTTL)
	require.NoError(t, err)
	_, _, err = shredder.ShredProject(ctx, p)
	require.NoError(t, err)

	finished, err := shredder.FinishSettled(ctx)
	require.NoError(t, err)
	require.Zero(t, finished, "a process may still hold the key")

	db.Exec(t, `UPDATE elitea_storage.key_shreds SET shredded_at = shredded_at - make_interval(secs => $1::float8) WHERE project_guid = $2`,
		(DefaultTTL + 2*time.Minute).Seconds(), p)
	finished, err = shredder.FinishSettled(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, finished)
	var done bool
	require.NoError(t, db.Pool.QueryRow(ctx, `SELECT finished_at IS NOT NULL FROM elitea_storage.key_shreds WHERE project_guid = $1`, p).Scan(&done))
	require.True(t, done)
	finished, err = shredder.FinishSettled(ctx)
	require.NoError(t, err)
	require.Zero(t, finished)
}
