package artifactbootstrap_test

import (
	"bytes"
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	artifactbootstrap "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/artifactbootstrap"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// The projects of the tests: one GUID each, so that the buckets of one test
// are never the buckets of another.
var (
	project9001 = objectids.ProjectIDFromTestNumber(9001)
	project9002 = objectids.ProjectIDFromTestNumber(9002)
	project9003 = objectids.ProjectIDFromTestNumber(9003)
	project9004 = objectids.ProjectIDFromTestNumber(9004)
	project9005 = objectids.ProjectIDFromTestNumber(9005)
	project9006 = objectids.ProjectIDFromTestNumber(9006)
	project9010 = objectids.ProjectIDFromTestNumber(9010)
	project9011 = objectids.ProjectIDFromTestNumber(9011)
	project9020 = objectids.ProjectIDFromTestNumber(9020)
)

// bootstrapRepoAdapter satisfies artifactbootstrap.Repository by embedding
// both S6 repositories — they share no method names, so Go's method
// promotion does the rest. Same pattern as internal/api/router.go's
// artifactRepoAdapter.
type bootstrapRepoAdapter struct {
	*repos.ArtifactBucketsRepository
	*repos.ArtifactObjectsRepository
}

// newPostgresIntegrationPool is a private database on the converted (GUID)
// catalogue: the shared migrations and the conversion are done by dbtest.
func newPostgresIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}

func newTestBootstrapper(t *testing.T) (*artifactbootstrap.Bootstrapper, *bootstrapRepoAdapter, *fakeObjectStore) {
	t.Helper()
	b, repo, store, _ := newTestBootstrapperWithPool(t)
	return b, repo, store
}

func newTestBootstrapperWithPool(t *testing.T) (*artifactbootstrap.Bootstrapper, *bootstrapRepoAdapter, *fakeObjectStore, *pgxpool.Pool) {
	t.Helper()
	pool := newPostgresIntegrationPool(t)

	bucketsRepo, err := repos.NewArtifactBucketsRepository(pool)
	if err != nil {
		t.Fatalf("NewArtifactBucketsRepository: %v", err)
	}
	objectsRepo, err := repos.NewArtifactObjectsRepository(pool)
	if err != nil {
		t.Fatalf("NewArtifactObjectsRepository: %v", err)
	}
	repo := &bootstrapRepoAdapter{ArtifactBucketsRepository: bucketsRepo, ArtifactObjectsRepository: objectsRepo}
	store := newFakeObjectStore()
	return artifactbootstrap.NewBootstrapper(repo, store), repo, store, pool
}

func TestArtifactBootstrapCreatesReportsAndTasksIdempotently(t *testing.T) {
	b, repo, _ := newTestBootstrapper(t)
	projectID := project9001.String()

	if err := b.BootstrapProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("first BootstrapProjectBuckets: %v", err)
	}
	if err := b.BootstrapProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("second BootstrapProjectBuckets (must be a no-op, not an error): %v", err)
	}

	rows, err := repo.ListBuckets(t.Context(), project9001)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected exactly 2 buckets after two Bootstrap calls, got %d: %+v", len(rows), rows)
	}
	byName := map[string]repos.BucketRow{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	for _, name := range []string{"reports", "tasks"} {
		row, ok := byName[name]
		if !ok {
			t.Errorf("expected a %q bucket, got %+v", name, rows)
			continue
		}
		if row.BucketType != "system" {
			t.Errorf("%q bucket_type = %q, want %q", name, row.BucketType, "system")
		}
	}
}

func TestArtifactBootstrapRejectsInvalidProjectID(t *testing.T) {
	b, _, _ := newTestBootstrapper(t)

	// A number, an upper-case GUID and the nil GUID are not project ids on the
	// converted catalogue (ADR-0068); "007" and "+9001" are the old shapes that
	// strconv.ParseInt accepted. parseProjectID must reject all of them — the regression this covers: it
	// used to accept them, let Bootstrap create real bucket rows for them,
	// and then Teardown could never reach those same rows again because it
	// builds its storage.NewBucketRef from the identical (rejected) string.
	invalid := []string{"", "0", "-1", "not-a-number", "1.5", "007", "+9001", "9223372036854775807", "9001", "00000000-0000-0000-0000-00000000900A", "00000000-0000-0000-0000-000000000000"}
	for _, id := range invalid {
		if err := b.BootstrapProjectBuckets(t.Context(), id); err == nil {
			t.Errorf("BootstrapProjectBuckets(%q): expected an error, got nil", id)
		}
	}
}

