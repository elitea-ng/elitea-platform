package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BucketRow is the domain-shaped view of one elitea_storage.buckets row. All
// bucket-returning queries in this file select every table column (including
// deleted_at, always NULL for a row any of them can return), so sqlc reuses
// its single EliteaStorageBucket model instead of generating a distinct Row
// type per query — this is the one place that model is mapped from.
type BucketRow struct {
	ID            objectids.BucketID
	ProjectID     objectids.ProjectID
	Name          string
	DisplayName   string
	BucketType    string
	IsPinned      bool
	Tags          json.RawMessage
	RetentionDays *int32
	ExpiresAt     *time.Time
	NotifiedAt    *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func bucketRowFromModel(row sqlcgen.EliteaStorageBucket) BucketRow {
	return BucketRow{
		ID:            row.ID,
		ProjectID:     row.ProjectID,
		Name:          row.Name,
		DisplayName:   row.DisplayName,
		BucketType:    row.BucketType,
		IsPinned:      row.IsPinned,
		Tags:          json.RawMessage(row.Tags),
		RetentionDays: row.RetentionDays,
		ExpiresAt:     fromTimestamptz(row.ExpiresAt),
		NotifiedAt:    fromTimestamptz(row.NotifiedAt),
		CreatedAt:     row.CreatedAt.Time,
		UpdatedAt:     row.UpdatedAt.Time,
	}
}

func toTimestamptz(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

func fromTimestamptz(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	tm := t.Time
	return &tm
}

// NewBucketInput is the set of caller-supplied fields for CreateBucket.
type NewBucketInput struct {
	ProjectID     objectids.ProjectID
	Name          string
	DisplayName   string
	BucketType    string
	RetentionDays *int32
	ExpiresAt     *time.Time
}

type artifactBucketQueries interface {
	ListArtifactBuckets(context.Context, objectids.ProjectID) ([]sqlcgen.EliteaStorageBucket, error)
	ListProjectBucketsForTeardown(context.Context, objectids.ProjectID) ([]sqlcgen.EliteaStorageBucket, error)
	GetArtifactBucket(context.Context, sqlcgen.GetArtifactBucketParams) (sqlcgen.EliteaStorageBucket, error)
	GetArtifactBucketByID(context.Context, objectids.BucketID) (sqlcgen.EliteaStorageBucket, error)
	CreateArtifactBucket(context.Context, sqlcgen.CreateArtifactBucketParams) (sqlcgen.EliteaStorageBucket, error)
	UpdateArtifactBucketRetention(context.Context, sqlcgen.UpdateArtifactBucketRetentionParams) (sqlcgen.EliteaStorageBucket, error)
	SetArtifactBucketPinned(context.Context, sqlcgen.SetArtifactBucketPinnedParams) (sqlcgen.EliteaStorageBucket, error)
	UpdateArtifactBucketTags(context.Context, sqlcgen.UpdateArtifactBucketTagsParams) (sqlcgen.EliteaStorageBucket, error)
	SoftDeleteArtifactBucket(context.Context, objectids.BucketID) (int64, error)
	ListArtifactBucketsNeedingExpiryNotice(context.Context, sqlcgen.ListArtifactBucketsNeedingExpiryNoticeParams) ([]sqlcgen.EliteaStorageBucket, error)
	MarkArtifactBucketNotified(context.Context, objectids.BucketID) (int64, error)
	ListArtifactProjectIDsWithBuckets(context.Context) ([]objectids.ProjectID, error)
}

// ArtifactBucketsRepository is the metadata store for elitea_storage.buckets
// — the logical-bucket records (name, retention, tags, pin state) that sit
// alongside the physical ObjectStore backend (S1-S5), not a replacement for
// it. See docs/plans/storage-migration-plan.md S6.
type ArtifactBucketsRepository struct {
	queries artifactBucketQueries
	// pool answers IsWorkspaceBucket; nil (a query fake) treats no bucket as
	// the workspace bucket.
	pool *pgxpool.Pool
}

func NewArtifactBucketsRepository(pool *pgxpool.Pool) (*ArtifactBucketsRepository, error) {
	if pool == nil {
		return nil, errors.New("artifact buckets database is required")
	}
	repository, err := newArtifactBucketsRepository(sqlcgen.New(pool))
	if err != nil {
		return nil, err
	}
	repository.pool = pool
	return repository, nil
}

func newArtifactBucketsRepository(queries artifactBucketQueries) (*ArtifactBucketsRepository, error) {
	if queries == nil {
		return nil, errors.New("artifact buckets database is required")
	}
	return &ArtifactBucketsRepository{queries: queries}, nil
}

func (r *ArtifactBucketsRepository) ListBuckets(ctx context.Context, projectID objectids.ProjectID) ([]BucketRow, error) {
	rows, err := r.queries.ListArtifactBuckets(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list artifact buckets: %w", err)
	}
	result := make([]BucketRow, len(rows))
	for i, row := range rows {
		result[i] = bucketRowFromModel(row)
	}
	return result, nil
}

// ListBucketsForTeardown lists every live bucket project deletion must purge:
// unlike ListBuckets it includes the hidden workspace bucket (#3530), so the
// objects in it are purged with the rest and the step that counts what is left
// (CountProjectBucketsForTeardown) agrees with what was purged.
func (r *ArtifactBucketsRepository) ListBucketsForTeardown(ctx context.Context, projectID objectids.ProjectID) ([]BucketRow, error) {
	rows, err := r.queries.ListProjectBucketsForTeardown(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list project buckets for teardown: %w", err)
	}
	result := make([]BucketRow, len(rows))
	for i, row := range rows {
		result[i] = bucketRowFromModel(row)
	}
	return result, nil
}

func (r *ArtifactBucketsRepository) GetBucket(ctx context.Context, projectID objectids.ProjectID, name string) (BucketRow, error) {
	row, err := r.queries.GetArtifactBucket(ctx, sqlcgen.GetArtifactBucketParams{
		ProjectID: projectID,
		Name:      name,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return BucketRow{}, storage.ErrNotFound
	}
	if err != nil {
		return BucketRow{}, fmt.Errorf("get artifact bucket: %w", err)
	}
	return bucketRowFromModel(row), nil
}

// CreateBucket maps a unique-violation (23505, the project_id+name partial
// unique index) to storage.ErrAlreadyExists.
// GetBucketByID looks up a bucket by its primary key, without a request-bound
// projectID — the retention sweeper (S14) is this method's only caller,
// since ListExpiredObjects scans across every project and only has a
// bucket_id to resolve back to (project_id, name) for a physical ObjectRef.
func (r *ArtifactBucketsRepository) GetBucketByID(ctx context.Context, id objectids.BucketID) (BucketRow, error) {
	row, err := r.queries.GetArtifactBucketByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return BucketRow{}, storage.ErrNotFound
	}
	if err != nil {
		return BucketRow{}, fmt.Errorf("get artifact bucket by id: %w", err)
	}
	return bucketRowFromModel(row), nil
}

func (r *ArtifactBucketsRepository) CreateBucket(ctx context.Context, input NewBucketInput) (BucketRow, error) {
	// The workspace bucket is created by the workspace store alone
	// (WorkspaceStoreRepository.EnsureWorkspaceBucket). A reserved name is an
	// invalid name here, never a conflict, so no caller learns that the hidden
	// bucket exists (ADR-0034 decision 3).
	if (storage.ReservedBucketName(input.Name) && input.BucketType != storage.WorkspaceBucketType) ||
		input.BucketType == storage.WorkspaceBucketType {
		return BucketRow{}, fmt.Errorf("%w: reserved bucket name", storage.ErrInvalidKey)
	}
	row, err := r.queries.CreateArtifactBucket(ctx, sqlcgen.CreateArtifactBucketParams{
		ProjectID:     input.ProjectID,
		Name:          input.Name,
		DisplayName:   input.DisplayName,
		BucketType:    input.BucketType,
		RetentionDays: input.RetentionDays,
		ExpiresAt:     toTimestamptz(input.ExpiresAt),
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return BucketRow{}, storage.ErrAlreadyExists
		}
		return BucketRow{}, fmt.Errorf("create artifact bucket: %w", err)
	}
	return bucketRowFromModel(row), nil
}

func (r *ArtifactBucketsRepository) UpdateBucketRetention(ctx context.Context, id objectids.BucketID, retentionDays *int32, expiresAt *time.Time) (BucketRow, error) {
	row, err := r.queries.UpdateArtifactBucketRetention(ctx, sqlcgen.UpdateArtifactBucketRetentionParams{
		ID:            id,
		RetentionDays: retentionDays,
		ExpiresAt:     toTimestamptz(expiresAt),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return BucketRow{}, storage.ErrNotFound
	}
	if err != nil {
		return BucketRow{}, fmt.Errorf("update artifact bucket retention: %w", err)
	}
	return bucketRowFromModel(row), nil
}

func (r *ArtifactBucketsRepository) SetBucketPinned(ctx context.Context, id objectids.BucketID, pinned bool) (BucketRow, error) {
	row, err := r.queries.SetArtifactBucketPinned(ctx, sqlcgen.SetArtifactBucketPinnedParams{
		ID:       id,
		IsPinned: pinned,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return BucketRow{}, storage.ErrNotFound
	}
	if err != nil {
		return BucketRow{}, fmt.Errorf("set artifact bucket pinned: %w", err)
	}
	return bucketRowFromModel(row), nil
}

// UpdateBucketTags replaces the bucket's tags wholesale — closes the gap S19's
// conformance suite otherwise finds (see S6/S8 in the plan): without this
// method there is no way to persist a tag update at all.
func (r *ArtifactBucketsRepository) UpdateBucketTags(ctx context.Context, id objectids.BucketID, tags json.RawMessage) (BucketRow, error) {
	if len(tags) == 0 {
		tags = json.RawMessage(`{}`)
	}
	row, err := r.queries.UpdateArtifactBucketTags(ctx, sqlcgen.UpdateArtifactBucketTagsParams{
		ID:   id,
		Tags: tags,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return BucketRow{}, storage.ErrNotFound
	}
	if err != nil {
		return BucketRow{}, fmt.Errorf("update artifact bucket tags: %w", err)
	}
	return bucketRowFromModel(row), nil
}

func (r *ArtifactBucketsRepository) SoftDeleteBucket(ctx context.Context, id objectids.BucketID) error {
	rows, err := r.queries.SoftDeleteArtifactBucket(ctx, id)
	if err != nil {
		return fmt.Errorf("soft delete artifact bucket: %w", err)
	}
	if rows == 0 {
		return storage.ErrNotFound
	}
	return nil
}

// ListBucketsNeedingExpiryNotice returns buckets whose expires_at falls
// within the next `within` duration and that have not yet been notified. A
// background sweeper (S14) has no request-bound projectID to scope by, so
// this scans across every project.
func (r *ArtifactBucketsRepository) ListBucketsNeedingExpiryNotice(ctx context.Context, within time.Duration, limit int32) ([]BucketRow, error) {
	threshold := time.Now().Add(within)
	rows, err := r.queries.ListArtifactBucketsNeedingExpiryNotice(ctx, sqlcgen.ListArtifactBucketsNeedingExpiryNoticeParams{
		ExpiresAt: toTimestamptz(&threshold),
		Limit:     limit,
	})
	if err != nil {
		return nil, fmt.Errorf("list artifact buckets needing expiry notice: %w", err)
	}
	result := make([]BucketRow, len(rows))
	for i, row := range rows {
		result[i] = bucketRowFromModel(row)
	}
	return result, nil
}

// CountBucketsWithRetention counts the live buckets of every project that have a
// retention, for the start-up line that says nothing enforces it.
func (r *ArtifactBucketsRepository) CountBucketsWithRetention(ctx context.Context) (int64, error) {
	var count int64
	if err := r.pool.QueryRow(ctx, `
		SELECT count(*) FROM elitea_storage.buckets
		WHERE retention_days IS NOT NULL AND deleted_at IS NULL AND bucket_type <> 'workspace'`,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("count artifact buckets with a retention: %w", err)
	}
	return count, nil
}

// ListProjectIDsWithBuckets enumerates every project that owns at least one
// non-deleted bucket — S18's per-project byte-usage gauge needs this to
// know which projects to call SumProjectBytes for on each retention sweeper
// tick. This service has no "projects" table of its own to enumerate
// instead; "has a bucket" is the operational definition of a known project
// here.
func (r *ArtifactBucketsRepository) ListProjectIDsWithBuckets(ctx context.Context) ([]objectids.ProjectID, error) {
	ids, err := r.queries.ListArtifactProjectIDsWithBuckets(ctx)
	if err != nil {
		return nil, fmt.Errorf("list artifact project ids with buckets: %w", err)
	}
	return ids, nil
}

func (r *ArtifactBucketsRepository) MarkBucketNotified(ctx context.Context, bucketID objectids.BucketID) error {
	rows, err := r.queries.MarkArtifactBucketNotified(ctx, bucketID)
	if err != nil {
		return fmt.Errorf("mark artifact bucket notified: %w", err)
	}
	if rows == 0 {
		return storage.ErrNotFound
	}
	return nil
}

// ProjectBackupBucketName is the hidden system bucket that holds the archives
// of a project's backups (issue 3920). It is the name projectbackup.BucketName
// carries; the repository package cannot import that one.
const ProjectBackupBucketName = "project-backups"

// hiddenBucketSQL is the predicate (over elitea_storage.buckets columns) for a
// bucket no person ever sees: the project's workspace bucket (ADR-0034
// decision 3), found by type whatever it is called, and the platform's own
// index result bucket (#2167: index runs and toolkit discovery keep internal
// objects there, never a person's files). The index bucket is matched by its
// reserved name AND the system type, so a person-made bucket of that name
// (which creation refuses) could never be hidden by it.
const hiddenBucketSQL = `(bucket_type = 'workspace' OR (bucket_type = 'system' AND name IN ('` + indexArtifactBucketName + `', '` + ProjectBackupBucketName + `')))`

// IsWorkspaceBucket reports whether name is a hidden bucket: the project's
// workspace bucket (ADR-0034 decision 3) or the internal index result bucket
// (#2167). Every artifact gate asks it before the access list, so a hidden
// bucket answers 404 whatever it is called.
func (r *ArtifactBucketsRepository) IsWorkspaceBucket(ctx context.Context, projectID objectids.ProjectID, name string) (bool, error) {
	if r.pool == nil {
		return false, nil
	}
	var hidden bool
	if err := r.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_storage.buckets
               WHERE project_id = $1 AND name = $2 AND deleted_at IS NULL AND `+hiddenBucketSQL+`)`,
		projectID, name).Scan(&hidden); err != nil {
		return false, fmt.Errorf("read workspace bucket: %w", err)
	}
	return hidden, nil
}
