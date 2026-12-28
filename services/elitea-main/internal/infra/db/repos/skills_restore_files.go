package repos

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// StageSkillFileBlob writes the bytes of one skill package file, content
// addressed, before the transaction that names them (project restore, issue
// 3920). A blob that no row names is removed by the orphan sweep, so a restore
// that fails leaves nothing visible. The backend checks the hash.
func StageSkillFileBlob(ctx context.Context, store storage.ObjectStore, projectID string, entry skills.SkillFileEntry, body io.Reader) error {
	if store == nil {
		return fmt.Errorf("skills: no object store for the skill files")
	}
	ref, err := storage.NewObjectRef(projectID, skills.SkillFilesBucket, entry.SHA256)
	if err != nil {
		return err
	}
	if info, statErr := store.Stat(ctx, ref); statErr == nil && info.Size == entry.Size {
		return nil
	}
	digest, err := hex.DecodeString(entry.SHA256)
	if err != nil {
		return err
	}
	_, err = store.Put(ctx, ref, body, storage.PutOptions{
		ContentType: entry.ContentType, ContentLength: entry.Size, ChecksumSHA256: digest,
	})
	return err
}

// AttachSkillVersionFiles writes the file rows of one skill version that a
// restore made, counts the blobs and sets the manifest hash. It runs in the
// caller's transaction, and takes the same project lock as every file write.
func AttachSkillVersionFiles(ctx context.Context, tx pgx.Tx, projectID, versionID string, entries []skills.SkillFileEntry) error {
	if len(entries) == 0 {
		return nil
	}
	pid, err := acquireSkillFilesWriteLock(ctx, tx, projectID)
	if err != nil {
		return err
	}
	schema, err := tenantschema.Quote(projectID)
	if err != nil {
		return err
	}
	data := make([]skills.SkillPackageFileData, 0, len(entries))
	for _, entry := range entries {
		data = append(data, skills.SkillPackageFileData{Entry: entry})
	}
	if err := skills.ValidatePackageEntries(data); err != nil {
		return err
	}
	if err := insertVersionFilesInTx(ctx, tx, schema, pid, versionID, data); err != nil {
		return err
	}
	_, err = recomputeManifestInTx(ctx, tx, schema, versionID)
	return err
}
