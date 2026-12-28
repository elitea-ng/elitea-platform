package guidnames

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

/* ── a bucket in memory ────────────────────────────────────────────────── */

type object struct {
	data     []byte
	modified time.Time
}

// memory is one physical bucket. Its names are the StorageKeys a real backend
// uses, and it lists them in byte order.
type memory struct {
	storage.ObjectStore // the methods no test uses

	mu      sync.Mutex
	objects map[string]object
	copies  int
	clock   time.Time
	// onCopy runs inside Copy, after the source was read and before the copy is
	// stored: the moment a concurrent write is dangerous.
	onCopy func(src storage.ObjectRef)
	// fail makes an operation on a name fail.
	fail     func(operation, name string) error
	noCopier bool
}

func newMemory() *memory {
	return &memory{objects: map[string]object{}, clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (m *memory) refuse(operation string, ref storage.ObjectRef) error {
	if len(ref.StorageKey("")) > maxNameLength {
		return errors.New("KeyTooLongError") // a real store refuses any request
	}
	if m.fail == nil {
		return nil
	}
	return m.fail(operation, ref.StorageKey(""))
}

func (m *memory) info(ref storage.ObjectRef, o object) storage.ObjectInfo {
	sum := sha256.Sum256(o.data)
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(o.data)), ETag: hex.EncodeToString(sum[:]), LastModified: o.modified}
}

func (m *memory) store(ref storage.ObjectRef, data []byte) storage.ObjectInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clock = m.clock.Add(time.Second)
	o := object{data: data, modified: m.clock}
	m.objects[ref.StorageKey("")] = o
	return m.info(ref, o)
}

func (m *memory) Put(_ context.Context, ref storage.ObjectRef, body io.Reader, _ storage.PutOptions) (storage.ObjectInfo, error) {
	if err := m.refuse("put", ref); err != nil {
		return storage.ObjectInfo{}, err
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	return m.store(ref, data), nil
}

func (m *memory) CompleteMultipart(_ context.Context, ref storage.ObjectRef, _ storage.UploadID, _ []storage.Part) (storage.ObjectInfo, error) {
	return m.store(ref, []byte("parts")), nil
}

func (m *memory) PresignPut(_ context.Context, ref storage.ObjectRef, _ time.Duration, _ storage.PutOptions) (string, error) {
	return "https://store.invalid/" + ref.StorageKey(""), nil
}

func (m *memory) Get(_ context.Context, ref storage.ObjectRef, _ *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[ref.StorageKey("")]
	if !ok {
		return nil, storage.ObjectInfo{}, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(o.data)), m.info(ref, o), nil
}

func (m *memory) Stat(_ context.Context, ref storage.ObjectRef) (storage.ObjectInfo, error) {
	if err := m.refuse("stat", ref); err != nil {
		return storage.ObjectInfo{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[ref.StorageKey("")]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return m.info(ref, o), nil
}

func (m *memory) Copy(_ context.Context, src, dst storage.ObjectRef) (storage.ObjectInfo, error) {
	if m.noCopier {
		return storage.ObjectInfo{}, storage.ErrNotSupported
	}
	if err := errors.Join(m.refuse("copy", src), m.refuse("copy to", dst)); err != nil {
		return storage.ObjectInfo{}, err
	}
	m.mu.Lock()
	o, ok := m.objects[src.StorageKey("")]
	hook := m.onCopy
	m.copies++
	m.mu.Unlock()
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	if hook != nil {
		hook(src)
	}
	return m.store(dst, o.data), nil
}

func (m *memory) Delete(_ context.Context, ref storage.ObjectRef) error {
	if err := m.refuse("delete", ref); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, ref.StorageKey(""))
	return nil
}

func (m *memory) DeleteBatch(ctx context.Context, refs []storage.ObjectRef) (storage.BatchResult, error) {
	var result storage.BatchResult
	for _, ref := range refs {
		if err := m.Delete(ctx, ref); err != nil {
			result.Failed = append(result.Failed, storage.BatchError{Key: ref.Key(), Err: err})
			continue
		}
		result.Deleted = append(result.Deleted, ref.Key())
	}
	return result, nil
}

func (m *memory) List(_ context.Context, q storage.ListQuery) (storage.ListPage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := q.Bucket.BucketPrefix("")
	var page storage.ListPage
	for _, name := range slices.Sorted(maps.Keys(m.objects)) {
		if !strings.HasPrefix(name, prefix) || name <= q.ContinuationToken {
			continue
		}
		if len(page.Objects) == int(q.MaxKeys) {
			page.IsTruncated = true
			break
		}
		page.Objects = append(page.Objects, m.info(q.Bucket.Named(strings.TrimPrefix(name, prefix)), m.objects[name]))
		page.NextContinuationToken = name
	}
	return page, nil
}

// lists answers the names and contents under the number and under the GUID.
func (m *memory) lists(project string, guid uuid.UUID) (map[string]string, map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, twins := map[string]string{}, map[string]string{}
	for name, o := range m.objects {
		if rest, ok := strings.CutPrefix(name, "p/"+project+"/"); ok {
			old[rest] = string(o.data)
		}
		if rest, ok := strings.CutPrefix(name, "p/"+guid.String()+"/"); ok {
			twins[rest] = string(o.data)
		}
	}
	return old, twins
}

/* ── the database ──────────────────────────────────────────────────────── */

var projectGUIDs = map[string]uuid.UUID{"7": uuid.New(), "8": uuid.New()}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the storage copy tests")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	name := fmt.Sprintf("elitea_guidnames_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	migration, err := platformmigrations.Files.ReadFile("shared/0408_storage_guid_copies.sql")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `CREATE SCHEMA centry; CREATE SCHEMA elitea_storage;
CREATE TABLE centry.project (id serial PRIMARY KEY, uuid uuid NOT NULL UNIQUE DEFAULT gen_random_uuid());`+string(migration))
	require.NoError(t, err)
	for id, guid := range projectGUIDs {
		_, err = pool.Exec(ctx, `INSERT INTO centry.project (id, uuid) VALUES ($1::text::int, $2)`, id, guid)
		require.NoError(t, err)
	}
	return pool
}