func TestArtifactTeardownRemovesBothBucketsAndLeavesNoObjects(t *testing.T) {
	b, repo, store := newTestBootstrapper(t)
	projectID := project9002.String()

	if err := b.BootstrapProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("BootstrapProjectBuckets: %v", err)
	}
	reportsBucket, err := repo.GetBucket(t.Context(), project9002, "reports")
	if err != nil {
		t.Fatalf("GetBucket(reports): %v", err)
	}

	// Seed both a physical object and its metadata row, proving Teardown
	// purges both — not just the physical bytes, which is the gap S12 found
	// (and deliberately deferred) in the unrelated DeleteBucket cascade.
	store.seed(projectID, "reports", "a.png")
	if _, err := repo.UpsertObject(t.Context(), repos.NewObjectInput{
		BucketID: reportsBucket.ID, Key: "a.png", ByteLength: 10, MediaType: "image/png",
	}); err != nil {
		t.Fatalf("seed UpsertObject: %v", err)
	}

	if err := b.TeardownProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("TeardownProjectBuckets: %v", err)
	}

	for _, name := range []string{"reports", "tasks"} {
		if _, err := repo.GetBucket(t.Context(), project9002, name); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("GetBucket(%q) after teardown: err = %v, want ErrNotFound (soft-deleted)", name, err)
		}
	}
	if store.objectCount() != 0 {
		t.Errorf("expected the physical store to be empty after teardown, got %d objects", store.objectCount())
	}
	metadataRows, err := repo.ListObjects(t.Context(), reportsBucket.ID, "")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	if len(metadataRows) != 0 {
		t.Errorf("expected no object metadata rows for the torn-down reports bucket, got %d", len(metadataRows))
	}
}

func TestArtifactTeardownIsIdempotentForMissingBuckets(t *testing.T) {
	b, _, _ := newTestBootstrapper(t)

	// Never bootstrapped — both buckets already "don't exist."
	if err := b.TeardownProjectBuckets(t.Context(), project9003.String()); err != nil {
		t.Fatalf("TeardownProjectBuckets on a project with no buckets: expected nil (no-op), got %v", err)
	}

	// Bootstrap, tear down once, tear down again — the second call must
	// also be a no-op.
	if err := b.BootstrapProjectBuckets(t.Context(), project9004.String()); err != nil {
		t.Fatalf("BootstrapProjectBuckets: %v", err)
	}
	if err := b.TeardownProjectBuckets(t.Context(), project9004.String()); err != nil {
		t.Fatalf("first TeardownProjectBuckets: %v", err)
	}
	if err := b.TeardownProjectBuckets(t.Context(), project9004.String()); err != nil {
		t.Fatalf("second TeardownProjectBuckets (must be a no-op, not an error): %v", err)
	}
}

// TestArtifactTeardownPreservesMetadataConsistencyOnPartialDeleteFailure
// covers the regression purgeObjects originally had: on a partial
// DeleteBatch failure it returned before calling repo.DeleteObjects at all,
// permanently orphaning the metadata row for the object that DID delete
// (that row would count toward the project's quota forever, and a retry
// can never rediscover a key List no longer returns).
func TestArtifactTeardownPreservesMetadataConsistencyOnPartialDeleteFailure(t *testing.T) {
	b, repo, store := newTestBootstrapper(t)
	projectID := project9005.String()

	if err := b.BootstrapProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("BootstrapProjectBuckets: %v", err)
	}
	reportsBucket, err := repo.GetBucket(t.Context(), project9005, "reports")
	if err != nil {
		t.Fatalf("GetBucket(reports): %v", err)
	}

	store.seed(projectID, "reports", "ok.png")
	store.seed(projectID, "reports", "stuck.png")
	for _, key := range []string{"ok.png", "stuck.png"} {
		if _, err := repo.UpsertObject(t.Context(), repos.NewObjectInput{
			BucketID: reportsBucket.ID, Key: key, ByteLength: 10, MediaType: "image/png",
		}); err != nil {
			t.Fatalf("seed UpsertObject(%s): %v", key, err)
		}
	}
	store.failKeys = map[string]bool{"stuck.png": true}

	if err := b.TeardownProjectBuckets(t.Context(), projectID); err == nil {
		t.Fatal("TeardownProjectBuckets: expected an error from the simulated partial delete failure, got nil")
	}

	if store.objectCount() != 1 {
		t.Errorf("expected only the failed-to-delete stuck.png to remain physically, got %d objects", store.objectCount())
	}
	metadataRows, err := repo.ListObjects(t.Context(), reportsBucket.ID, "")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	if len(metadataRows) != 1 || metadataRows[0].Key != "stuck.png" {
		t.Fatalf("expected exactly the still-undeleted stuck.png metadata row to remain (ok.png's row must be cleaned up), got %+v", metadataRows)
	}

	// The bucket must remain active (not soft-deleted) since teardown did
	// not fully complete — a caller can retry once the transient failure
	// clears.
	if _, err := repo.GetBucket(t.Context(), project9005, "reports"); err != nil {
		t.Fatalf("GetBucket(reports) after partial failure: expected the bucket to remain active, got %v", err)
	}
}

