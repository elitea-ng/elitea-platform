package projectbackup_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore/encstoretest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// The archives of a project backup are written by ObjectBlobs through the object
// store, so with encryption on they are encrypted at rest under the project key
// (class 13), and they read back as written. A backup that a person sealed with a
// passphrase is encrypted twice; this proves the platform layer.
func TestBackupArchivesAreEncryptedAtRestWhenEncryptionIsOn(t *testing.T) {
	backend := encstoretest.New()
	store, err := encstore.New(backend, encstoretest.NewKeys(), encstore.Options{EncryptWrites: true})
	require.NoError(t, err)
	blobs := projectbackup.ObjectBlobs{Store: store}
	project := objectids.ProjectIDFromTestNumber(5)
	archive := bytes.Repeat([]byte("the content of a backup, readable by nobody who reads the bucket "), 50)

	require.NoError(t, blobs.Put(context.Background(), project.String(), "archives/one", bytes.NewReader(archive), int64(len(archive))))

	ref, err := storage.NewObjectRef(project.String(), projectbackup.BucketName, "archives/one")
	require.NoError(t, err)
	stored, ok := backend.Raw(ref)
	require.True(t, ok)
	require.True(t, objcrypt.HasMagic(stored), "the stored archive is encrypted")
	require.False(t, backend.Contains([]byte("the content of a backup")), "no plain text in the bucket")

	body, err := blobs.Get(context.Background(), project.String(), "archives/one")
	require.NoError(t, err)
	defer func() { _ = body.Close() }()
	got, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, archive, got)
}