func open(t *testing.T, pool *pgxpool.Pool, inner storage.ObjectStore, mode Mode) (*Set, storage.ObjectStore) {
	t.Helper()
	set := NewSet(pool, mode, slog.New(slog.DiscardHandler))
	set.pageSize = 3 // several pages in every test
	wrapped, err := set.Wrap(context.Background(), inner, storage.Config{Backend: "s3", Container: "bucket"})
	require.NoError(t, err)
	return set, wrapped
}

func ref(t *testing.T, project, bucket, key string) storage.ObjectRef {
	t.Helper()
	r, err := storage.NewPreSwitchObjectRef(project, bucket, key)
	require.NoError(t, err)
	return r
}

func put(t *testing.T, s storage.ObjectStore, r storage.ObjectRef, data string) {
	t.Helper()
	_, err := s.Put(context.Background(), r, strings.NewReader(data), storage.PutOptions{ContentLength: int64(len(data))})
	require.NoError(t, err)
}

func requireEqualLists(t *testing.T, m *memory, want int) {
	t.Helper()
	total := 0
	for project, guid := range projectGUIDs {
		old, twins := m.lists(project, guid)
		require.Equal(t, old, twins, "project %s", project)
		total += len(old)
	}
	require.Equal(t, want, total)
}

func status(t *testing.T, pool *pgxpool.Pool) Status {
	t.Helper()
	s, err := ReadStatus(context.Background(), pool)
	require.NoError(t, err)
	return s
}

func seed(t *testing.T, m *memory) int {
	t.Helper()
	for i := range 10 {
		put(t, m, ref(t, "7", "docs", fmt.Sprintf("a/%02d.txt", i)), strconv.Itoa(i))
	}
	put(t, m, ref(t, "7", "docs-2", "x"), "x")
	put(t, m, ref(t, "8", "docs", "ünï code/+ %.txt"), "eight")
	return 12
}

