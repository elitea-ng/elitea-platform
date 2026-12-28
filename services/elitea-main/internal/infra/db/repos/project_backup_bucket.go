package repos

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// RequireProjectBackupBucket makes sure the project has its hidden system
// bucket for backup archives (issue 3920), creating it on first use as the
// index-artifacts bucket is. Because the bucket has a row, the project delete
// purges its objects with the other buckets.
func RequireProjectBackupBucket(ctx context.Context, buckets *ArtifactBucketsRepository, projectID objectids.ProjectID) error {
	row, err := buckets.GetBucket(ctx, projectID, ProjectBackupBucketName)
	if err == nil {
		_, err = requireSystemBucket(ctx, row, projectID)
		return err
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	_, err = buckets.CreateBucket(ctx, NewBucketInput{
		ProjectID: projectID, Name: ProjectBackupBucketName, DisplayName: ProjectBackupBucketName, BucketType: "system",
	})
	if errors.Is(err, storage.ErrAlreadyExists) {
		return nil
	}
	return err
}
