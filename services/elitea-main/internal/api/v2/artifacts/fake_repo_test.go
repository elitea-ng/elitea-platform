package artifacts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/artifacts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// fakeRepo is an in-memory double for artifacts.Repository — the union of
// S6's ArtifactBucketsRepository and ArtifactObjectsRepository methods the
// bucket-plane handlers depend on. Nothing before S8 builds one.
type fakeRepo struct {
	mu sync.Mutex
	// gateCalls counts BucketGate calls; workspaceCalls the standalone
	// IsWorkspaceBucket calls.
	gateCalls      int
	workspaceCalls int
	nextID         uint64
	buckets        map[objectids.BucketID]repos.BucketRow
	policies       map[objectids.ProjectID]repos.ProjectStoragePolicy
	sizes          map[objectids.BucketID]int64
	counts         map[objectids.BucketID]int64
	// objects backs UpsertObject/DeleteObjects/SumProjectBytes (S12) with
	// real per-object tracking, independent of sizes/counts above (which
	// stay directly seedable via setAggregate for S8's bucket-enrichment
	// tests) — this is what lets a test genuinely exercise the S12 quota
	// rollback path (upload, observe SumProjectBytes grow, delete, observe
	// it shrink) through the real handler rather than a seeded number.
	objects      map[string]fakeObjectRecord
	lastUpserted repos.ObjectRow
	// grants backs CreateTransferGrant/GetTransferGrant/MarkTransferGrantConsumed
	// (S15), keyed by grant ID.
	grants map[string]repos.TransferGrantRow
	// exceptions backs the per-bucket access list, keyed by
	// (projectID, userID) then bucket name. An ABSENT bucket key is "no
	// exception" and a PRESENT one with an empty slice is "no access": the
	// double must keep the two apart, because collapsing them is exactly the
	// mistake the production semantics forbid.
	exceptions map[fakeMemberKey]map[string][]string
	// admins holds the (projectID, userID) pairs IsProjectAdmin answers true
	// for.
	admins map[fakeMemberKey]bool
	// failUpsertKey makes UpsertObject refuse that key; failDeleteKey makes
	// DeleteObjects refuse a call naming it (move failure-path tests).
	failUpsertKey string
	failDeleteKey string
}

// fakeMemberKey identifies one member of one project. A struct key rather
// than a formatted string, so no test can accidentally collide two members
// through the separator.
type fakeMemberKey struct {
	projectID objectids.ProjectID
	userID    objectids.UserID
}

type fakeObjectRecord struct {
	bucketID   objectids.BucketID
	key        string
	byteLength int64
	expiresAt  *time.Time
	createdAt  time.Time
}

func fakeObjectKey(bucketID objectids.BucketID, key string) string {
	return fmt.Sprintf("%d\x00%s", bucketID, key)
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		buckets:  make(map[objectids.BucketID]repos.BucketRow),
		policies: make(map[objectids.ProjectID]repos.ProjectStoragePolicy),
		sizes:    make(map[objectids.BucketID]int64),
		counts:   make(map[objectids.BucketID]int64),
		objects:  make(map[string]fakeObjectRecord),
		grants:   make(map[string]repos.TransferGrantRow),

		exceptions: make(map[fakeMemberKey]map[string][]string),
		admins:     make(map[fakeMemberKey]bool),
	}
}

// setAggregate seeds the size_bytes/object_count SumBucketBytes and
// CountBucketObjects report for a bucket — the real repository derives
// these from the objects table, which this fake does not model directly.
func (r *fakeRepo) setAggregate(bucketID objectids.BucketID, sizeBytes, objectCount int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sizes[bucketID] = sizeBytes
	r.counts[bucketID] = objectCount
}