/* ── tests ─────────────────────────────────────────────────────────────── */

func TestOffIsTheStoreItselfAndWritesNothing(t *testing.T) {
	pool, m := database(t), newMemory()
	set, s := open(t, pool, m, ModeOff)
	require.Same(t, m, s)
	put(t, s, ref(t, "7", "docs", "a"), "a")
	require.NoError(t, set.Pass(context.Background()))
	_, twins := m.lists("7", projectGUIDs["7"])
	require.Empty(t, twins)
	require.Empty(t, status(t, pool).Stores)
	require.False(t, status(t, pool).Equal)

	mode, err := ModeFromEnv(func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	require.Equal(t, ModeOff, mode)
	_, err = ModeFromEnv(func(string) (string, bool) { return "yes", true })
	require.Error(t, err)
}

func TestPassCopiesWhatExistsAndSaysWhenBothListsAreEqual(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seed(t, m)
	platform, err := storage.NewPlatformObjectRef("branding", "logo.svg")
	require.NoError(t, err)
	put(t, m, platform, "logo")
	set, _ := open(t, pool, m, ModeCopy)
	require.False(t, status(t, pool).Equal, "equal before the first pass")

	before := time.Now()
	require.NoError(t, set.Pass(context.Background()))
	requireEqualLists(t, m, n)
	require.Len(t, m.objects, 2*n+1, "the object of the platform has no copy")
	s := status(t, pool)
	require.True(t, s.Equal, "%+v", s)
	require.True(t, s.EqualSince(before))
	require.False(t, s.EqualSince(time.Now()))
	require.EqualValues(t, n, s.Stores[0].Objects)
	require.EqualValues(t, n, s.Stores[0].Copied)

	copies := m.copies
	require.NoError(t, set.Pass(context.Background()))
	require.Equal(t, copies, m.copies, "a second pass copied again")
}

func TestAStoreThatCannotCopySendsTheBytes(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seed(t, m)
	m.noCopier = true
	set, _ := open(t, pool, m, ModeCopy)
	require.NoError(t, set.Pass(context.Background()))
	requireEqualLists(t, m, n)
}

func TestARestartInTheMiddleGoesOnWhereItStopped(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seed(t, m)
	ctx, stop := context.WithCancel(context.Background())
	var once sync.Mutex
	seen := 0
	m.onCopy = func(storage.ObjectRef) {
		once.Lock()
		defer once.Unlock()
		if seen++; seen == 4 {
			stop() // the process ends here
		}
	}
	first, _ := open(t, pool, m, ModeCopy)
	require.Error(t, first.Pass(ctx))
	_, twins := m.lists("7", projectGUIDs["7"])
	require.Less(t, len(twins), 11)
	require.False(t, status(t, pool).Equal)

	m.onCopy = nil
	second, _ := open(t, pool, m, ModeCopy)
	second.pendingGrace = 0 // the marks of the dead process are old
	require.NoError(t, second.Pass(context.Background()))
	requireEqualLists(t, m, n)
	require.True(t, status(t, pool).Equal)
	require.Less(t, m.copies, 2*n, "the second pass started from zero")
}

// The exact moment: the pass has marked a name pending and is killed before it copies it (the hook of the
// fourth copy runs after the mark and before the write). The next instance starts seconds later, with the grace of a
// live platform still running on that mark.
func killedBetweenTheMarkAndTheCopy(t *testing.T) (*pgxpool.Pool, *memory, int) {
	t.Helper()
	pool, m := database(t), newMemory()
	n := seed(t, m)
	ctx, stop := context.WithCancel(context.Background())
	var once sync.Mutex
	seen := 0
	m.onCopy = func(storage.ObjectRef) {
		once.Lock()
		defer once.Unlock()
		if seen++; seen == 4 {
			stop()
		}
	}
	first, _ := open(t, pool, m, ModeCopy)
	require.Error(t, first.Pass(ctx))
	var pending int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_storage.guid_copies WHERE pending`).Scan(&pending))
	require.Positive(t, pending, "the kill left no mark pending: the test does not hit the moment it names")
	m.onCopy = nil
	return pool, m, n
}

// In the upgrade window every writer is proven stopped: the marks of the killed instance are settled at once, and
// the pass ends equal. Before, the resumed instance found them in grace, ended with names pending, and the window failed.
func TestAPassAfterTheWritersStoppedSettlesTheMarksOfAKilledInstanceAtOnce(t *testing.T) {
	pool, m, n := killedBetweenTheMarkAndTheCopy(t)
	second, _ := open(t, pool, m, ModeCopy) // the grace is the default: five minutes
	require.NoError(t, second.PassWith(context.Background(), PassOptions{WritersStopped: true}))
	requireEqualLists(t, m, n)
	s := status(t, pool)
	require.True(t, s.Equal)
	require.Zero(t, s.Stores[0].Pending)
}

// A live platform keeps the grace: a mark of a writer that may still be at work is not taken from it.
func TestAPassOfALivePlatformStillWaitsOutTheGraceOfAMark(t *testing.T) {
	pool, m, _ := killedBetweenTheMarkAndTheCopy(t)
	second, _ := open(t, pool, m, ModeCopy)
	require.NoError(t, second.Pass(context.Background()))
	s := status(t, pool)
	require.False(t, s.Equal, "a mark inside its grace was settled by a pass that was not told the writers stopped")
	require.Positive(t, s.Stores[0].Pending)
}

func TestWritesAndDeletesUseBothNames(t *testing.T) {
	pool, m := database(t), newMemory()
	_, s := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	a, b, c := ref(t, "7", "docs", "a"), ref(t, "7", "docs", "b"), ref(t, "8", "docs", "a")
	put(t, s, a, "one")
	put(t, s, a, "two")
	put(t, s, c, "other project, same key")
	_, err := storage.CopyObject(ctx, s, a, b)
	require.NoError(t, err)
	_, err = s.CompleteMultipart(ctx, ref(t, "7", "docs", "big"), "id", nil)
	require.NoError(t, err)
	requireEqualLists(t, m, 4)

	result, err := s.DeleteBatch(ctx, []storage.ObjectRef{a, c})
	require.NoError(t, err)
	require.Empty(t, result.Failed)
	require.Equal(t, []string{"a", "a"}, result.Deleted)
	require.NoError(t, s.Delete(ctx, b))
	requireEqualLists(t, m, 1)
	var rows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_storage.guid_copies`).Scan(&rows))
	require.Equal(t, 1, rows, "a deleted object left its name behind")
}

