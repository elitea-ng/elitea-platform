package repos

// The content of a skill version that is not its name, instructions, tags and
// meta: the Agent Skills front matter, the run settings and the package files.
//
// Every path that makes a copy of a version in another row (the snapshot and the
// catalog copy of a publish, the copy that "Add to Agent" makes from the catalog)
// goes through the three functions here, so a column that a later migration adds
// to a version is added in one place. The "New version" path of this repository
// copies the same things inside its own transaction (CreateVersion).
//
// A copy has three steps, because the blobs of the package files live in an
// object store and each project has its own key space there:
//
//  1. ReadSkillVersionContent reads the rows of the source.
//  2. StageSkillVersionContent copies the blobs to the key space of the target
//     project, before the transaction. It holds no lock, and a blob that no row
//     names is removed by the orphan sweep.
//  3. WriteSkillVersionContentInTx writes the rows of the target and counts the
//     blobs, inside the transaction of the caller.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// SkillVersionContent is what a copy of a skill version carries besides its
// name, instructions, tags and meta.
type SkillVersionContent struct {
	// Frontmatter and RunSettings are the JSON text of the two columns. Nil is
	// the SQL NULL.
	Frontmatter []byte
	RunSettings []byte
	// Files are the manifest rows of the package files, in path order.
	Files []skills.SkillFileEntry
}

// SkillContentReader is the part of a pool or a transaction that the read needs.
type SkillContentReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ReadSkillVersionContent reads the front matter, the run settings and the
// package files of one version of a project.
func ReadSkillVersionContent(ctx context.Context, q SkillContentReader, projectID string, versionID objectids.SkillVersionID) (SkillVersionContent, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return SkillVersionContent{}, apierr.NotFound("project not found")
	}
	var content SkillVersionContent
	var frontmatter, runSettings *string
	if err := q.QueryRow(ctx, fmt.Sprintf(`
		SELECT frontmatter_json::text, run_settings::text FROM %s.skill_versions WHERE id = $1`, s), versionID).
		Scan(&frontmatter, &runSettings); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SkillVersionContent{}, apierr.NotFound("skill version not found")
		}
		return SkillVersionContent{}, fmt.Errorf("skills: read version content: %w", err)
	}
	if frontmatter != nil {
		content.Frontmatter = []byte(*frontmatter)
	}
	if runSettings != nil {
		content.RunSettings = []byte(*runSettings)
	}
	rows, err := q.Query(ctx, fmt.Sprintf(`
		SELECT path, path_lower, size_bytes, sha256, content_type, is_text
		FROM %s.skill_version_files WHERE skill_version_id = $1 ORDER BY path ASC`, s), versionID)
	if err != nil {
		return SkillVersionContent{}, fmt.Errorf("skills: read version files: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e skills.SkillFileEntry
		if err := rows.Scan(&e.Path, &e.PathLower, &e.Size, &e.SHA256, &e.ContentType, &e.IsText); err != nil {
			return SkillVersionContent{}, fmt.Errorf("skills: scan version file: %w", err)
		}
		content.Files = append(content.Files, e)
	}
	if err := rows.Err(); err != nil {
		return SkillVersionContent{}, fmt.Errorf("skills: iterate version files: %w", err)
	}
	return content, nil
}

// errSkillFilesNoStore is the answer when files must be copied and the process
// has no object store. The copy stops: a version without its files is not a copy.
func errSkillFilesNoStore() error {
	return &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "skill package storage is not configured"}
}

// StageSkillVersionContent puts the blobs of the package files in the key space
// of the target project. The same project needs nothing: it already holds them.
// It streams each blob, so no file is held in memory, and the store checks the
// hash of what it receives. A package that is over the limits of a package is
// refused before one byte moves.
func StageSkillVersionContent(ctx context.Context, store storage.ObjectStore, fromProject, toProject string, content SkillVersionContent) error {
	if len(content.Files) == 0 {
		return nil
	}
	data := make([]skills.SkillPackageFileData, 0, len(content.Files))
	for _, entry := range content.Files {
		data = append(data, skills.SkillPackageFileData{Entry: entry})
	}
	if err := skills.ValidatePackageEntries(data); err != nil {
		return err
	}
	if fromProject == toProject {
		return nil
	}
	if store == nil {
		return errSkillFilesNoStore()
	}
	copied := make(map[string]struct{}, len(content.Files))
	for _, entry := range content.Files {
		if _, done := copied[entry.SHA256]; done {
			continue
		}
		copied[entry.SHA256] = struct{}{}
		from, err := storage.NewObjectRef(fromProject, skills.SkillFilesBucket, entry.SHA256)
		if err != nil {
			return apierr.BadRequest(err.Error())
		}
		body, _, err := store.Get(ctx, from, nil)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return &apierr.APIError{Status: http.StatusGone, Code: "gone", Message: fmt.Sprintf("the stored content of %q is missing", entry.Path)}
			}
			return &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: fmt.Sprintf("the stored content of %q could not be read; try again later", entry.Path)}
		}
		err = StageSkillFileBlob(ctx, store, toProject, entry, body)
		_ = body.Close()
		if err != nil {
			return fmt.Errorf("skills: copy file blob %s: %w", entry.SHA256, err)
		}
	}
	return nil
}

// WriteSkillVersionContentInTx writes the content on a version that the caller
// just inserted in the project. It sets the two columns, writes the file rows,
// counts the blobs and sets the manifest hash, under the same project lock as
// every file write.
func WriteSkillVersionContentInTx(ctx context.Context, tx pgx.Tx, projectID string, versionID objectids.SkillVersionID, content SkillVersionContent) error {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return apierr.NotFound("project not found")
	}
	if content.Frontmatter != nil || content.RunSettings != nil {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			UPDATE %s.skill_versions SET frontmatter_json = $2::jsonb, run_settings = $3::jsonb WHERE id = $1`, s),
			versionID, jsonTextArg(content.Frontmatter), jsonTextArg(content.RunSettings)); err != nil {
			return fmt.Errorf("skills: write version settings: %w", err)
		}
	}
	if len(content.Files) == 0 {
		return nil
	}
	return AttachSkillVersionFiles(ctx, tx, projectID, versionID.String(), content.Files)
}

// jsonTextArg turns an absent JSON text into the SQL NULL.
func jsonTextArg(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

// ReleaseSkillVersionFilesInTx lowers the blob counts for the files of a version
// that the caller is about to delete. The row delete cascades to the file rows
// and does not touch the counts, so a delete without this call leaves a blob
// that the orphan sweep never removes.
func ReleaseSkillVersionFilesInTx(ctx context.Context, tx pgx.Tx, projectID string, versionID objectids.SkillVersionID) error {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return apierr.NotFound("project not found")
	}
	if _, err := acquireSkillFilesWriteLock(ctx, tx, projectID); err != nil {
		return err
	}
	return releaseVersionFilesInTx(ctx, tx, s, projectID, versionID.String())
}