// objectKeys reports the keys of the metadata rows a bucket still holds,
// in ascending order. DeleteBucket's regression tests need it: a test that
// only counts bytes cannot tell a cleaned-up row from an orphaned one.
func (r *fakeRepo) objectKeys(bucketID objectids.BucketID) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := make([]string, 0, len(r.objects))
	for _, obj := range r.objects {
		if obj.bucketID == bucketID {
			keys = append(keys, obj.key)
		}
	}
	sort.Strings(keys)
	return keys
}

func (r *fakeRepo) setPolicy(policy repos.ProjectStoragePolicy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policies[policy.ProjectID] = policy
}

func (r *fakeRepo) ListBuckets(_ context.Context, projectID objectids.ProjectID) ([]repos.BucketRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repos.BucketRow
	for _, b := range r.buckets {
		if b.ProjectID == projectID {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *fakeRepo) GetBucket(_ context.Context, projectID objectids.ProjectID, name string) (repos.BucketRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.buckets {
		if b.ProjectID == projectID && b.Name == name {
			return b, nil
		}
	}
	return repos.BucketRow{}, storage.ErrNotFound
}

func (r *fakeRepo) CreateBucket(_ context.Context, input repos.NewBucketInput) (repos.BucketRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.buckets {
		if b.ProjectID == input.ProjectID && b.Name == input.Name {
			return repos.BucketRow{}, storage.ErrAlreadyExists
		}
	}
	r.nextID++
	now := time.Now()
	row := repos.BucketRow{
		ID:            objectids.V4FromTestNumber[objectids.BucketID](r.nextID),
		ProjectID:     input.ProjectID,
		Name:          input.Name,
		DisplayName:   input.DisplayName,
		BucketType:    input.BucketType,
		Tags:          json.RawMessage(`{}`),
		RetentionDays: input.RetentionDays,
		ExpiresAt:     input.ExpiresAt,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	r.buckets[row.ID] = row
	return row, nil
}

func (r *fakeRepo) UpdateBucketRetention(_ context.Context, id objectids.BucketID, retentionDays *int32, expiresAt *time.Time) (repos.BucketRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.buckets[id]
	if !ok {
		return repos.BucketRow{}, storage.ErrNotFound
	}
	b.RetentionDays = retentionDays
	b.ExpiresAt = expiresAt
	b.UpdatedAt = time.Now()
	r.buckets[id] = b
	return b, nil
}

func (r *fakeRepo) SetBucketPinned(_ context.Context, id objectids.BucketID, pinned bool) (repos.BucketRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.buckets[id]
	if !ok {
		return repos.BucketRow{}, storage.ErrNotFound
	}
	b.IsPinned = pinned
	b.UpdatedAt = time.Now()
	r.buckets[id] = b
	return b, nil
}

func (r *fakeRepo) UpdateBucketTags(_ context.Context, id objectids.BucketID, tags json.RawMessage) (repos.BucketRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.buckets[id]
	if !ok {
		return repos.BucketRow{}, storage.ErrNotFound
	}
	if len(tags) == 0 {
		tags = json.RawMessage(`{}`)
	}
	b.Tags = tags
	b.UpdatedAt = time.Now()
	r.buckets[id] = b
	return b, nil
}

func (r *fakeRepo) SoftDeleteBucket(_ context.Context, id objectids.BucketID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.buckets[id]; !ok {
		return storage.ErrNotFound
	}
	delete(r.buckets, id)
	return nil
}

// SumBucketBytes adds the seeded baseline (setAggregate, for S8 tests that
// never call UpsertObject) to the real total of tracked objects (S12) —
// this is what lets both a pre-seeded aggregate and a genuine
// upload-then-sum round trip work through the same fake.
func (r *fakeRepo) SumBucketBytes(_ context.Context, bucketID objectids.BucketID) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := r.sizes[bucketID]
	for _, obj := range r.objects {
		if obj.bucketID == bucketID {
			total += obj.byteLength
		}
	}
	return total, nil
}

func (r *fakeRepo) CountBucketObjects(_ context.Context, bucketID objectids.BucketID) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := r.counts[bucketID]
	for _, obj := range r.objects {
		if obj.bucketID == bucketID {
			count++
		}
	}
	return count, nil
}

func (r *fakeRepo) GetProjectStoragePolicy(_ context.Context, projectID objectids.ProjectID) (repos.ProjectStoragePolicy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.policies[projectID]; ok {
		return p, nil
	}
	return repos.ProjectStoragePolicy{ProjectID: projectID}, nil
}

func (r *fakeRepo) UpsertObject(_ context.Context, input repos.NewObjectInput) (repos.ObjectRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	k := fakeObjectKey(input.BucketID, input.Key)
	created := now
	if prev, ok := r.objects[k]; ok {
		created = prev.createdAt // mirrors ON CONFLICT: created_at is kept
	}
	if input.CreatedAt != nil {
		created = *input.CreatedAt
	}
	if r.failUpsertKey != "" && r.failUpsertKey == input.Key {
		return repos.ObjectRow{}, errors.New("fakeRepo: upsert refused")
	}
	r.objects[k] = fakeObjectRecord{
		bucketID: input.BucketID, key: input.Key, byteLength: input.ByteLength, expiresAt: input.ExpiresAt,
		createdAt: created,
	}
	row := repos.ObjectRow{
		BucketID: input.BucketID, Key: input.Key, ByteLength: input.ByteLength,
		MediaType: input.MediaType, ExpiresAt: input.ExpiresAt, CreatedAt: created, UpdatedAt: now,
	}
	r.lastUpserted = row
	return row, nil
}

// ReserveObjectKey mirrors the insert-if-absent claim: a zero-length row.
func (r *fakeRepo) ReserveObjectKey(_ context.Context, bucketID objectids.BucketID, key, _ string, expiresAt *time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := fakeObjectKey(bucketID, key)
	if _, ok := r.objects[k]; ok {
		return false, nil
	}
	r.objects[k] = fakeObjectRecord{bucketID: bucketID, key: key, expiresAt: expiresAt, createdAt: time.Now()}
	return true, nil
}

func (r *fakeRepo) ListObjects(_ context.Context, bucketID objectids.BucketID, prefix string) ([]repos.ObjectRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rows []repos.ObjectRow
	for _, o := range r.objects {
		if o.bucketID == bucketID && strings.HasPrefix(o.key, prefix) {
			rows = append(rows, repos.ObjectRow{BucketID: bucketID, Key: o.key, ByteLength: o.byteLength,
				ExpiresAt: o.expiresAt, CreatedAt: o.createdAt})
		}
	}
	return rows, nil
}

func (r *fakeRepo) DeleteObjects(_ context.Context, bucketID objectids.BucketID, keys []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, key := range keys {
		if r.failDeleteKey != "" && r.failDeleteKey == key {
			return errors.New("fakeRepo: delete refused")
		}
	}
	for _, key := range keys {
		delete(r.objects, fakeObjectKey(bucketID, key))
	}
	return nil
}

// SumProjectBytes sums every tracked object whose bucket belongs to
// projectID — cross-referencing r.buckets, since fakeObjectRecord only
// carries a bucketID, mirroring the real schema (elitea_storage.objects has
// no project_id column of its own; project scoping goes through the bucket).
func (r *fakeRepo) SumProjectBytes(_ context.Context, projectID objectids.ProjectID) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var total int64
	for _, obj := range r.objects {
		if bucket, ok := r.buckets[obj.bucketID]; ok && bucket.ProjectID == projectID {
			total += obj.byteLength
		}
	}
	return total, nil
}