func TestADeleteThatLeavesTheCopyIsNotADelete(t *testing.T) {
	pool, m := database(t), newMemory()
	set, s := open(t, pool, m, ModeCopy)
	a := ref(t, "7", "docs", "a")
	put(t, s, a, "one")
	m.fail = func(operation, name string) error {
		if operation == "delete" && strings.Contains(name, projectGUIDs["7"].String()) {
			return errors.New("refused")
		}
		return nil
	}
	require.ErrorContains(t, s.Delete(context.Background(), a), "refused")
	require.False(t, status(t, pool).Equal)
	m.fail = nil
	set.pendingGrace = 0
	require.NoError(t, set.Pass(context.Background()))
	require.Empty(t, m.objects)
	require.True(t, status(t, pool).Equal)
}

// The object is deleted, or replaced, between the read of its bytes and the
// write of the copy, through the platform and behind its back.
func TestAChangeDuringTheCopyIsNotLost(t *testing.T) {
	for name, viaPlatform := range map[string]bool{"through the platform": true, "directly in the store": false} {
		t.Run(name, func(t *testing.T) {
			pool, m := database(t), newMemory()
			n := seed(t, m)
			set, s := open(t, pool, m, ModeCopy)
			set.pendingGrace = 0
			target := storage.ObjectStore(m)
			if viaPlatform {
				target = s
			}
			var deleted, replaced sync.Once
			m.onCopy = func(src storage.ObjectRef) {
				switch src.StorageKey("") {
				case "p/7/b/docs/o/a/03.txt":
					deleted.Do(func() {
						if err := target.Delete(context.Background(), ref(t, "7", "docs", "a/03.txt")); err != nil {
							t.Error(err)
						}
					})
				case "p/7/b/docs/o/a/05.txt":
					replaced.Do(func() {
						if _, err := target.Put(context.Background(), ref(t, "7", "docs", "a/05.txt"), strings.NewReader("new"), storage.PutOptions{}); err != nil {
							t.Error(err)
						}
					})
				}
			}
			require.NoError(t, set.Pass(context.Background()))
			requireEqualLists(t, m, n-1)
			_, twins := m.lists("7", projectGUIDs["7"])
			require.NotContains(t, twins, "b/docs/o/a/03.txt")
			require.Equal(t, "new", twins["b/docs/o/a/05.txt"])
			require.True(t, status(t, pool).Equal)
		})
	}
}

