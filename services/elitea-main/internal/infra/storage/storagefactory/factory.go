// Package storagefactory builds the object store of a deployment from its
// configuration. It lives in a package of its own: s3, azure and gcs each import
// internal/infra/storage, so a factory inside that package would import them back
// and make a cycle. elitea-main and elitea-migrate both build the same store.
package storagefactory

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/azure"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/gcs"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/s3"
)

// WorkspaceBucketEnv names a dedicated bucket for the workspace store (ADR-0034
// decision 3), on the same backend and credentials.
const WorkspaceBucketEnv = "STORAGE_WORKSPACE_BUCKET"

// New dispatches to the backend constructor that cfg.Backend names. The store is
// always storage.Instrument-wrapped (S18): every call site gets the OTel
// instruments and the delete-audit logging with no step of its own.
//
// copies, when not nil, keeps the second copy of every project object under a
// name with the project's GUID (issue 4471). It sits below the instruments, so one
// platform operation is measured and audited once.
func New(ctx context.Context, cfg storage.Config, copies *guidnames.Set) (storage.ObjectStore, error) {
	var (
		store storage.ObjectStore
		err   error
	)
	switch cfg.Backend {
	case "s3":
		store, err = s3.New(ctx, s3.Config{
			Endpoint:       cfg.S3.Endpoint,
			AccessKey:      cfg.S3.AccessKey,
			SecretKey:      cfg.S3.SecretKey,
			Region:         cfg.S3.Region,
			ForcePathStyle: cfg.S3.ForcePathStyle,
			Bucket:         cfg.S3.Bucket,
			KeyPrefix:      cfg.S3.KeyPrefix,
			NoPresign:      cfg.S3.NoPresign,
		})
	case "azure":
		store, err = azure.New(ctx, azure.Config{
			Account:       cfg.Azure.Account,
			Key:           cfg.Azure.Key,
			ContainerName: cfg.Azure.ContainerName,
			Endpoint:      cfg.Azure.Endpoint,
			KeyPrefix:     cfg.Azure.KeyPrefix,
		})
	case "gcs":
		store, err = gcs.New(ctx, gcs.Config{
			Bucket:          cfg.GCS.Bucket,
			CredentialsFile: cfg.GCS.CredentialsFile,
			Endpoint:        cfg.GCS.Endpoint,
			KeyPrefix:       cfg.GCS.KeyPrefix,
		})
	default:
		return nil, fmt.Errorf("storage: unrecognised backend %q", cfg.Backend)
	}
	if err != nil {
		return nil, err
	}
	if copies != nil {
		if store, err = copies.Wrap(ctx, store, cfg); err != nil {
			return nil, err
		}
	}
	return storage.Instrument(store, cfg.Backend), nil
}

// Physical lists the physical buckets of a deployment: its own (STORAGE_CONTAINER)
// and, when STORAGE_WORKSPACE_BUCKET names another one, the dedicated workspace
// bucket on the same backend and credentials. Each holds project objects.
func Physical(cfg storage.Config, lookup func(string) (string, bool)) []storage.Config {
	out := []storage.Config{cfg}
	dedicated, _ := lookup(WorkspaceBucketEnv)
	if dedicated == "" || dedicated == cfg.Container {
		return out
	}
	other := cfg
	other.Container = dedicated
	other.S3.Bucket = dedicated
	other.Azure.ContainerName = dedicated
	other.GCS.Bucket = dedicated
	return append(out, other)
}
