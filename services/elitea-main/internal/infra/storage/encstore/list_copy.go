package encstore

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectmetrics"
)

// listWorkers is how many objects of one page are asked for their first bytes at
// the same time.
const listWorkers = 16

// List answers the sizes of the plaintext. A list of the store below shows the
// stored length, which is longer. An entry of a private bucket that can be
// encrypted (it holds at least a header and a tag) is asked for its first bytes
// once per name and ETag, 16 at a time.
func (s *Store) List(ctx context.Context, q storage.ListQuery) (storage.ListPage, error) {
	page, err := s.inner.List(ctx, q)
	if err != nil {
		return page, err
	}
	type job struct {
		index int
		ref   storage.ObjectRef
		d     decision
	}
	var jobs []job
	for i, object := range page.Objects {
		if object.Size < minStored {
			continue
		}
		ref, ok := listedRef(q.Bucket, object.Key)
		if !ok {
			continue
		}
		if d := classify(ref); d.treatment == Encrypt && d.err == nil {
			jobs = append(jobs, job{index: i, ref: ref, d: d})
		}
	}
	if len(jobs) == 0 {
		return page, nil
	}
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		failures []error
		queue    = make(chan job)
	)
	for range min(listWorkers, len(jobs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				object := page.Objects[j.index] // a copy: this worker owns the index
				_, encrypted, err := s.headerOf(ctx, j.ref, j.d, object)
				switch {
				case errors.Is(err, storage.ErrNotFound):
					continue // deleted since the page was made: the entry stays as it was
				case err != nil:
					mu.Lock()
					failures = append(failures, err)
					mu.Unlock()
					continue
				case !encrypted:
					continue
				}
				total, err := objcrypt.PlaintextLength(object.Size)
				if err != nil {
					mu.Lock()
					failures = append(failures, s.unreadable(ctx, j.d, objectmetrics.ReasonTag, err))
					mu.Unlock()
					continue
				}
				page.Objects[j.index].Size = total
				page.Objects[j.index].DigestSHA256 = nil
			}
		}()
	}
	for _, j := range jobs {
		queue <- j
	}
	close(queue)
	wg.Wait()
	if len(failures) > 0 {
		return storage.ListPage{}, errors.Join(failures...)
	}
	return page, nil
}

// listedRef is the reference of an entry of a list. The project reference of a
// whole project lists names inside the project ("b/<bucket>/o/<key>").
func listedRef(bucket storage.ObjectRef, name string) (storage.ObjectRef, bool) {
	var (
		ref storage.ObjectRef
		err error
	)
	switch {
	case bucket.Bucket() == "":
		return bucket.Named(name), true
	case bucket.ProjectID() == storage.PlatformScopeID:
		ref, err = storage.NewPlatformObjectRef(bucket.Bucket(), name)
	default:
		ref, err = storage.NewObjectRef(bucket.ProjectID(), bucket.Bucket(), name)
	}
	return ref, err == nil
}

// Copy copies inside the store only when the encrypted bytes can stay as they
// are: both names are private, of the same project and the same data class, and
// the source is an encrypted object. The envelope does not name the object, so
// such a copy opens under its new name, which is what the GUID copies and a move
// inside a bucket need. Every other copy answers storage.ErrNotSupported, and
// the caller makes it by reading and writing through this store: the source is
// decrypted, and the destination is encrypted under its own project key, or
// written as before when its class is not encrypted. So no copy puts plain
// bytes into an encrypted class, and none puts ciphertext where a reader
// expects a file.
func (s *Store) Copy(ctx context.Context, src, dst storage.ObjectRef) (storage.ObjectInfo, error) {
	from, to := classify(src), classify(dst)
	if from.treatment != Encrypt && to.treatment != Encrypt {
		return storage.CopyObject(ctx, s.inner, src, dst)
	}
	if from.treatment != Encrypt || to.treatment != Encrypt || from.err != nil || to.err != nil ||
		from.project != to.project || from.class != to.class {
		return storage.ObjectInfo{}, s.refuse(ctx, to, "copy", "", fmt.Errorf("%w: the copy goes through a read and a write", storage.ErrNotSupported))
	}
	stat, err := s.inner.Stat(ctx, src)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	_, encrypted, err := s.headerOf(ctx, src, from, stat)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if !encrypted {
		// A plain source in a class that is encrypted: the copy must encrypt it.
		return storage.ObjectInfo{}, s.refuse(ctx, to, "copy", "", fmt.Errorf("%w: the source is not encrypted", storage.ErrNotSupported))
	}
	info, err := storage.CopyObject(ctx, s.inner, src, dst)
	if err != nil {
		return info, err
	}
	if total, err := objcrypt.PlaintextLength(info.Size); err == nil {
		info.Size = total
	}
	info.DigestSHA256 = nil
	objectmetrics.Operation(ctx, to.class.String(), "copy", objectmetrics.OutcomeSuccess)
	return info, nil
}
