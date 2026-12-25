package runtimecomposition

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// newArtifactRetentionPostgresPool is a private converted (GUID) database: the
// migrations and the conversion are already applied (dbtest).
func newArtifactRetentionPostgresPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}

func newArtifactRetentionPostgresSweep(t *testing.T) (*artifactRetentionSweep, *repos.ArtifactBucketsRepository, *repos.ArtifactObjectsRepository, *pgxpool.Pool, *artifactRetentionIntegrationFakeStore) {
	t.Helper()
	pool := newArtifactRetentionPostgresPool(t)

	buckets, err := repos.NewArtifactBucketsRepository(pool)
	if err != nil {
		t.Fatalf("NewArtifactBucketsRepository: %v", err)
	}
	objects, err := repos.NewArtifactObjectsRepository(pool)
	if err != nil {
		t.Fatalf("NewArtifactObjectsRepository: %v", err)
	}
	notifications, err := repos.NewArtifactRetentionNotificationRepository(pool)
	if err != nil {
		t.Fatalf("NewArtifactRetentionNotificationRepository: %v", err)
	}
	grants, err := repos.NewArtifactTransferGrantsRepository(pool)
	if err != nil {
		t.Fatalf("NewArtifactTransferGrantsRepository: %v", err)
	}
	store := newArtifactRetentionIntegrationFakeStore()
	sweep, err := newArtifactRetentionSweep(objects, buckets, notifications, grants, store)
	if err != nil {
		t.Fatalf("newArtifactRetentionSweep: %v", err)
	}
	return sweep, buckets, objects, pool, store
}

func TestArtifactRetentionSweepDeletesExpiredObjectAndMetadataAgainstRealPostgres(t *testing.T) {
	sweep, buckets, objects, _, store := newArtifactRetentionPostgresSweep(t)
	projectID := objectids.ProjectIDFromTestNumber(9101)

	bucket, err := buckets.CreateBucket(t.Context(), repos.NewBucketInput{
		ProjectID: projectID, Name: "reports", DisplayName: "reports", BucketType: "local",
	})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	past := time.Now().Add(-time.Hour)
	if _, err := objects.UpsertObject(t.Context(), repos.NewObjectInput{
		BucketID: bucket.ID, Key: "old.png", ByteLength: 10, MediaType: "image/png", ExpiresAt: &past,
	}); err != nil {
		t.Fatalf("seed UpsertObject: %v", err)
	}
	store.seed(fmt.Sprintf("p/%s/b/reports/o/old.png", projectID))

	outcome, err := sweep.Execute(t.Context(), artifactRetentionOccurrence(time.Now()))
	if err != nil || outcome != schedulingapp.OutcomeLocalCompleted {
		t.Fatalf("outcome=%q error=%v", outcome, err)
	}

	remaining, err := objects.ListObjects(t.Context(), bucket.ID, "")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	if len(remaining) != 0 {
		t.Errorf("expected no object metadata rows after the sweep, got %d: %+v", len(remaining), remaining)
	}
	if store.exists(fmt.Sprintf("p/%s/b/reports/o/old.png", projectID)) {
		t.Error("expected the expired object's physical bytes to be deleted")
	}
}

