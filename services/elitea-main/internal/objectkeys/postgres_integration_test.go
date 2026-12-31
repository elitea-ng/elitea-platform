package objectkeys

// The project keys against a real PostgreSQL with the shipped migrations
// (ADR-0063, issue 4515). Requires ELITEA_TEST_DATABASE_URL.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// replica is a store with its own cache, like one more elitea-main.
func replica(t testing.TB, pool *pgxpool.Pool, ring *vaultkey.Ring) *Store {
	t.Helper()
	store, err := New(pool, ProviderRing, ringRoot(t, ring), Options{})
	require.NoError(t, err)
	t.Cleanup(store.Close)
	return store
}

func legacyRing() *vaultkey.Ring { return vaultsealtest.Ring(vaultsealtest.Raw(1)) }

func countKeys(t testing.TB, pool *pgxpool.Pool, project objectids.ProjectID) (n int) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_storage.project_keys WHERE project_guid = $1`, project).Scan(&n))
	return n
}

// waitForALock waits until a session of the database waits for a lock.
func waitForALock(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waits bool
		err := pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
 WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waits)
		return err == nil && waits
	}, 30*time.Second, 10*time.Millisecond, "no session waits for a lock")
}

func TestReplicasThatWriteAtOnceShareOneKey(t *testing.T) {
	db := dbtest.New(t)
	const replicas = 8
	for round := range uint64(5) {
		p := db.CreateProject(t, project(100+round), "")
		keys := make([]*objcrypt.ProjectKey, replicas)
		start := make(chan struct{})
		var wait sync.WaitGroup
		for i := range replicas {
			store := replica(t, db.Pool, legacyRing())
			wait.Go(func() {
				<-start
				key, err := store.ForWrite(context.Background(), p)
				if err != nil {
					t.Error(err)
				}
				keys[i] = key
			})
		}
		close(start)
		wait.Wait()
		require.False(t, t.Failed())
		require.Equal(t, 1, countKeys(t, db.Pool, p))
		for _, key := range keys {
			require.EqualValues(t, 1, key.Ref().Version)
			require.True(t, same(t, keys[0], key), "every replica has the key that is stored")
		}
	}
}

// The insert of one replica is not committed yet when the other one inserts: the
// second waits, changes nothing, and reads the row of the first.
func TestAWaitingInsertTakesTheStoredKey(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	first := replica(t, db.Pool, legacyRing())
	tx, err := db.Pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	first.table = postgresTable{db: tx}
	won, err := first.ForWrite(ctx, p)
	require.NoError(t, err)

	type answer struct {
		key *objcrypt.ProjectKey
		err error
	}
	done := make(chan answer, 1)
	second := replica(t, db.Pool, legacyRing())
	go func() {
		key, err := second.ForWrite(ctx, p)
		done <- answer{key, err}
	}()
	waitForALock(t, db.Pool)
	require.NoError(t, tx.Commit(ctx))
	got := <-done
	require.NoError(t, got.err)
	require.True(t, same(t, won, got.key))
	require.Equal(t, 1, countKeys(t, db.Pool, p))
}

// afterFirstRead runs a function once, right after the first query was answered.
type afterFirstRead struct {
	DB
	once sync.Once
	do   func()
}

type hookedRow struct {
	pgx.Row
	db *afterFirstRead
}

func (d *afterFirstRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return hookedRow{d.DB.QueryRow(ctx, sql, args...), d}
}

func (r hookedRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	r.db.once.Do(r.db.do)
	return err
}

// Another replica stores the first key right after this one saw that there is
// none. That is no fault of the project: this replica uses the stored key.
func TestAKeyThatAppearsAfterTheFirstReadIsUsed(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	var won *objcrypt.ProjectKey
	store := replica(t, db.Pool, legacyRing())
	store.table = postgresTable{db: &afterFirstRead{DB: db.Pool, do: func() {
		var err error
		if won, err = replica(t, db.Pool, legacyRing()).ForWrite(ctx, p); err != nil {
			t.Error(err)
		}
	}}}
	got, err := store.ForWrite(ctx, p)
	require.NoError(t, err)
	require.True(t, same(t, won, got))
	require.Equal(t, 1, countKeys(t, db.Pool, p))
}

func TestAWriteThatRacesTheDeleteOfTheProjectMakesNoKey(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()

	t.Run("the delete is first", func(t *testing.T) {
		p := db.CreateProject(t, project(1), "")
		tx, err := db.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, `DELETE FROM centry.project WHERE id = $1`, p)
		require.NoError(t, err)
		store := replica(t, db.Pool, legacyRing())
		done := make(chan error, 1)
		go func() {
			_, err := store.ForWrite(ctx, p)
			done <- err
		}()
		waitForALock(t, db.Pool)
		require.NoError(t, tx.Commit(ctx))
		require.ErrorIs(t, <-done, ErrProjectGone)
		require.Zero(t, countKeys(t, db.Pool, p))
		_, err = store.ForWrite(ctx, p)
		require.ErrorIs(t, err, ErrProjectGone)
		_, err = store.ForRead(ctx, p, 1)
		require.ErrorIs(t, err, ErrProjectGone)
	})

	t.Run("the key is first", func(t *testing.T) {
		p := db.CreateProject(t, project(2), "")
		tx, err := db.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		store := replica(t, db.Pool, legacyRing())
		store.table = postgresTable{db: tx}
		_, err = store.ForWrite(ctx, p)
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() {
			_, err := db.Pool.Exec(ctx, `DELETE FROM centry.project WHERE id = $1`, p)
			done <- err
		}()
		waitForALock(t, db.Pool)
		require.NoError(t, tx.Commit(ctx))
		require.NoError(t, <-done)
		require.Equal(t, 1, countKeys(t, db.Pool, p), "the key stays until the last step of the delete destroys it")
		// A replica that has no cached key reads it from the table, and the table
		// answers nothing for a project that has no row. (A replica that cached
		// the key keeps serving it for the time of the cache, which is why the
		// last step of the delete is marked finished only after that time.)
		_, err = replica(t, db.Pool, legacyRing()).ForRead(ctx, p, 1)
		require.ErrorIs(t, err, ErrProjectGone, "and it cannot be read without its project")
	})
}

func TestAReadOfAnUnknownVersionMakesNoKey(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	store := replica(t, db.Pool, legacyRing())
	_, err := store.ForRead(ctx, p, 1)
	require.ErrorIs(t, err, ErrUnknownVersion)
	require.Zero(t, countKeys(t, db.Pool, p))
}

func TestARetiredKeyOpensAndDoesNotWrite(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	_, err := replica(t, db.Pool, legacyRing()).ForWrite(ctx, p)
	require.NoError(t, err)
	db.Exec(t, `UPDATE elitea_storage.project_keys SET state = 'retired', retired_at = now() WHERE project_guid = $1`, p)
	store := replica(t, db.Pool, legacyRing())
	_, err = store.ForRead(ctx, p, 1)
	require.NoError(t, err)
	// Also with the retired key in the cache, and no second key is made.
	_, err = store.ForWrite(ctx, p)
	require.ErrorIs(t, err, ErrNoActiveKey)
	require.Equal(t, 1, countKeys(t, db.Pool, p))
}

// The rotation of the ring moves the row, and an object that was written before
// it opens with a ring that has the new key only.
func TestTheRingRotationMovesTheKeyAndNoObject(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	key, err := replica(t, db.Pool, legacyRing()).ForWrite(ctx, p)
	require.NoError(t, err)
	plaintext := bytes.Repeat([]byte("private "), 20_000)
	var stored bytes.Buffer
	w, err := objcrypt.NewWriter(&stored, key, objcrypt.ClassArtifacts)
	require.NoError(t, err)
	_, err = w.Write(plaintext)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	// A row of another root is not the ring's to move.
	foreign := db.CreateProject(t, project(2), "")
	db.Exec(t, `INSERT INTO elitea_storage.project_keys (project_guid, version, state, provider, root_key_id, wrapped_kek)
