package projectbackup

import (
	"context"
	"errors"
	"io"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// ObjectBlobs keeps archives in the hidden system bucket of the project. The
// bucket row is created on first use, so the delete of the project purges the
// bytes with the other buckets.
type ObjectBlobs struct {
	Store storage.ObjectStore
	// Ensure makes the bucket row of a project. It is idempotent.
	Ensure func(ctx context.Context, project objectids.ProjectID) error
}

func (b ObjectBlobs) ref(project, key string) (storage.ObjectRef, error) {
	return storage.NewObjectRef(project, BucketName, key)
}

// Put stores the bytes. size is -1 when it is not known.
func (b ObjectBlobs) Put(ctx context.Context, project, key string, r io.Reader, size int64) error {
	if b.Store == nil {
		return errors.New("projectbackup: no object store")
	}
	id, ok := objectids.Param[objectids.ProjectID](project)
	if !ok {
		return errors.New("projectbackup: the project id is not valid")
	}
	if b.Ensure != nil {
		if err := b.Ensure(ctx, id); err != nil {
			return err
		}
	}
	ref, err := b.ref(project, key)
	if err != nil {
		return err
	}
	_, err = b.Store.Put(ctx, ref, r, storage.PutOptions{ContentType: "application/octet-stream", ContentLength: size})
	return err
}

// Get opens the bytes.
func (b ObjectBlobs) Get(ctx context.Context, project, key string) (io.ReadCloser, error) {
	if b.Store == nil {
		return nil, errors.New("projectbackup: no object store")
	}
	ref, err := b.ref(project, key)
	if err != nil {
		return nil, err
	}
	body, _, err := b.Store.Get(ctx, ref, nil)
	return body, err
}

// Delete removes the bytes. A missing object is not an error.
func (b ObjectBlobs) Delete(ctx context.Context, project, key string) error {
	if b.Store == nil {
		return nil
	}
	ref, err := b.ref(project, key)
	if err != nil {
		return err
	}
	return b.Store.Delete(ctx, ref)
}
