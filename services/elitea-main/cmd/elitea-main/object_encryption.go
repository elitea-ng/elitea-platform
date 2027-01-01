package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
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

// objectSecuritySignals reports an object that the store refused because its
// header names another project or another class than the caller is authorised
// for (somebody with write access to the bucket moved it). It writes a log line
// and an audit event that names the project of the caller, the class and the
// reason: never a key, a path, a file name or content. The store sends at most
// one a minute per project, class and reason.
//
// It is an audit event (action storage.object.refused), not a security signal
// type of its own: a new type needs the signal taxonomy, the client names and the
// reference documents, which is a separate change.
type objectSecuritySignals struct {
	logger   *slog.Logger
	recorder audit.Recorder
}

func (s objectSecuritySignals) Refused(ctx context.Context, project objectids.ProjectID, class objcrypt.DataClass, reason string, suppressed int) {
	s.logger.WarnContext(ctx, "an encrypted object was refused", "project_id", project, "reason", reason, "class", class.String(), "suppressed", suppressed)
	if s.recorder == nil {
		return
	}
	status := int32(http.StatusForbidden)
	event := audit.Event{
		EventType:      audit.EventTypeAdminTask,
		Action:         "storage.object.refused",
		StatusCode:     &status,
		EntityType:     "object",
		EntityName:     reason + ":" + class.String() + ":suppressed=" + strconv.Itoa(suppressed),
		CredentialKind: audit.CredentialKindSystem,
	}
	if project.Valid() {
		event.ProjectID = &project
	}
	s.recorder.Record(context.WithoutCancel(ctx), event)
}

// noProjectKeys is the key source of a replica that has no root: it can hold no
// key, so an encrypted object it is asked for is refused, never served raw.
type noProjectKeys struct{}

func (noProjectKeys) ForWrite(context.Context, objectids.ProjectID) (*objcrypt.ProjectKey, error) {
	return nil, errors.New("this replica has no root for project keys")
}

func (noProjectKeys) ForRead(context.Context, objectids.ProjectID, uint32) (*objcrypt.ProjectKey, error) {
	return nil, errors.New("this replica has no root for project keys")
}

// withObjectEncryption applies ELITEA_OBJECT_ENCRYPTION (ADR-0063). The store is
// ALWAYS wrapped, in both modes: an object that is encrypted is decrypted or
// refused, never served as its stored bytes, also by a replica that is still off
// during a rollout, or after the setting was put back.
//
//   - off (unset, or empty): the wrapper does not encrypt. Bytes are written as
//     before. Reads of what is not encrypted cost what they cost before: no
//     request is added to a size or a list while the installation has never had a
//     project key (the census asks the database every 30 seconds), and a whole read
//     looks at the start of the object in its own request. A range read and a
//     presigned address always look. When project keys exist the process still
//     starts and reads decrypt (the root must open the keys, as with on), and a new
//     private file is refused with a clear error, never written in plain text
//     beside encrypted ones: an operator who must stop encrypted writing in a
//     hurry keeps a running product. A warning is logged and the access posture
//     shows it. Writing again needs the setting on.
//   - on: the start is refused when the root cannot open a stored key. New files
//     of the private classes are encrypted. Files from before stay readable.
//
// Upgrade every replica first, then switch the setting on in a second rollout.
func withObjectEncryption(ctx context.Context, store storage.ObjectStore, db objectkeys.DB, ring *vaultkey.Ring, recorder audit.Recorder, logger *slog.Logger) (storage.ObjectStore, error) {
	mode, err := objectkeys.ModeFromEnv(os.LookupEnv)
	if err != nil {
		return nil, err
	}
	provider, root, err := objectEncryptionRoot(ring)
	if err != nil {
		return nil, err
	}
	keys, err := objectkeys.CheckStart(ctx, db, mode, provider, root)
	if err != nil {
		return nil, fmt.Errorf("object encryption: %w", err)
	}
	readOnly := mode == objectkeys.ModeOff && keys > 0
	var source encstore.Keys = noProjectKeys{}
	if root != nil {
		keys, err := objectkeys.New(db, provider, root, objectkeys.Options{})
		if err != nil {
			return nil, fmt.Errorf("object encryption: %w", err)
		}
		source = keys
	}
	if mode == objectkeys.ModeOn && root == nil {
		return nil, errors.New("object encryption: " + objectkeys.ModeEnv + "=on needs the vault key ring (ELITEA_KEYS_FILE or the application secret key): the project keys are wrapped by it")
	}
	wrapped, err := encstore.New(store, source, encstore.Options{
		EncryptWrites: mode == objectkeys.ModeOn,
		ReadOnly:      readOnly,
		Signals:       objectSecuritySignals{logger: logger, recorder: recorder},
		KeysExist:     objectkeys.NewCensus(db, objectkeys.DefaultCensusTTL).KeysExist,
	})
	if err != nil {
		return nil, fmt.Errorf("object encryption: %w", err)
	}
	if readOnly {
		logger.Warn("object encryption is off while project keys exist: encrypted private files are still read, and new private files are refused until "+objectkeys.ModeEnv+"=on", "project_keys", keys)
	}
	if mode == objectkeys.ModeOn {
		logger.Info("object encryption is on: new private files are encrypted with a key per project")
	}
	return wrapped, nil
}

// objectEncryptionOn says whether the setting is on, for the access posture.
func objectEncryptionOn(lookup func(string) (string, bool)) func() bool {
	mode, err := objectkeys.ModeFromEnv(lookup)
	return func() bool { return err == nil && mode == objectkeys.ModeOn }
}

// logReservedNamedBuckets says at start-up how many buckets a person made under a
// name that the platform keeps for its own files, which still get plain files. It
// logs a count and never a name or a project. The access posture shows the same
// number.
func logReservedNamedBuckets(ctx context.Context, db objectkeys.DB, logger *slog.Logger) {
	var count int64
	err := db.QueryRow(ctx, `
SELECT CASE WHEN to_regclass('elitea_storage.buckets') IS NULL THEN 0 ELSE (
  SELECT count(*) FROM elitea_storage.buckets
   WHERE deleted_at IS NULL AND bucket_type = 'local'
     AND (name = ANY($1::text[]) OR name LIKE $2 || '%')) END`,
		encstore.ReservedBucketNames(), encstore.ReservedBucketPrefix).Scan(&count)
	switch {
	case err != nil:
		logger.WarnContext(ctx, "object encryption: could not count the buckets under reserved names", "err", err)
	case count > 0:
		logger.WarnContext(ctx, "object encryption: buckets made by people under names that the platform keeps for its own files still get plain files; move their files to a bucket with another name",
			"buckets", count)
	}
}