// TestArtifactTeardownPurgesObjectsAcrossMultiplePages forces
// fakeObjectStore.List to truncate, exercising the continuation-token loop
// in purgeObjects that a single-page fake would otherwise leave completely
// uncovered.
func TestArtifactTeardownPurgesObjectsAcrossMultiplePages(t *testing.T) {
	b, repo, store := newTestBootstrapper(t)
	projectID := project9006.String()

	if err := b.BootstrapProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("BootstrapProjectBuckets: %v", err)
	}
	reportsBucket, err := repo.GetBucket(t.Context(), project9006, "reports")
	if err != nil {
		t.Fatalf("GetBucket(reports): %v", err)
	}

	keys := []string{"a.png", "b.png", "c.png", "d.png", "e.png"}
	for _, key := range keys {
		store.seed(projectID, "reports", key)
		if _, err := repo.UpsertObject(t.Context(), repos.NewObjectInput{
			BucketID: reportsBucket.ID, Key: key, ByteLength: 10, MediaType: "image/png",
		}); err != nil {
			t.Fatalf("seed UpsertObject(%s): %v", key, err)
		}
	}
	store.pageLimit = 2 // forces at least 3 List() calls to exhaust 5 objects

	if err := b.TeardownProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("TeardownProjectBuckets: %v", err)
	}

	if store.objectCount() != 0 {
		t.Errorf("expected the physical store to be empty after a multi-page teardown, got %d objects", store.objectCount())
	}
	metadataRows, err := repo.ListObjects(t.Context(), reportsBucket.ID, "")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	if len(metadataRows) != 0 {
		t.Errorf("expected no object metadata rows after a multi-page teardown, got %d: %+v", len(metadataRows), metadataRows)
	}
}

// fakeObjectStore is a minimal in-memory storage.ObjectStore double. Only
// Put/List/DeleteBatch/Stat/Delete see real use in this package's tests;
// the rest exist to satisfy the interface and return storage.ErrNotSupported.
//
// failKeys and pageLimit are test-only knobs, unset (nil/0) by default:
// failKeys makes DeleteBatch report specific keys as failed instead of
// deleting them, so tests can force a partial failure the way a real
// backend occasionally does; pageLimit forces List to paginate the way a
// real backend does regardless of the caller's own MaxKeys, since
// purgeObjects (matching handler.go's deleteAllObjects) never sets one.
type fakeObjectStore struct {
	mu        sync.Mutex
	objects   map[string]storage.ObjectInfo
	data      map[string][]byte
	failKeys  map[string]bool
	pageLimit int
}

func newFakeObjectStore() *fakeObjectStore {
	return &fakeObjectStore{objects: make(map[string]storage.ObjectInfo), data: make(map[string][]byte)}
}

func (s *fakeObjectStore) objectCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}

// seed adds an object directly, bypassing Put, for test fixture setup.
func (s *fakeObjectStore) seed(projectID, bucket, key string) {
	ref, err := storage.NewObjectRef(projectID, bucket, key)
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[ref.StorageKey("")] = storage.ObjectInfo{Key: key, Size: 10, LastModified: time.Now()}
}

