package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// memStore is an object store in memory. The calls the probe does not make are
// the nil interface: a call to one panics, which fails the test.
type memStore struct {
	storage.ObjectStore
	objects map[string][]byte
	// failOn names the operation that is refused ("put", "list", "get", "delete").
	failOn string
	// corrupt makes a read return other bytes.
	corrupt bool
	// keepAfterDelete makes a delete do nothing.
	keepAfterDelete bool
	deleted         int
}

var errDenied = errors.New("AccessDenied: the identity may not do this")

func newMem(failOn string) *memStore { return &memStore{objects: map[string][]byte{}, failOn: failOn} }

func (m *memStore) Put(_ context.Context, ref storage.ObjectRef, body io.Reader, _ storage.PutOptions) (storage.ObjectInfo, error) {
	if m.failOn == "put" {
		return storage.ObjectInfo{}, errDenied
	}
	data, _ := io.ReadAll(body)
	m.objects[ref.StorageKey("")] = data
	return storage.ObjectInfo{Size: int64(len(data))}, nil
}

func (m *memStore) List(_ context.Context, q storage.ListQuery) (storage.ListPage, error) {
	if m.failOn == "list" {
		return storage.ListPage{}, errDenied
	}
	var page storage.ListPage
	for key := range m.objects {
		if strings.Contains(key, q.KeyPrefix) {
			page.Objects = append(page.Objects, storage.ObjectInfo{Key: key})
		}
	}
	return page, nil
}

func (m *memStore) Get(_ context.Context, ref storage.ObjectRef, _ *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	if m.failOn == "get" {
		return nil, storage.ObjectInfo{}, errDenied
	}
	data, ok := m.objects[ref.StorageKey("")]
	if !ok {
		return nil, storage.ObjectInfo{}, storage.ErrNotFound
	}
	if m.corrupt {
		data = []byte("other")
	}
	return io.NopCloser(bytes.NewReader(data)), storage.ObjectInfo{}, nil
}

func (m *memStore) Delete(_ context.Context, ref storage.ObjectRef) error {
	if m.failOn == "delete" {
		return errDenied
	}
	m.deleted++
	if !m.keepAfterDelete {
		delete(m.objects, ref.StorageKey(""))
	}
	return nil
}

func (m *memStore) Stat(_ context.Context, ref storage.ObjectRef) (storage.ObjectInfo, error) {
	if _, ok := m.objects[ref.StorageKey("")]; !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return storage.ObjectInfo{}, nil
}

func TestTheProbeLeavesNothingBehindWhenTheStoreWorks(t *testing.T) {
	store := newMem("")
	require.NoError(t, probeStoreAccess(t.Context(), store, "bucket-a"))
	require.Empty(t, store.objects)
	require.Equal(t, 1, store.deleted)
}

func TestTheProbeNamesTheOperationTheIdentityMayNotDo(t *testing.T) {
	for op, words := range map[string]string{
		"put": "write an object", "list": "list objects", "get": "read an object", "delete": "delete an object",
	} {
		t.Run(op, func(t *testing.T) {
			store := newMem(op)
			err := probeStoreAccess(t.Context(), store, "bucket-a")
			require.Error(t, err)
			require.Contains(t, err.Error(), words)
			require.Contains(t, err.Error(), "bucket-a")
			require.Contains(t, err.Error(), "Nothing was changed")
			require.ErrorIs(t, err, errDenied)
		})
	}
}

func TestTheProbeDeletesItsObjectAlsoWhenAStepFailed(t *testing.T) {
	store := newMem("get")
	require.Error(t, probeStoreAccess(t.Context(), store, "bucket-a"))
	require.Empty(t, store.objects, "the object written before the refused read is deleted")
}

func TestTheProbeRefusesAStoreThatChangesOrKeepsTheObject(t *testing.T) {
	changed := newMem("")
	changed.corrupt = true
	require.ErrorContains(t, probeStoreAccess(t.Context(), changed, "bucket-a"), "other bytes")

	kept := newMem("")
	kept.keepAfterDelete = true
	require.ErrorContains(t, probeStoreAccess(t.Context(), kept, "bucket-a"), "still holds the probe object")
}

func TestEveryPhysicalBucketIsProbed(t *testing.T) {
	env := map[string]string{
		"STORAGE_BACKEND": "gcs", "STORAGE_CONTAINER": "main-bucket", "STORAGE_WORKSPACE_BUCKET": "work-bucket",
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	stores := map[string]*memStore{"main-bucket": newMem(""), "work-bucket": newMem("put")}
	problems := checkBuckets(t.Context(), lookup, func(_ context.Context, cfg storage.Config) (storage.ObjectStore, error) {
		return stores[cfg.Container], nil
	})
	require.Len(t, problems, 1, "only the workspace bucket is refused")
	require.ErrorContains(t, problems[0], "work-bucket")
	require.Equal(t, 1, stores["main-bucket"].deleted, "the first bucket was probed too")

	env["STORAGE_BACKEND"] = ""
	problems = checkBuckets(t.Context(), lookup, nil)
	require.Len(t, problems, 1)
	require.ErrorContains(t, problems[0], "settings are not usable")
}
