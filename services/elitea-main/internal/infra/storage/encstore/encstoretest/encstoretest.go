// Package encstoretest holds an in-memory object store and a fixed key source for
// the tests of the encrypting store and of the storage conformance suite. The
// bytes are faked; what the tests prove is the behaviour of encstore.
package encstoretest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// Keys is a key source in memory. It makes version 1 of a project on its first
// write, like objectkeys.Store, and refuses the projects that are Gone.
type Keys struct {
	mu      sync.Mutex
	raw     map[objcrypt.KeyRef][]byte
	Gone    map[objectids.ProjectID]bool
	Failure error // when set, every call fails with it
	Writes  int
	Reads   int
}

// NewKeys makes an empty key source.
func NewKeys() *Keys {
	return &Keys{raw: map[objcrypt.KeyRef][]byte{}, Gone: map[objectids.ProjectID]bool{}}
}

// Bytes is the raw key of a reference, so that a test can search for it.
func (k *Keys) Bytes(ref objcrypt.KeyRef) []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	return bytes.Clone(k.raw[ref])
}

// Count is the number of keys that were made.
func (k *Keys) Count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.raw)
}

// ForWrite gives the key of version 1, and makes it first.
func (k *Keys) ForWrite(_ context.Context, project objectids.ProjectID) (*objcrypt.ProjectKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.Writes++
	if k.Failure != nil {
		return nil, k.Failure
	}
	if k.Gone[project] {
		return nil, errors.New("the project does not exist")
	}
	ref := objcrypt.KeyRef{Project: project, Version: 1}
	if _, ok := k.raw[ref]; !ok {
		raw := make([]byte, objcrypt.KeySize)
		_, _ = rand.Read(raw)
		k.raw[ref] = raw
	}
	return objcrypt.NewProjectKey(ref, k.raw[ref])
}

// ForRead gives the key version that an object names.
func (k *Keys) ForRead(_ context.Context, project objectids.ProjectID, version uint32) (*objcrypt.ProjectKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.Reads++
	if k.Failure != nil {
		return nil, k.Failure
	}
	ref := objcrypt.KeyRef{Project: project, Version: version}
	raw, ok := k.raw[ref]
	if !ok || k.Gone[project] {
		return nil, errors.New("the project has no key with this version")
	}
	return objcrypt.NewProjectKey(ref, raw)
}

type object struct {
	data     []byte
	etag     string
	modified time.Time
}

// Store is an object store in memory with the semantics of the backends: ranges
// end inclusive, a missing object is storage.ErrNotFound, names in a list are
// relative to the bucket prefix.
type Store struct {
	mu      sync.Mutex
	objects map[string]*object
	counter int
	// Counts of the operations that a test asserts on.
	Gets, Puts, Stats, Lists, Presigns, Multiparts int
	// FailPut makes Put fail after it has read the body.
	FailPut error
	// GetHook runs before each Get, with the number that Get will have.
	GetHook func(n int)
	// CopyHook runs at the start of Copy, before the source is read.
	CopyHook func()
}

// New makes an empty store.
func New() *Store { return &Store{objects: map[string]*object{}} }

func name(ref storage.ObjectRef) string { return ref.StorageKey("") }

// Seed stores bytes directly, as a file from before the encryption.
func (s *Store) Seed(ref storage.ObjectRef, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.put(ref, data)
}

func (s *Store) put(ref storage.ObjectRef, data []byte) *object {
	s.counter++
	o := &object{data: bytes.Clone(data), etag: strconv.Itoa(s.counter), modified: time.Now()}
	s.objects[name(ref)] = o
	return o
}

// Raw is what is stored under ref.
func (s *Store) Raw(ref storage.ObjectRef) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[name(ref)]
	if !ok {
		return nil, false
	}
	return bytes.Clone(o.data), true
}

// Tamper changes the stored bytes of ref with change, and gives it a new ETag.
func (s *Store) Tamper(ref storage.ObjectRef, change func([]byte) []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objects[name(ref)]
	s.put(ref, change(bytes.Clone(o.data)))
}

// Count is the number of stored objects.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}

// Contains reports whether any stored object holds needle.
func (s *Store) Contains(needle []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.objects {
		if bytes.Contains(o.data, needle) {
			return true
		}
	}
	return false
}