func (r *fakeRepo) GetBucketByID(_ context.Context, id objectids.BucketID) (repos.BucketRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.buckets[id]
	if !ok {
		return repos.BucketRow{}, storage.ErrNotFound
	}
	return b, nil
}

func (r *fakeRepo) CreateTransferGrant(_ context.Context, input repos.NewTransferGrantInput) (repos.TransferGrantRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := repos.TransferGrantRow{
		ID: input.ID, ProjectID: input.ProjectID, BucketID: input.BucketID, Key: input.Key,
		Method: input.Method, ContentType: input.ContentType, MaxBytes: input.MaxBytes,
		DigestAlg: input.DigestAlg, Digest: input.Digest, UploadID: input.UploadID,
		ExpiresAt: input.ExpiresAt, CreatedAt: time.Now(),
	}
	r.grants[row.ID] = row
	return row, nil
}

func (r *fakeRepo) GetTransferGrant(_ context.Context, id string, projectID objectids.ProjectID) (repos.TransferGrantRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.grants[id]
	if !ok || row.ProjectID != projectID {
		return repos.TransferGrantRow{}, storage.ErrNotFound
	}
	return row, nil
}

// GetTransferGrantByID mirrors the real repository's unscoped lookup (S16)
// — unlike GetTransferGrant above, it does not filter on projectID at all,
// leaving the ownership decision to the caller (multipart.go's
// requireOwnedMultipartGrant).
func (r *fakeRepo) GetTransferGrantByID(_ context.Context, id string) (repos.TransferGrantRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.grants[id]
	if !ok {
		return repos.TransferGrantRow{}, storage.ErrNotFound
	}
	return row, nil
}

