package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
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

// objectSecuritySignals turns a refused object into a log line. The counter is made by
// the store. No key, no path and no content is in the line.
type objectSecuritySignals struct{ logger *slog.Logger }

func (s objectSecuritySignals) Refused(ctx context.Context, reason string, class objcrypt.DataClass) {
	s.logger.WarnContext(ctx, "an encrypted object was refused", "reason", reason, "class", class.String())
}

// withObjectEncryption applies ELITEA_OBJECT_ENCRYPTION (ADR-0063).
//
//   - off (unset, or empty): the store is returned as it is. Nothing is added to
//     any path, and the bytes are the bytes of before. The start is refused when
//     project keys exist: the files that are encrypted could not be read, and new
//     files would be written in plain text without anybody having decided it.
//   - on: the start is refused when the root cannot open a stored key. New files
//     of the private classes are encrypted. Files from before stay readable.
func withObjectEncryption(ctx context.Context, store storage.ObjectStore, db objectkeys.DB, ring *vaultkey.Ring, logger *slog.Logger) (storage.ObjectStore, error) {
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
	if mode == objectkeys.ModeOff {
		return store, nil
	}
	if root == nil {
		return nil, errors.New("object encryption: " + objectkeys.ModeEnv + "=on needs the vault key ring (ELITEA_KEYS_FILE or the application secret key): the project keys are wrapped by it")
	}
	keys, err := objectkeys.New(db, provider, root, objectkeys.Options{})
	if err != nil {
		return nil, fmt.Errorf("object encryption: %w", err)
	}
	encrypted, err := encstore.New(store, keys, encstore.Options{EncryptWrites: true, Signals: objectSecuritySignals{logger: logger}})
	if err != nil {
		return nil, fmt.Errorf("object encryption: %w", err)
	}
	logger.Info("object encryption is on: new private files are encrypted with a key per project")
	return encrypted, nil
}
