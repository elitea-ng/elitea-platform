package main

import (
	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/storagefactory"
)

// newObjectStore dispatches to the concrete backend constructor named by
// cfg.Backend. The code lives in storagefactory, which elitea-migrate uses too
// (s3, azure and gcs import internal/infra/storage, so the factory cannot be in
// that package: it would import them back).
//
// The returned store is always storage.Instrument-wrapped (S18) — every
// call site that obtains an ObjectStore through this constructor gets the
// OTel instruments and delete-audit logging for free, with no separate
// wiring step to remember at each of them.
//
// copies, when not nil, keeps the second copy of every project object under a
// name with the project's GUID (issue 4471). It sits below the instruments, so
// one platform operation is measured and audited once.
func newObjectStore(ctx context.Context, cfg storage.Config, copies *guidnames.Set) (storage.ObjectStore, error) {
	return storagefactory.New(ctx, cfg, copies)
}