VALUES ($1, 1, 'active', 'awskms', 'arn', '\x0102')`, foreign)

	both := vaultsealtest.Keys("k2", map[string][]byte{
		vaultkey.LegacyKeyID: vaultsealtest.Raw(1), "k2": vaultsealtest.Raw(2),
	})
	sealer, err := vaultseal.New(both, ProjectKeyLabel)
	require.NoError(t, err)
	totals, err := vaultseal.ResealTable(ctx, db.Pool, sealer, Table(), vaultseal.ResealOptions{BatchSize: 10})
	require.NoError(t, err)
	require.Zero(t, totals.Failed)
	var keyID, foreignID string
	var envelope []byte
	require.NoError(t, db.Pool.QueryRow(ctx, `SELECT root_key_id, wrapped_kek FROM elitea_storage.project_keys WHERE project_guid = $1`, p).Scan(&keyID, &envelope))
	require.Equal(t, "k2", keyID)
	require.Equal(t, "k2", vaultseal.KeyID(envelope))
	require.NoError(t, db.Pool.QueryRow(ctx, `SELECT root_key_id FROM elitea_storage.project_keys WHERE project_guid = $1`, foreign).Scan(&foreignID))
	require.Equal(t, "arn", foreignID)

	header, err := objcrypt.ParseHeader(stored.Bytes())
	require.NoError(t, err)
	after := replica(t, db.Pool, vaultsealtest.Keys("k2", map[string][]byte{"k2": vaultsealtest.Raw(2)}))
	moved, err := after.ForRead(ctx, header.KeyRef().Project, header.KeyRef().Version)
	require.NoError(t, err)
	object, err := objcrypt.Open(header, moved, p, objcrypt.ClassArtifacts)
	require.NoError(t, err)
	reader, err := object.NewReader(bytes.NewReader(stored.Bytes()[objcrypt.HeaderSize:]))
	require.NoError(t, err)
	got, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.True(t, bytes.Equal(plaintext, got))

	// Without the new key the refusal names the key id.
	_, err = replica(t, db.Pool, legacyRing()).ForRead(ctx, p, 1)
	var unknown *vaultkey.UnknownKeyIDError
	require.True(t, errors.As(err, &unknown))
}

func TestTheTablesHoldTheirRules(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	p := db.CreateProject(t, project(1), "")
	insert := func(version int, state, provider string, retired *time.Time) error {
		_, err := db.Pool.Exec(ctx, `INSERT INTO elitea_storage.project_keys
    (project_guid, version, state, provider, root_key_id, wrapped_kek, retired_at) VALUES ($1, $2, $3, $4, 'k', '\x01', $5)`,
			p, version, state, provider, retired)
		return err
	}
	refused := func(err error, constraint string) {
		t.Helper()
		var pg *pgconn.PgError
		require.ErrorAs(t, err, &pg)
		require.Equal(t, constraint, pg.ConstraintName)
	}
	now := time.Now()
	require.NoError(t, insert(1, "active", "ring", nil))
	refused(insert(2, "active", "ring", nil), "project_keys_one_active")
	refused(insert(1, "retired", "ring", &now), "project_keys_project_guid_version_key")
	refused(insert(2, "retired", "ring", nil), "project_keys_retired_at_check")
	refused(insert(0, "retired", "ring", &now), "project_keys_version_check")
	refused(insert(2, "retired", "other", &now), "project_keys_provider_check")
	require.NoError(t, insert(2, "retired", "transit", &now))

	// The record of destroyed keys outlives the project, and so does a key, until
	// the last step of the delete destroys it (shared 0463). The closed classes go
	// with the project.
	db.Exec(t, `INSERT INTO elitea_storage.key_shreds (project_guid, versions) VALUES ($1, '{1,2}')`, p)
	db.Exec(t, `INSERT INTO elitea_storage.closed_classes (project_guid, class) VALUES ($1, 'artifacts')`, p)
	db.Exec(t, `DELETE FROM centry.project WHERE id = $1`, p)
	var shreds, classes int
	require.NoError(t, db.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM elitea_storage.key_shreds WHERE project_guid = $1),
       (SELECT count(*) FROM elitea_storage.closed_classes WHERE project_guid = $1)`, p).Scan(&shreds, &classes))
	require.Equal(t, 1, shreds)
	require.Zero(t, classes)
	require.Equal(t, 2, countKeys(t, db.Pool, p))
}
