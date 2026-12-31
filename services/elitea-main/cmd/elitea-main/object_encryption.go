package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
)

// objectEncryptionRoot is the one place that picks the root of the project keys.
// Today it is the vault key ring. A change that adds other roots replaces this
// function and the provider name, and nothing else in this file.
func objectEncryptionRoot(ring *vaultkey.Ring) (provider string, root objcrypt.RootWrapper, err error) {
	if ring == nil {
		return "", nil, nil
	}
	ringRoot, err := objectkeys.NewRingRoot(ring)
	if err != nil {
		return "", nil, err
	}
	return objectkeys.ProviderRing, ringRoot, nil
}

// withObjectEncryption applies ELITEA_OBJECT_ENCRYPTION (ADR-0063).
//
//   - off (unset, or empty): the store is returned as it is. Nothing is added to
//     any path, and the bytes are the bytes of before. The start is refused when
//     project keys exist: the files that are encrypted could not be read, and new
//     files would be written in plain text without anybody having decided it.
//   - on: the start is refused when the root cannot open a stored key.
func withObjectEncryption(ctx context.Context, store storage.ObjectStore, db objectkeys.DB, ring *vaultkey.Ring, _ *slog.Logger) (storage.ObjectStore, error) {
	mode, err := objectkeys.ModeFromEnv(os.LookupEnv)
	if err != nil {
		return nil, err
	}
	provider, root, err := objectEncryptionRoot(ring)
	if err != nil {
		return nil, err
	}
	if err := objectkeys.CheckStart(ctx, db, mode, provider, root); err != nil {
		return nil, fmt.Errorf("object encryption: %w", err)
	}
	return store, nil
}
