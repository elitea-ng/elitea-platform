package storage

import (
	"context"
	"fmt"
	"strings"
)

// The sandbox bundles and compiled snapshots lie in the platform bucket
// "sandbox-dependencies" under <sha256 of the tenant>/<project>/... (see
// NewSandboxBundleScope). Before the switch to GUIDs the project part was the
// project number. The upgrade does not move these objects: a new run builds the
// bundle again under the GUID. Nothing reads the old keys any more, and the
// clean-up of the old names is the only thing that removes them.

// sandboxOldKeyStore is the part of an ObjectStore the sweep uses.
type sandboxOldKeyStore interface {
	List(ctx context.Context, q ListQuery) (ListPage, error)
	DeleteBatch(ctx context.Context, refs []ObjectRef) (BatchResult, error)
}

// SweepOldSandboxKeys deletes the objects of the bucket "sandbox-dependencies"
// whose project part is a number: the form of before the switch to GUIDs. Keys
// of any other form are never touched. It answers how many objects it deleted;
// run it again after a failure, it finds only what is left.
func SweepOldSandboxKeys(ctx context.Context, store sandboxOldKeyStore) (int64, error) {
	bucket, err := NewPlatformBucketRef(sandboxBundleBucket)
	if err != nil {
		return 0, err
	}
	tenants, err := sandboxPrefixes(ctx, store, bucket, "")
	if err != nil {
		return 0, err
	}
	var deleted int64
	for _, tenant := range tenants {
		projects, err := sandboxPrefixes(ctx, store, bucket, tenant)
		if err != nil {
			return deleted, err
		}
		for _, project := range projects {
			segment := strings.TrimSuffix(strings.TrimPrefix(project, tenant), "/")
			if !projectNumberPattern.MatchString(segment) {
				continue
			}
			n, err := sandboxDeleteUnder(ctx, store, bucket, project)
			deleted += n
			if err != nil {
				return deleted, err
			}
		}
	}
	return deleted, nil
}

// sandboxPrefixes lists the folders directly under prefix.
func sandboxPrefixes(ctx context.Context, store sandboxOldKeyStore, bucket ObjectRef, prefix string) ([]string, error) {
	var out []string
	token := ""
	for {
		page, err := store.List(ctx, ListQuery{Bucket: bucket, KeyPrefix: prefix, Delimiter: "/", ContinuationToken: token})
		if err != nil {
			return nil, fmt.Errorf("list the sandbox bundles: %w", err)
		}
		out = append(out, page.CommonPrefixes...)
		if !page.IsTruncated {
			return out, nil
		}
		token = page.NextContinuationToken
	}
}

// sandboxDeleteUnder deletes every object under one folder.
func sandboxDeleteUnder(ctx context.Context, store sandboxOldKeyStore, bucket ObjectRef, prefix string) (int64, error) {
	var deleted int64
	for {
		// Always the first page: what was listed is gone, so no token is needed.
		page, err := store.List(ctx, ListQuery{Bucket: bucket, KeyPrefix: prefix, MaxKeys: 500})
		if err != nil {
			return deleted, fmt.Errorf("list the old sandbox keys: %w", err)
		}
		if len(page.Objects) == 0 {
			return deleted, nil
		}
		refs := make([]ObjectRef, 0, len(page.Objects))
		for _, object := range page.Objects {
			ref, err := NewPlatformObjectRef(sandboxBundleBucket, object.Key)
			if err != nil {
				return deleted, err
			}
			refs = append(refs, ref)
		}
		result, err := store.DeleteBatch(ctx, refs)
		deleted += int64(len(result.Deleted))
		if err != nil {
			return deleted, fmt.Errorf("delete the old sandbox keys: %w", err)
		}
		if len(result.Failed) > 0 {
			return deleted, fmt.Errorf("delete the old sandbox keys: %w", result.Failed[0].Err)
		}
		if len(result.Deleted) == 0 {
			return deleted, nil // nothing went, do not loop
		}
	}
}