func (s *fakeObjectStore) Put(_ context.Context, ref storage.ObjectRef, body io.Reader, _ storage.PutOptions) (storage.ObjectInfo, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	info := storage.ObjectInfo{Key: ref.Key(), Size: int64(len(data)), LastModified: time.Now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	storageKey := ref.StorageKey("")
	s.objects[storageKey] = info
	s.data[storageKey] = data
	return info, nil
}

func (s *fakeObjectStore) Get(_ context.Context, ref storage.ObjectRef, _ *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	storageKey := ref.StorageKey("")
	info, ok := s.objects[storageKey]
	if !ok {
		return nil, storage.ObjectInfo{}, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(s.data[storageKey])), info, nil
}

func (s *fakeObjectStore) Stat(_ context.Context, ref storage.ObjectRef) (storage.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, ok := s.objects[ref.StorageKey("")]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return info, nil
}

func (s *fakeObjectStore) Delete(_ context.Context, ref storage.ObjectRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	storageKey := ref.StorageKey("")
	delete(s.objects, storageKey)
	delete(s.data, storageKey)
	return nil
}

func (s *fakeObjectStore) DeleteBatch(_ context.Context, refs []storage.ObjectRef) (storage.BatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := storage.BatchResult{}
	for _, ref := range refs {
		if s.failKeys[ref.Key()] {
			result.Failed = append(result.Failed, storage.BatchError{Key: ref.Key(), Err: errors.New("simulated delete failure")})
			continue
		}
		storageKey := ref.StorageKey("")
		delete(s.objects, storageKey)
		delete(s.data, storageKey)
		result.Deleted = append(result.Deleted, ref.Key())
	}
	return result, nil
}

// List paginates over the matching storage keys in sorted order, honoring
// pageLimit as a forced per-call cap (real backends impose their own —
// purgeObjects itself never requests one via MaxKeys) and treating
// ContinuationToken as "resume strictly after this storage key", matching
// what NextContinuationToken returns below.
func (s *fakeObjectStore) List(_ context.Context, q storage.ListQuery) (storage.ListPage, error) {
	basePrefix := q.Bucket.BucketPrefix("")
	s.mu.Lock()
	defer s.mu.Unlock()

	var keys []string
	for storageKey := range s.objects {
		if strings.HasPrefix(storageKey, basePrefix) {
			keys = append(keys, storageKey)
		}
	}
	sort.Strings(keys)

	if q.ContinuationToken != "" {
		start := sort.SearchStrings(keys, q.ContinuationToken)
		if start < len(keys) && keys[start] == q.ContinuationToken {
			start++
		}
		keys = keys[start:]
	}

	limit := len(keys)
	if s.pageLimit > 0 && s.pageLimit < limit {
		limit = s.pageLimit
	}

	page := storage.ListPage{}
	for _, storageKey := range keys[:limit] {
		page.Objects = append(page.Objects, s.objects[storageKey])
	}
	if limit < len(keys) {
		page.IsTruncated = true
		page.NextContinuationToken = keys[limit-1]
	}
	return page, nil
}

func (s *fakeObjectStore) PresignGet(context.Context, storage.ObjectRef, time.Duration) (string, error) {
	return "", storage.ErrNotSupported
}

func (s *fakeObjectStore) PresignPut(context.Context, storage.ObjectRef, time.Duration, storage.PutOptions) (string, error) {
	return "", storage.ErrNotSupported
}

func (s *fakeObjectStore) StartMultipart(context.Context, storage.ObjectRef, storage.PutOptions) (storage.UploadID, error) {
	return "", storage.ErrNotSupported
}

func (s *fakeObjectStore) PresignPart(context.Context, storage.ObjectRef, storage.UploadID, int32, time.Duration) (string, error) {
	return "", storage.ErrNotSupported
}

func (s *fakeObjectStore) CompleteMultipart(context.Context, storage.ObjectRef, storage.UploadID, []storage.Part) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotSupported
}

func (s *fakeObjectStore) AbortMultipart(context.Context, storage.ObjectRef, storage.UploadID) error {
	return storage.ErrNotSupported
}

func (s *fakeObjectStore) Capabilities() storage.Capabilities { return storage.Capabilities{} }