func (s *Store) Put(_ context.Context, ref storage.ObjectRef, body io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	data, err := io.ReadAll(body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Puts++
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if opts.ContentLength >= 0 && int64(len(data)) != opts.ContentLength {
		return storage.ObjectInfo{}, fmt.Errorf("the body has %d bytes, the length said %d", len(data), opts.ContentLength)
	}
	if s.FailPut != nil {
		return storage.ObjectInfo{}, s.FailPut
	}
	o := s.put(ref, data)
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(data)), ETag: o.etag, LastModified: o.modified}, nil
}

func (s *Store) Get(_ context.Context, ref storage.ObjectRef, rng *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	if s.GetHook != nil {
		s.GetHook(s.getCount() + 1) // before the read, outside the lock: it may change an object
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Gets++
	o, ok := s.objects[name(ref)]
	if !ok {
		return nil, storage.ObjectInfo{}, storage.ErrNotFound
	}
	total := int64(len(o.data))
	data := o.data
	if rng != nil {
		end := rng.End
		if end < 0 || end >= total {
			end = total - 1
		}
		if rng.Start < 0 || rng.Start > end {
			return nil, storage.ObjectInfo{}, errors.New("the range is not satisfiable")
		}
		data = o.data[rng.Start : end+1]
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(data))), storage.ObjectInfo{
		Key: ref.Key(), Size: int64(len(data)), TotalSize: total, ETag: o.etag, LastModified: o.modified,
	}, nil
}

func (s *Store) getCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Gets
}

func (s *Store) Stat(_ context.Context, ref storage.ObjectRef) (storage.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Stats++
	o, ok := s.objects[name(ref)]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(o.data)), ETag: o.etag, LastModified: o.modified}, nil
}

func (s *Store) Delete(_ context.Context, ref storage.ObjectRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, name(ref))
	return nil
}

func (s *Store) DeleteBatch(ctx context.Context, refs []storage.ObjectRef) (storage.BatchResult, error) {
	var result storage.BatchResult
	for _, ref := range refs {
		_ = s.Delete(ctx, ref)
		result.Deleted = append(result.Deleted, ref.Key())
	}
	return result, nil
}

func (s *Store) List(_ context.Context, q storage.ListQuery) (storage.ListPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Lists++
	base := q.Bucket.BucketPrefix("")
	var names []string
	for stored := range s.objects {
		if strings.HasPrefix(stored, base+q.KeyPrefix) {
			names = append(names, stored)
		}
	}
	sort.Strings(names)
	var page storage.ListPage
	for _, stored := range names {
		o := s.objects[stored]
		page.Objects = append(page.Objects, storage.ObjectInfo{
			Key: strings.TrimPrefix(stored, base), Size: int64(len(o.data)), ETag: o.etag, LastModified: o.modified,
		})
	}
	return page, nil
}

func (s *Store) PresignGet(_ context.Context, ref storage.ObjectRef, _ time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Presigns++
	return "https://store.test/get/" + name(ref), nil
}

func (s *Store) PresignPut(_ context.Context, ref storage.ObjectRef, _ time.Duration, _ storage.PutOptions) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Presigns++
	return "https://store.test/put/" + name(ref), nil
}

func (s *Store) StartMultipart(context.Context, storage.ObjectRef, storage.PutOptions) (storage.UploadID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Multiparts++
	return "upload-1", nil
}

func (s *Store) PresignPart(_ context.Context, ref storage.ObjectRef, _ storage.UploadID, part int32, _ time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Multiparts++
	return fmt.Sprintf("https://store.test/part/%d/%s", part, name(ref)), nil
}

func (s *Store) CompleteMultipart(context.Context, storage.ObjectRef, storage.UploadID, []storage.Part) (storage.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Multiparts++
	return storage.ObjectInfo{}, nil
}

func (s *Store) AbortMultipart(context.Context, storage.ObjectRef, storage.UploadID) error {
	return nil
}

func (s *Store) Capabilities() storage.Capabilities {
	return storage.Capabilities{Presign: true, NativeMultipart: true, ServerSideCopy: true, ChecksumSHA256: true}
}

// Copy copies inside the store, as a backend does.
func (s *Store) Copy(_ context.Context, src, dst storage.ObjectRef) (storage.ObjectInfo, error) {
	if s.CopyHook != nil {
		s.CopyHook() // a change of the source between a check and the copy
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[name(src)]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	copied := s.put(dst, o.data)
	return storage.ObjectInfo{Key: dst.Key(), Size: int64(len(copied.data)), ETag: copied.etag}, nil
}

var (
	_ storage.ObjectStore  = (*Store)(nil)
	_ storage.ObjectCopier = (*Store)(nil)
)