// ClaimTransferGrant mirrors the real repository's up-front claim: the same
// single-use stamp as MarkTransferGrantConsumed, returned for the release.
func (r *fakeRepo) ClaimTransferGrant(_ context.Context, id string) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.grants[id]
	if !ok || row.ConsumedAt != nil {
		return time.Time{}, storage.ErrAlreadyExists
	}
	now := time.Now()
	row.ConsumedAt = &now
	r.grants[id] = row
	return now, nil
}

// ReleaseTransferGrantClaim clears the stamp only when it is still the one
// ClaimTransferGrant returned.
func (r *fakeRepo) ReleaseTransferGrantClaim(_ context.Context, id string, claimedAt time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.grants[id]
	if !ok || row.ConsumedAt == nil || !row.ConsumedAt.Equal(claimedAt) {
		return false, nil
	}
	row.ConsumedAt = nil
	r.grants[id] = row
	return true, nil
}

// MarkTransferGrantConsumed mirrors the real repository's single-use
// enforcement: an already-consumed (or unknown) id returns
// storage.ErrAlreadyExists.
func (r *fakeRepo) MarkTransferGrantConsumed(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.grants[id]
	if !ok || row.ConsumedAt != nil {
		return storage.ErrAlreadyExists
	}
	now := time.Now()
	row.ConsumedAt = &now
	r.grants[id] = row
	return nil
}

// setException seeds one member's exception for one bucket. A nil slice means
// "no access" (the legacy `[]`), which is not the same as calling this at all.
func (r *fakeRepo) setException(projectID int64, userID objectids.UserID, bucket string, permissions []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := fakeMemberKey{objectids.ProjectIDFromTestNumber(uint64(projectID)), userID}
	if r.exceptions[key] == nil {
		r.exceptions[key] = map[string][]string{}
	}
	if permissions == nil {
		permissions = []string{}
	}
	r.exceptions[key][bucket] = permissions
}

// setProjectAdmin makes IsProjectAdmin answer true for one member.
func (r *fakeRepo) setProjectAdmin(projectID int64, userID objectids.UserID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.admins[fakeMemberKey{objectids.ProjectIDFromTestNumber(uint64(projectID)), userID}] = true
}