// Many writers and deleters of few names, with two replicas that copy at the
// same time.
func TestConcurrentWritersAndTwoReplicasEndEqual(t *testing.T) {
	pool, m := database(t), newMemory()
	seed(t, m)
	one, s1 := open(t, pool, m, ModeCopy)
	two, s2 := open(t, pool, m, ModeCopy)
	one.pendingGrace, two.pendingGrace = 0, 0
	var group sync.WaitGroup
	for worker := range 6 {
		group.Go(func() {
			s := s1
			if worker%2 == 0 {
				s = s2
			}
			for i := range 40 {
				r := ref(t, "7", "docs", fmt.Sprintf("a/%02d.txt", (i+worker)%4))
				var err error
				if (i+worker)%3 == 0 {
					err = s.Delete(context.Background(), r)
				} else {
					_, err = s.Put(context.Background(), r, strings.NewReader(fmt.Sprint(worker, i)), storage.PutOptions{})
				}
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	for _, set := range []*Set{one, two} {
		group.Go(func() {
			for range 3 {
				_ = set.Pass(context.Background())
			}
		})
	}
	group.Wait()
	require.NoError(t, one.Pass(context.Background()))
	old, twins := m.lists("7", projectGUIDs["7"])
	require.Equal(t, old, twins)
	require.True(t, status(t, pool).Equal, "%+v", status(t, pool))
}

func TestAnUploadURLKeepsTheProjectOpenUntilItExpired(t *testing.T) {
	pool, m := database(t), newMemory()
	set, s := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	require.NoError(t, set.Pass(ctx))
	require.True(t, status(t, pool).Equal)
	r := ref(t, "7", "docs", "direct")
	_, err := s.PresignPut(ctx, r, time.Hour, storage.PutOptions{})
	require.NoError(t, err)
	put(t, m, r, "from the client")
	require.False(t, status(t, pool).Equal)
	require.NotNil(t, status(t, pool).Stores[0].OpenUploadsUntil)
	require.NoError(t, set.Pass(ctx))
	requireEqualLists(t, m, 1)
	require.False(t, status(t, pool).Equal, "the URL still works")
	_, err = pool.Exec(ctx, `UPDATE elitea_storage.guid_projects SET uploads_until = clock_timestamp() WHERE uploads_until IS NOT NULL`)
	require.NoError(t, err)
	require.NoError(t, set.Pass(ctx))
	require.True(t, status(t, pool).Equal)
}

func TestAFailureIsReportedAndStopsNoOtherProject(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seed(t, m)
	m.fail = func(operation, name string) error {
		if operation == "copy" && strings.HasSuffix(name, "a/04.txt") {
			return errors.New("the object is locked")
		}
		return nil
	}
	set, _ := open(t, pool, m, ModeCopy)
	set.pendingGrace = 0
	require.ErrorContains(t, set.Pass(context.Background()), "locked")
	s := status(t, pool)
	require.False(t, s.Equal)
	require.EqualValues(t, 1, s.Stores[0].Failed)
	require.Len(t, s.Stores[0].Errors, 1)
	require.EqualValues(t, 7, s.Stores[0].Errors[0].ProjectID)
	require.EqualValues(t, 1, s.Stores[0].EqualProjects)
	m.fail = nil
	require.NoError(t, set.Pass(context.Background()))
	requireEqualLists(t, m, n)
	require.True(t, status(t, pool).Equal)
}

// A real store allows 1,024 bytes for the whole name, and a GUID is longer than a
// number: an object can fit under its old name only.
func TestANameThatIsTooLongWithTheGUIDIsAFailure(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seed(t, m)
	long := ref(t, "7", "docs", strings.Repeat("k", 1000))
	require.LessOrEqual(t, len(long.StorageKey("")), maxNameLength)
	require.Greater(t, len(long.WithProjectGUID(projectGUIDs["7"]).StorageKey("")), maxNameLength)
	set, s := open(t, pool, m, ModeCopy)
	set.pendingGrace = 0
	put(t, s, long, "still stored") // the person's write is not affected
	require.ErrorIs(t, set.Pass(context.Background()), ErrNameTooLong)

	now := status(t, pool)
	require.False(t, now.Equal)
	require.EqualValues(t, 1, now.Stores[0].Failed)
	require.EqualValues(t, 1, now.Stores[0].EqualProjects, "the other project is equal")
	require.EqualValues(t, 7, now.Stores[0].Errors[0].ProjectID)
	require.Contains(t, now.Stores[0].Errors[0].Error, "too long")
	old, twins := m.lists("7", projectGUIDs["7"])
	require.Len(t, old, len(twins)+1, "every other object has its copy")

	require.NoError(t, s.Delete(context.Background(), long))
	require.NoError(t, set.Pass(context.Background()))
	requireEqualLists(t, m, n)
	require.True(t, status(t, pool).Equal)
}

// A deleted project's row is gone before its objects are, and its number can be
// used again.
func TestADeletedProjectLeavesNoCopies(t *testing.T) {
	pool, m := database(t), newMemory()
	seed(t, m)
	set, s := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	require.NoError(t, set.Pass(ctx))
	_, err := pool.Exec(ctx, `DELETE FROM centry.project WHERE id = 7`)
	require.NoError(t, err)
	require.NoError(t, s.Delete(ctx, ref(t, "7", "docs", "a/00.txt")))
	_, twins := m.lists("7", projectGUIDs["7"])
	require.NotContains(t, twins, "b/docs/o/a/00.txt")

	next := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO centry.project (id, uuid) VALUES (7, $1)`, next)
	require.NoError(t, err)
	require.False(t, status(t, pool).Equal)
	require.NoError(t, set.Pass(ctx))
	old, twins := m.lists("7", projectGUIDs["7"])
	require.Empty(t, twins, "copies under the GUID of the deleted project")
	_, twins = m.lists("7", next)
	require.Equal(t, old, twins)
	require.True(t, status(t, pool).Equal)
}

func TestRemoveDeletesTheCopiesAndOffStillDeletesBoth(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seed(t, m)
	set, _ := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	require.NoError(t, set.Pass(ctx))

	_, off := open(t, pool, m, ModeOff)
	require.NoError(t, off.Delete(ctx, ref(t, "8", "docs", "ünï code/+ %.txt")))
	requireEqualLists(t, m, n-1)
	require.False(t, status(t, pool).Equal, "the setting is off")

	remove, _ := open(t, pool, m, ModeRemove)
	require.NoError(t, remove.Pass(ctx))
	require.Len(t, m.objects, n-1)
	require.Empty(t, status(t, pool).Stores)
	_, plain := open(t, pool, m, ModeOff)
	require.Same(t, m, plain)
}