var _ storage.ObjectStore = (*fakeObjectStore)(nil)
var _ artifactbootstrap.Repository = (*bootstrapRepoAdapter)(nil)

// TestArtifactTeardownRemovesUserBucketsToo pins C1. Teardown used to touch
// "reports" and "tasks" only, so a deleted project kept every bucket a user
// created, live, with its objects under p/<id>/. A bystander project's
// bucket proves the teardown is scoped.
func TestArtifactTeardownRemovesUserBucketsToo(t *testing.T) {
	b, repo, store := newTestBootstrapper(t)
	projectID := project9010.String()
	bystanderID := project9011.String()

	if err := b.BootstrapProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("BootstrapProjectBuckets: %v", err)
	}
	for _, seed := range []struct {
		project string
		id      objectids.ProjectID
	}{{projectID, project9010}, {bystanderID, project9011}} {
		bucket, err := repo.CreateBucket(t.Context(), repos.NewBucketInput{
			ProjectID: seed.id, Name: "user-files", DisplayName: "User files", BucketType: "local",
		})
		if err != nil {
			t.Fatalf("CreateBucket(%s): %v", seed.project, err)
		}
		store.seed(seed.project, "user-files", "notes.txt")
		if _, err := repo.UpsertObject(t.Context(), repos.NewObjectInput{
			BucketID: bucket.ID, Key: "notes.txt", ByteLength: 10, MediaType: "text/plain",
		}); err != nil {
			t.Fatalf("UpsertObject(%s): %v", seed.project, err)
		}
	}

	if err := b.TeardownProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("TeardownProjectBuckets: %v", err)
	}

	live, err := repo.ListBuckets(t.Context(), project9010)
	if err != nil {
		t.Fatalf("ListBuckets: %v", err)
	}
	if len(live) != 0 {
		t.Errorf("live buckets after teardown = %d, want 0 (%+v)", len(live), live)
	}
	if store.objectCount() != 1 {
		t.Errorf("objects left in the store = %d, want only the bystander's 1", store.objectCount())
	}
	bystander, err := repo.ListBuckets(t.Context(), project9011)
	if err != nil || len(bystander) != 1 {
		t.Fatalf("bystander buckets = %v (err %v), want its 1 bucket untouched", bystander, err)
	}
}

// The hidden workspace bucket is listed, purged and soft-deleted like any
// other (#3530).
func TestArtifactTeardownPurgesTheHiddenWorkspaceBucket(t *testing.T) {
	b, repo, store, pool := newTestBootstrapperWithPool(t)
	projectID := project9020.String()

	if err := b.BootstrapProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("BootstrapProjectBuckets: %v", err)
	}
	// Created the way the workspace store creates it: by type, no artifact
	// path may name it.
	var bucketID objectids.BucketID
	if err := pool.QueryRow(t.Context(), `INSERT INTO elitea_storage.buckets (project_id, name, display_name, bucket_type)
		VALUES ($1, 'hidden-workspace', 'Workspace store', 'workspace') RETURNING id`, project9020).Scan(&bucketID); err != nil {
		t.Fatalf("seed workspace bucket: %v", err)
	}
	store.seed(projectID, "hidden-workspace", "segment.bundle")
	if _, err := repo.UpsertObject(t.Context(), repos.NewObjectInput{
		BucketID: bucketID, Key: "segment.bundle", ByteLength: 10, MediaType: "application/octet-stream",
	}); err != nil {
		t.Fatalf("UpsertObject: %v", err)
	}

	listed, err := repo.ListBucketsForTeardown(t.Context(), project9020)
	if err != nil {
		t.Fatalf("ListBucketsForTeardown: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("listed %d buckets for teardown, want reports, tasks and the workspace bucket", len(listed))
	}

	if err := b.TeardownProjectBuckets(t.Context(), projectID); err != nil {
		t.Fatalf("TeardownProjectBuckets: %v", err)
	}
	if store.objectCount() != 0 {
		t.Errorf("objects left in the store = %d, want 0", store.objectCount())
	}
	left, err := repo.ListBucketsForTeardown(t.Context(), project9020)
	if err != nil || len(left) != 0 {
		t.Errorf("live buckets after teardown = %d (err %v), want 0", len(left), err)
	}
}
