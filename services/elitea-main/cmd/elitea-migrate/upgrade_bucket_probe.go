package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/storagefactory"
)

// probeBucketName is the bucket of the probe object. It is in the platform
// scope (p/platform/b/...), so no project name can collide with it, and the
// pass that copies the stored objects of a project never lists it.
const probeBucketName = "upgrade-probe"

// probeStoreAccess does with ONE object what the upgrade does with all of them:
// write, list, read and delete. It is the check that the identity of the
// upgrade job can really use the bucket (a wrong binding of a cloud identity
// passes every check of the settings and fails in the middle of the window).
// The object lives under a prefix of its own and is deleted at the end, also
// when a step failed. The text names the step that was refused and never a
// secret.
func probeStoreAccess(ctx context.Context, store storage.ObjectStore, container string) (err error) {
	var tag [8]byte
	if _, err := rand.Read(tag[:]); err != nil {
		return fmt.Errorf("make the name of the probe object: %w", err)
	}
	prefix := "run-" + hex.EncodeToString(tag[:]) + "/"
	ref, err := storage.NewPlatformObjectRef(probeBucketName, prefix+"probe.txt")
	if err != nil {
		return err
	}
	bucket, err := storage.NewPlatformBucketRef(probeBucketName)
	if err != nil {
		return err
	}
	refused := func(step string, cause error) error {
		return fmt.Errorf("the object store %q refused to %s with the identity of the upgrade job: %w. "+
			"The upgrade needs list, read, write and delete on the bucket; check the credentials or the binding of the cloud identity of the job. Nothing was changed",
			container, step, cause)
	}
	body := []byte("elitea upgrade access probe " + hex.EncodeToString(tag[:]))
	written := false
	defer func() {
		if !written {
			return
		}
		// The context of the check may be over; a leftover object is small and
		// has its own prefix.
		cleanup := context.WithoutCancel(ctx)
		if derr := store.Delete(cleanup, ref); derr != nil && err == nil {
			err = refused("delete the probe object", derr)
		}
	}()
	if _, err := store.Put(ctx, ref, bytes.NewReader(body), storage.PutOptions{ContentType: "text/plain", ContentLength: int64(len(body))}); err != nil {
		return refused("write an object", err)
	}
	written = true
	page, err := store.List(ctx, storage.ListQuery{Bucket: bucket, KeyPrefix: prefix, MaxKeys: 10})
	if err != nil {
		return refused("list objects", err)
	}
	if len(page.Objects) != 1 {
		return fmt.Errorf("the object store %q lists %d objects under the probe prefix after one was written; the upgrade cannot count or copy the stored objects of a store that lists like this", container, len(page.Objects))
	}
	reader, _, err := store.Get(ctx, ref, nil)
	if err != nil {
		return refused("read an object", err)
	}
	got, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		return refused("read an object", readErr)
	}
	if !bytes.Equal(got, body) {
		return fmt.Errorf("the object store %q returned other bytes than were written to the probe object", container)
	}
	if err := store.Delete(ctx, ref); err != nil {
		return refused("delete an object", err)
	}
	written = false
	if _, err := store.Stat(ctx, ref); !errors.Is(err, storage.ErrNotFound) {
		if err == nil {
			return fmt.Errorf("the object store %q still holds the probe object after it was deleted", container)
		}
		return refused("check that the probe object is gone", err)
	}
	return nil
}

// checkBuckets probes every physical store (the artifact bucket and a separate
// workspace bucket) with the settings of the job. open is storagefactory.New in
// production.
func checkBuckets(ctx context.Context, lookup func(string) (string, bool), open func(context.Context, storage.Config) (storage.ObjectStore, error)) []error {
	cfg, err := storage.ConfigFromEnv(lookup)
	if err != nil {
		return []error{fmt.Errorf("the object store is enabled and its settings are not usable: %w", err)}
	}
	var out []error
	for _, physical := range storagefactory.Physical(cfg, lookup) {
		store, err := open(ctx, physical)
		if err != nil {
			out = append(out, fmt.Errorf("the object store %q cannot be opened with the identity of the upgrade job: %w", physical.Container, err))
			continue
		}
		if err := probeStoreAccess(ctx, store, physical.Container); err != nil {
			out = append(out, err)
		}
	}
	return out
}