func TestArtifactRetentionSweepNotifiesAndMarksBucketAgainstRealPostgres(t *testing.T) {
	sweep, buckets, _, pool, _ := newArtifactRetentionPostgresSweep(t)
	projectID := objectids.ProjectIDFromTestNumber(9102)
	database := dbtest.On(pool)
	database.CreateProject(t, projectID, "reports")
	ownerUserID := database.SeedUser(t, "owner@example.test", "Owner")
	if _, err := pool.Exec(t.Context(),
		"UPDATE centry.project SET owner_id = $2 WHERE id = $1", projectID, ownerUserID,
	); err != nil {
		t.Fatalf("seed centry.project: %v", err)
	}

	bucket, err := buckets.CreateBucket(t.Context(), repos.NewBucketInput{
		ProjectID: projectID, Name: "reports", DisplayName: "reports", BucketType: "local",
		RetentionDays: int32ptr(1),
		ExpiresAt:     timeptr(time.Now().Add(2 * time.Hour)), // within the 24h notify window
	})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	outcome, err := sweep.Execute(t.Context(), artifactRetentionOccurrence(time.Now()))
	if err != nil || outcome != schedulingapp.OutcomeLocalCompleted {
		t.Fatalf("outcome=%q error=%v", outcome, err)
	}

	updated, err := buckets.GetBucket(t.Context(), projectID, "reports")
	if err != nil {
		t.Fatalf("GetBucket: %v", err)
	}
	if updated.NotifiedAt == nil {
		t.Fatal("expected NotifiedAt to be set after the sweep notified this bucket")
	}

	var (
		gotProjectID objectids.ProjectID
		gotUserID    objectids.UserID
		gotEventType string
		gotMeta      []byte
	)
	row := pool.QueryRow(t.Context(),
		"SELECT project_id, user_id, event_type, meta FROM centry.notifications WHERE project_id = $1", projectID,
	)
	if err := row.Scan(&gotProjectID, &gotUserID, &gotEventType, &gotMeta); err != nil {
		t.Fatalf("query centry.notifications: %v", err)
	}
	if gotProjectID != projectID || gotUserID != ownerUserID || gotEventType != "artifact_bucket_expiring" {
		t.Fatalf("notification row = (project=%s user=%s event=%q), want (project=%s user=%s event=artifact_bucket_expiring)",
			gotProjectID, gotUserID, gotEventType, projectID, ownerUserID)
	}
	var meta map[string]any
	if err := json.Unmarshal(gotMeta, &meta); err != nil {
		t.Fatalf("unmarshal notification meta: %v", err)
	}
	if int64(meta["bucket_id"].(float64)) != bucket.ID {
		t.Errorf("notification meta bucket_id = %v, want %d", meta["bucket_id"], bucket.ID)
	}

	// A second tick must not insert a duplicate notification — notified_at
	// is now set, so ListBucketsNeedingExpiryNotice excludes this bucket.
	if _, err := sweep.Execute(t.Context(), artifactRetentionOccurrence(time.Now())); err != nil {
		t.Fatalf("second Execute: %v", err)
	}
	var count int
	if err := pool.QueryRow(t.Context(),
		"SELECT COUNT(*) FROM centry.notifications WHERE project_id = $1", projectID,
	).Scan(&count); err != nil {
		t.Fatalf("count centry.notifications: %v", err)
	}
	if count != 1 {
		t.Errorf("expected exactly 1 notification after two ticks, got %d", count)
	}
}

func int32ptr(v int32) *int32        { return &v }
func timeptr(t time.Time) *time.Time { return &t }

// artifactRetentionIntegrationFakeStore is a minimal ObjectStore double for
// this file's tests — only DeleteBatch sees real use.
type artifactRetentionIntegrationFakeStore struct {
	mu     sync.Mutex
	byKeys map[string]bool
}

func newArtifactRetentionIntegrationFakeStore() *artifactRetentionIntegrationFakeStore {
	return &artifactRetentionIntegrationFakeStore{byKeys: map[string]bool{}}
}

func (s *artifactRetentionIntegrationFakeStore) seed(storageKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byKeys[storageKey] = true
}

func (s *artifactRetentionIntegrationFakeStore) exists(storageKey string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byKeys[storageKey]
}

func (s *artifactRetentionIntegrationFakeStore) DeleteBatch(_ context.Context, refs []storage.ObjectRef) (storage.BatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := storage.BatchResult{}
	for _, ref := range refs {
		delete(s.byKeys, ref.StorageKey(""))
		result.Deleted = append(result.Deleted, ref.Key())
	}
	return result, nil
}

func (s *artifactRetentionIntegrationFakeStore) Put(context.Context, storage.ObjectRef, io.Reader, storage.PutOptions) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) Get(context.Context, storage.ObjectRef, *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	return nil, storage.ObjectInfo{}, storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) Stat(context.Context, storage.ObjectRef) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) Delete(context.Context, storage.ObjectRef) error {
	return storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) List(context.Context, storage.ListQuery) (storage.ListPage, error) {
	return storage.ListPage{}, storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) PresignGet(context.Context, storage.ObjectRef, time.Duration) (string, error) {
	return "", storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) PresignPut(context.Context, storage.ObjectRef, time.Duration, storage.PutOptions) (string, error) {
	return "", storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) StartMultipart(context.Context, storage.ObjectRef, storage.PutOptions) (storage.UploadID, error) {
	return "", storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) PresignPart(context.Context, storage.ObjectRef, storage.UploadID, int32, time.Duration) (string, error) {
	return "", storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) CompleteMultipart(context.Context, storage.ObjectRef, storage.UploadID, []storage.Part) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) AbortMultipart(context.Context, storage.ObjectRef, storage.UploadID) error {
	return storage.ErrNotSupported
}

func (s *artifactRetentionIntegrationFakeStore) Capabilities() storage.Capabilities {
	return storage.Capabilities{}
}

var _ storage.ObjectStore = (*artifactRetentionIntegrationFakeStore)(nil)