func (r *fakeRepo) ListBucketPermissions(_ context.Context, projectID objectids.ProjectID) ([]repos.BucketPermissionRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := []repos.BucketPermissionRow{}
	userIDs := []objectids.UserID{}
	byUser := map[objectids.UserID]map[string][]string{}
	for key, buckets := range r.exceptions {
		if key.projectID != projectID || len(buckets) == 0 {
			continue
		}
		byUser[key.userID] = buckets
		userIDs = append(userIDs, key.userID)
	}
	sort.Slice(userIDs, func(i, j int) bool { return userIDs[i].Compare(userIDs[j]) < 0 })
	for _, userID := range userIDs {
		copied := map[string][]string{}
		for bucket, permissions := range byUser[userID] {
			copied[bucket] = append([]string{}, permissions...)
		}
		rows = append(rows, repos.BucketPermissionRow{
			UserID:            userID,
			Name:              fmt.Sprintf("user %s", userID),
			Email:             fmt.Sprintf("user%s@example.com", userID),
			BucketPermissions: copied,
		})
	}
	return rows, nil
}

func (r *fakeRepo) GetBucketPermission(_ context.Context, projectID objectids.ProjectID, userID objectids.UserID, bucket string) ([]string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	buckets, ok := r.exceptions[fakeMemberKey{projectID, userID}]
	if !ok {
		return nil, false, nil
	}
	permissions, ok := buckets[bucket]
	if !ok {
		return nil, false, nil
	}
	return append([]string{}, permissions...), true, nil
}

func (r *fakeRepo) ListUserBucketPermissions(_ context.Context, projectID objectids.ProjectID, userID objectids.UserID) (map[string][]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string][]string{}
	for bucket, permissions := range r.exceptions[fakeMemberKey{projectID, userID}] {
		out[bucket] = append([]string{}, permissions...)
	}
	return out, nil
}

func (r *fakeRepo) ReplaceUserBucketPermissions(_ context.Context, projectID objectids.ProjectID, userID objectids.UserID, permissions map[string][]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	replacement := map[string][]string{}
	for bucket, verbs := range permissions {
		if verbs == nil {
			verbs = []string{}
		}
		replacement[bucket] = append([]string{}, verbs...)
	}
	r.exceptions[fakeMemberKey{projectID, userID}] = replacement
	return nil
}

func (r *fakeRepo) DeleteUserBucketPermission(_ context.Context, projectID objectids.ProjectID, userID objectids.UserID, bucket string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	buckets, ok := r.exceptions[fakeMemberKey{projectID, userID}]
	if !ok {
		return false, nil
	}
	if _, ok := buckets[bucket]; !ok {
		return false, nil
	}
	delete(buckets, bucket)
	return true, nil
}

func (r *fakeRepo) IsProjectAdmin(_ context.Context, projectID objectids.ProjectID, userID objectids.UserID) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.admins[fakeMemberKey{projectID, userID}], nil
}

var _ artifacts.Repository = (*fakeRepo)(nil)

// IsWorkspaceBucket answers from the stored rows' type, as production does.
func (f *fakeRepo) IsWorkspaceBucket(ctx context.Context, projectID objectids.ProjectID, name string) (bool, error) {
	f.mu.Lock()
	f.workspaceCalls++
	f.mu.Unlock()
	return f.isWorkspaceBucket(ctx, projectID, name)
}

func (f *fakeRepo) isWorkspaceBucket(_ context.Context, projectID objectids.ProjectID, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.buckets {
		if row.ProjectID == projectID && row.Name == name &&
			(row.BucketType == "workspace" || (row.BucketType == "system" && row.Name == "index-artifacts")) {
			return true, nil
		}
	}
	return false, nil
}

// BucketGate is IsWorkspaceBucket and GetBucketPermission in one call, as
// production answers them in one query. gateCalls counts the calls.
func (f *fakeRepo) BucketGate(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, bucket string) (repos.BucketGate, error) {
	f.mu.Lock()
	f.gateCalls++
	f.mu.Unlock()
	hidden, err := f.isWorkspaceBucket(ctx, projectID, bucket)
	if err != nil || hidden {
		return repos.BucketGate{Workspace: hidden}, err
	}
	permissions, found, err := f.GetBucketPermission(ctx, projectID, userID, bucket)
	return repos.BucketGate{Permissions: permissions, Found: found}, err
}
