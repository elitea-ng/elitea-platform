package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

var (
	_ skills.PackageFileRepository    = (*SkillsRepo)(nil)
	_ skills.BoundedPackageFileWriter = (*SkillsRepo)(nil)
	_ skills.VerifiedSkillFileReader  = (*SkillsRepo)(nil)
)

func marshalNullableJSONB(m map[string]any) (any, error) {
	if m == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return string(encoded), nil
}

func listFilesForVersionIDs(ctx context.Context, pool *pgxpool.Pool, s string, versionIDs []objectids.SkillVersionID) (map[objectids.SkillVersionID][]skills.SkillFileEntry, error) {
	result := make(map[objectids.SkillVersionID][]skills.SkillFileEntry, len(versionIDs))
	if len(versionIDs) == 0 {
		return result, nil
	}
	rows, err := pool.Query(ctx, fmt.Sprintf(`
		SELECT id, skill_version_id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at
		FROM %s.skill_version_files
		WHERE skill_version_id = ANY($1::uuid[])
		ORDER BY skill_version_id ASC, path ASC`, s), versionIDs)
	if err != nil {
		return nil, fmt.Errorf("skills: list version files: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var versionID objectids.SkillVersionID
		var e skills.SkillFileEntry
		if err := rows.Scan(&e.ID, &versionID, &e.Path, &e.PathLower, &e.Size, &e.SHA256, &e.ContentType, &e.IsText, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("skills: scan version file: %w", err)
		}
		result[versionID] = append(result[versionID], e)
	}
	return result, rows.Err()
}

func listVersionFilesInTx(ctx context.Context, tx pgx.Tx, s, versionID string) ([]skills.SkillFileEntry, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at
		FROM %s.skill_version_files
		WHERE skill_version_id = $1
		ORDER BY path ASC`, s), versionID)
	if err != nil {
		return nil, fmt.Errorf("skills: list files: %w", err)
	}
	defer rows.Close()

	var out []skills.SkillFileEntry
	for rows.Next() {
		var e skills.SkillFileEntry
		if err := rows.Scan(&e.ID, &e.Path, &e.PathLower, &e.Size, &e.SHA256, &e.ContentType, &e.IsText, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("skills: scan file: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const skillFilesLockNamespace int32 = 0x534B464C // 'SKFL'

// skillFilesAdvisoryKeys takes the two lock keys from the first eight bytes of
// the project GUID (random in a version 4 id), so each project has its own lock.
func skillFilesAdvisoryKeys(pid objectids.ProjectID) (int32, int32) {
	return skillFilesLockNamespace ^ int32(binary.BigEndian.Uint32(pid[0:4])), int32(binary.BigEndian.Uint32(pid[4:8]))
}

func acquireSkillFilesWriteLock(ctx context.Context, tx pgx.Tx, projectID string) (objectids.ProjectID, error) {
	pid, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return objectids.ProjectID{}, apierr.NotFound("project not found")
	}
	k1, k2 := skillFilesAdvisoryKeys(pid)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1::int4, $2::int4)`, k1, k2); err != nil {
		return objectids.ProjectID{}, fmt.Errorf("skills: acquire file write lock: %w", err)
	}
	return pid, nil
}

func incrementContentRefInTx(ctx context.Context, tx pgx.Tx, s string, projectID objectids.ProjectID, sha string, delta int64) error {
	if delta <= 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s.skill_file_content_refs (project_id, sha256, ref_count, orphan_since)
		VALUES ($1, $2, $3, NULL)
		ON CONFLICT (project_id, sha256) DO UPDATE SET
			ref_count = skill_file_content_refs.ref_count + EXCLUDED.ref_count,
			orphan_since = NULL`, s), projectID, sha, delta); err != nil {
		return fmt.Errorf("skills: increment content ref: %w", err)
	}
	return nil
}

func decrementContentRefInTx(ctx context.Context, tx pgx.Tx, s string, projectID objectids.ProjectID, sha string, delta int64) error {
	if delta <= 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.skill_file_content_refs
		SET ref_count = GREATEST(ref_count - $3, 0),
			orphan_since = CASE WHEN ref_count - $3 <= 0 THEN now() ELSE NULL END
		WHERE project_id = $1 AND sha256 = $2`, s), projectID, sha, delta); err != nil {
		return fmt.Errorf("skills: decrement content ref: %w", err)
	}
	return nil
}

func recomputeManifestInTx(ctx context.Context, tx pgx.Tx, s, versionID string) (string, error) {
	entries, err := listVersionFilesInTx(ctx, tx, s, versionID)
	if err != nil {
		return "", err
	}
	digest := skills.ComputeManifestSHA256(entries)
	var arg any
	if digest != "" {
		arg = digest
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.skill_versions SET manifest_sha256 = $1 WHERE id = $2`, s), arg, versionID); err != nil {
		return "", fmt.Errorf("skills: update manifest_sha256: %w", err)
	}
	return digest, nil
}

func incrementSortedContentRefsInTx(ctx context.Context, tx pgx.Tx, s string, projectID objectids.ProjectID, refCounts map[string]int64) error {
	if len(refCounts) == 0 {
		return nil
	}
	shas := make([]string, 0, len(refCounts))
	for sha := range refCounts {
		shas = append(shas, sha)
	}
	sort.Strings(shas)
	for _, sha := range shas {
		if err := incrementContentRefInTx(ctx, tx, s, projectID, sha, refCounts[sha]); err != nil {
			return err
		}
	}
	return nil
}

func copyVersionFilesInTx(ctx context.Context, tx pgx.Tx, s, projectID, skillID string, sourceVersionID, targetVersionID objectids.SkillVersionID) error {
	pid, err := acquireSkillFilesWriteLock(ctx, tx, projectID)
	if err != nil {
		return err
	}
	var targetOwned int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skill_versions WHERE id = $1 AND skill_id = $2`, s), targetVersionID, skillID).Scan(&targetOwned); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("target skill version not found")
		}
		return fmt.Errorf("skills: verify target version ownership: %w", err)
	}

	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT svf.path, svf.path_lower, svf.size_bytes, svf.sha256, svf.content_type, svf.is_text
		FROM %s.skill_version_files svf
		JOIN %s.skill_versions sv ON sv.id = svf.skill_version_id
		WHERE svf.skill_version_id = $1 AND sv.skill_id = $2
		ORDER BY svf.path ASC`, s, s), sourceVersionID, skillID)
	if err != nil {
		return fmt.Errorf("skills: read source version files: %w", err)
	}
	type fileCopy struct {
		path, pathLower, sha, contentType string
		size                              int64
		isText                            bool
	}
	var copied []fileCopy
	for rows.Next() {
		var fc fileCopy
		if err := rows.Scan(&fc.path, &fc.pathLower, &fc.size, &fc.sha, &fc.contentType, &fc.isText); err != nil {
			rows.Close()
			return fmt.Errorf("skills: scan source version file: %w", err)
		}
		copied = append(copied, fc)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("skills: iterate source version files: %w", err)
	}
	rows.Close()
	if len(copied) == 0 {
		return nil
	}

	refCounts := make(map[string]int64, len(copied))
	for _, fc := range copied {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.skill_version_files (skill_version_id, path, path_lower, size_bytes, sha256, content_type, is_text)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, s),
			targetVersionID, fc.path, fc.pathLower, fc.size, fc.sha, fc.contentType, fc.isText); err != nil {
			return fmt.Errorf("skills: copy version file: %w", err)
		}
		refCounts[fc.sha]++
	}
	return incrementSortedContentRefsInTx(ctx, tx, s, pid, refCounts)
}

func releaseVersionFilesInTx(ctx context.Context, tx pgx.Tx, s, projectID, versionID string) error {
	pid, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return apierr.NotFound("project not found")
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT sha256, COUNT(*)
		FROM %s.skill_version_files
		WHERE skill_version_id = $1
		GROUP BY sha256
		ORDER BY sha256 ASC`, s), versionID)
	if err != nil {
		return fmt.Errorf("skills: read version file refs: %w", err)
	}
	type refDelta struct {
		sha   string
		count int64
	}
	var deltas []refDelta
	for rows.Next() {
		var d refDelta
		if err := rows.Scan(&d.sha, &d.count); err != nil {
			rows.Close()
			return fmt.Errorf("skills: scan version file ref: %w", err)
		}
		deltas = append(deltas, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("skills: iterate version file refs: %w", err)
	}
	rows.Close()
	for _, d := range deltas {
		if err := decrementContentRefInTx(ctx, tx, s, pid, d.sha, d.count); err != nil {
			return err
		}
	}
	return nil
}

func releaseSkillFilesInTx(ctx context.Context, tx pgx.Tx, s, projectID, skillID string) error {
	pid, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return apierr.NotFound("project not found")
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT svf.sha256, COUNT(*)
		FROM %s.skill_version_files svf
		JOIN %s.skill_versions sv ON sv.id = svf.skill_version_id
		WHERE sv.skill_id = $1
		GROUP BY svf.sha256
		ORDER BY svf.sha256 ASC`, s, s), skillID)
	if err != nil {
		return fmt.Errorf("skills: read skill file refs: %w", err)
	}
	type refDelta struct {
		sha   string
		count int64
	}
	var deltas []refDelta
	for rows.Next() {
		var d refDelta
		if err := rows.Scan(&d.sha, &d.count); err != nil {
			rows.Close()
			return fmt.Errorf("skills: scan skill file ref: %w", err)
		}
		deltas = append(deltas, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("skills: iterate skill file refs: %w", err)
	}
	rows.Close()
	for _, d := range deltas {
		if err := decrementContentRefInTx(ctx, tx, s, pid, d.sha, d.count); err != nil {
			return err
		}
	}
	return nil
}

func (r *SkillsRepo) ensureReadableSkillVersion(ctx context.Context, s, projectID, skillID, versionID string) error {
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return fmt.Errorf("skills: resolve visibility: %w", err)
	}
	predicate := ""
	args := []any{skillID, versionID}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(s, "sk.id", "$3", "$4")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	var ok int
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT 1
		FROM %s.skills sk
		JOIN %s.skill_versions sv ON sv.skill_id = sk.id
		WHERE sk.id = $1 AND sv.id = $2`+predicate, s, s), args...).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}
	if err != nil {
		return fmt.Errorf("skills: check readable version: %w", err)
	}
	return nil
}

func (r *SkillsRepo) stageContent(ctx context.Context, projectID string, items []skills.SkillPackageFileData) error {
	if len(items) == 0 {
		return nil
	}
	if r.store == nil {
		return &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "skill package storage is not configured"}
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if _, done := seen[item.Entry.SHA256]; done {
			continue
		}
		seen[item.Entry.SHA256] = struct{}{}
		ref, err := storage.NewObjectRef(projectID, skills.SkillFilesBucket, item.Entry.SHA256)
		if err != nil {
			return apierr.BadRequest(err.Error())
		}
		if info, statErr := r.store.Stat(ctx, ref); statErr == nil && info.Size == item.Entry.Size {
			continue
		}
		digest, _ := hex.DecodeString(item.Entry.SHA256)
		if _, putErr := r.store.Put(ctx, ref, bytes.NewReader(item.Data), storage.PutOptions{
			ContentType:    item.Entry.ContentType,
			ContentLength:  item.Entry.Size,
			ChecksumSHA256: digest,
		}); putErr != nil {
			return fmt.Errorf("skills: store file blob %s: %w", item.Entry.SHA256, putErr)
		}
	}
	return nil
}

func (r *SkillsRepo) readStoredContent(ctx context.Context, projectID string, entry skills.SkillFileEntry) ([]byte, error) {
	if r.store == nil {
		return nil, &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "skill package storage is not configured"}
	}
	ref, err := storage.NewObjectRef(projectID, skills.SkillFilesBucket, entry.SHA256)
	if err != nil {
		return nil, apierr.BadRequest(err.Error())
	}
	rc, _, err := r.store.Get(ctx, ref, nil)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, &apierr.APIError{Status: http.StatusGone, Code: "gone", Message: fmt.Sprintf("the stored content of %q is missing", entry.Path)}
		}
		return nil, &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: fmt.Sprintf("the stored content of %q could not be read; try again later", entry.Path)}
	}
	defer func() { _ = rc.Close() }()

	data, readErr := io.ReadAll(io.LimitReader(rc, skills.MaxFileSizeBytes+1))
	if readErr != nil || int64(len(data)) > skills.MaxFileSizeBytes {
		return nil, &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: fmt.Sprintf("the stored content of %q could not be read; try again later", entry.Path)}
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != entry.SHA256 {
		return nil, &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: fmt.Sprintf("the stored content of %q failed integrity verification", entry.Path)}
	}
	return data, nil
}

func (r *SkillsRepo) ListVersionFiles(ctx context.Context, projectID, skillID, versionID string) ([]skills.SkillFileEntry, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return nil, err
	}
	if err := r.ensureReadableSkillVersion(ctx, s, projectID, skillID, versionID); err != nil {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at
		FROM %s.skill_version_files
		WHERE skill_version_id = $1
		ORDER BY path ASC`, s), versionID)
	if err != nil {
		return nil, fmt.Errorf("skills: list version files: %w", err)
	}
	defer rows.Close()
	out := []skills.SkillFileEntry{}
	for rows.Next() {
		var e skills.SkillFileEntry
		if err := rows.Scan(&e.ID, &e.Path, &e.PathLower, &e.Size, &e.SHA256, &e.ContentType, &e.IsText, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("skills: scan version file: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func findVersionFileExactRow(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, s, versionID, path string) (skills.SkillFileEntry, error) {
	var e skills.SkillFileEntry
	err := q.QueryRow(ctx, fmt.Sprintf(`
		SELECT id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at
		FROM %s.skill_version_files
		WHERE skill_version_id = $1 AND path = $2
		LIMIT 1`, s), versionID, path).
		Scan(&e.ID, &e.Path, &e.PathLower, &e.Size, &e.SHA256, &e.ContentType, &e.IsText, &e.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return skills.SkillFileEntry{}, apierr.NotFound(fmt.Sprintf("file %q not found in skill version %s", path, versionID))
	}
	if err != nil {
		return skills.SkillFileEntry{}, fmt.Errorf("skills: find exact version file: %w", err)
	}
	return e, nil
}

func findVersionFileRow(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, s, versionID, path string) (skills.SkillFileEntry, error) {
	var e skills.SkillFileEntry
	// Exact match first, then case-insensitive fallback via path_lower.
	err := q.QueryRow(ctx, fmt.Sprintf(`
		SELECT id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at
		FROM %s.skill_version_files
		WHERE skill_version_id = $1 AND (path = $2 OR path_lower = $3)
		ORDER BY (path = $2) DESC
		LIMIT 1`, s), versionID, path, strings.ToLower(path)).
		Scan(&e.ID, &e.Path, &e.PathLower, &e.Size, &e.SHA256, &e.ContentType, &e.IsText, &e.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return skills.SkillFileEntry{}, apierr.NotFound(fmt.Sprintf("file %q not found in skill version %s", path, versionID))
	}
	if err != nil {
		return skills.SkillFileEntry{}, fmt.Errorf("skills: find version file: %w", err)
	}
	return e, nil
}

func (r *SkillsRepo) GetVersionFile(ctx context.Context, projectID, skillID, versionID, path string) (skills.SkillFileEntry, []byte, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.SkillFileEntry{}, nil, err
	}
	normalized, err := skills.NormalizeSkillFilePath(path)
	if err != nil {
		return skills.SkillFileEntry{}, nil, err
	}
	if err := r.ensureReadableSkillVersion(ctx, s, projectID, skillID, versionID); err != nil {
		return skills.SkillFileEntry{}, nil, err
	}
	entry, err := findVersionFileExactRow(ctx, r.pool, s, versionID, normalized)
	if err != nil {
		return skills.SkillFileEntry{}, nil, err
	}
	data, err := r.readStoredContent(ctx, projectID, entry)
	if err != nil {
		return skills.SkillFileEntry{}, nil, err
	}
	return entry, data, nil
}

// GetVersionFileVerified reads a bounded slice of a skill package file ONLY if
// skill_versions.manifest_sha256 matches expectedManifestSHA256 (never reads
// mutable head). Text reads enforce UTF-8 boundaries and reject binary files.
func (r *SkillsRepo) GetVersionFileVerified(
	ctx context.Context,
	projectID, skillID, versionID, path string,
	expectedManifestSHA256 string,
	offsetBytes uint64,
	maxBytes uint32,
	allowBinary bool,
) (skills.VerifiedSkillFileSlice, error) {
	if !isLowerHexSHA256(expectedManifestSHA256) {
		return skills.VerifiedSkillFileSlice{}, apierr.BadRequest("manifest_sha256 must be a 64-character lowercase hex SHA-256")
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.VerifiedSkillFileSlice{}, err
	}
	normalized, err := skills.NormalizeSkillFilePath(path)
	if err != nil {
		return skills.VerifiedSkillFileSlice{}, err
	}
	actualManifest, err := r.ensureReadableSkillVersionManifest(ctx, s, skillID, versionID)
	if err != nil {
		return skills.VerifiedSkillFileSlice{}, err
	}
	if actualManifest == "" || actualManifest != expectedManifestSHA256 {
		return skills.VerifiedSkillFileSlice{}, &apierr.APIError{
			Status:  http.StatusConflict,
			Code:    "manifest_drift",
			Message: "skill package manifest does not match frozen manifest_sha256",
		}
	}
	entry, err := findVersionFileExactRow(ctx, r.pool, s, versionID, normalized)
	if err != nil {
		return skills.VerifiedSkillFileSlice{}, err
	}
	if !allowBinary && !entry.IsText {
		return skills.VerifiedSkillFileSlice{}, &apierr.APIError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "non_text_file",
			Message: fmt.Sprintf("file %q is binary and cannot be read as UTF-8 text", entry.Path),
		}
	}
	data, err := r.readStoredContent(ctx, projectID, entry)
	if err != nil {
		return skills.VerifiedSkillFileSlice{}, err
	}
	if !allowBinary && !utf8.Valid(data) {
		return skills.VerifiedSkillFileSlice{}, &apierr.APIError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "non_text_file",
			Message: fmt.Sprintf("file %q is not valid UTF-8 text", entry.Path),
		}
	}
	return buildVerifiedSkillFileSlice(entry, actualManifest, data, offsetBytes, maxBytes, allowBinary)
}

func (r *SkillsRepo) ensureReadableSkillVersionManifest(ctx context.Context, s, skillID, versionID string) (string, error) {
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return "", fmt.Errorf("skills: resolve visibility: %w", err)
	}
	predicate := ""
	args := []any{skillID, versionID}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(s, "sk.id", "$3", "$4")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	var manifest string
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT COALESCE(sv.manifest_sha256, '')
		FROM %s.skills sk
		JOIN %s.skill_versions sv ON sv.skill_id = sk.id
		WHERE sk.id = $1 AND sv.id = $2`+predicate, s, s), args...).Scan(&manifest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}
	if err != nil {
		return "", fmt.Errorf("skills: check readable version manifest: %w", err)
	}
	return manifest, nil
}

func buildVerifiedSkillFileSlice(
	entry skills.SkillFileEntry,
	manifestSHA string,
	data []byte,
	offsetBytes uint64,
	maxBytes uint32,
	allowBinary bool,
) (skills.VerifiedSkillFileSlice, error) {
	limit := uint64(skills.MaxSkillFileSliceTextBytes)
	if allowBinary {
		limit = skills.MaxSkillFileSliceBinaryBytes
	}
	reqMax := uint64(maxBytes)
	if reqMax == 0 || reqMax > limit {
		reqMax = limit
	}
	total := uint64(len(data))
	if offsetBytes > total {
		return skills.VerifiedSkillFileSlice{}, apierr.BadRequest("offset_bytes exceeds file size")
	}
	start := offsetBytes
	if !allowBinary && start < total && !utf8.RuneStart(data[start]) {
		return skills.VerifiedSkillFileSlice{}, apierr.BadRequest("offset_bytes must align on a UTF-8 character boundary")
	}
	end := total
	if end-start > reqMax {
		end = start + reqMax
		if !allowBinary {
			for end > start && !utf8.Valid(data[start:end]) {
				end--
			}
		}
	}
	sliceBytes := data[start:end]
	return skills.VerifiedSkillFileSlice{
		Entry:          entry,
		ManifestSHA256: manifestSHA,
		Content:        append([]byte(nil), sliceBytes...),
		OffsetBytes:    offsetBytes,
		EOF:            end >= total,
		Truncated:      end < total,
	}, nil
}

func isLowerHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (r *SkillsRepo) lockDraftVersionInTx(ctx context.Context, tx pgx.Tx, s, skillID, versionID string) error {
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return fmt.Errorf("skills: resolve visibility: %w", err)
	}
	predicate := ""
	args := []any{versionID, skillID}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(s, "sv.skill_id", "$3", "$4")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	var status string
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		SELECT sv.status
		FROM %s.skill_versions sv
		WHERE sv.id = $1 AND sv.skill_id = $2`+predicate+` FOR UPDATE OF sv`, s), args...).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}
	if err != nil {
		return fmt.Errorf("skills: lock version: %w", err)
	}
	if status == "published" {
		return apierr.Conflict("Unpublish first. Cannot modify files of a published version.")
	}
	if status == "embedded" {
		return apierr.Conflict("Cannot modify files of an embedded version.")
	}
	// The caller may expect the files of the version to be exactly as it last
	// saw them; compare under the row lock just taken.
	expected, guarded := skills.ExpectedManifest(ctx)
	if !guarded {
		return nil
	}
	current, err := listVersionFilesInTx(ctx, tx, s, versionID)
	if err != nil {
		return err
	}
	return skills.CheckExpectedManifest(expected, current)
}

func (r *SkillsRepo) PutVersionFile(ctx context.Context, projectID, skillID, versionID, path string, data []byte) (skills.SkillFileEntry, error) {
	saved, _, err := r.putVersionFileWithLimits(ctx, projectID, skillID, versionID, path, data, skills.MaxPackageFiles, skills.MaxPackageSizeBytes)
	return saved, err
}

func (r *SkillsRepo) PutVersionFileWithLimits(
	ctx context.Context,
	projectID, skillID, versionID, path string,
	data []byte,
	maxFiles int,
	maxPackageBytes int64,
) (skills.SkillFileEntry, string, error) {
	if maxFiles <= 0 || maxFiles > skills.MaxPackageFiles {
		return skills.SkillFileEntry{}, "", apierr.BadRequest(fmt.Sprintf("maxFiles must be between 1 and %d", skills.MaxPackageFiles))
	}
	if maxPackageBytes <= 0 || maxPackageBytes > skills.MaxPackageSizeBytes {
		return skills.SkillFileEntry{}, "", apierr.BadRequest(fmt.Sprintf("maxPackageBytes must be between 1 and %d", skills.MaxPackageSizeBytes))
	}
	return r.putVersionFileWithLimits(ctx, projectID, skillID, versionID, path, data, maxFiles, maxPackageBytes)
}

func (r *SkillsRepo) putVersionFileWithLimits(
	ctx context.Context,
	projectID, skillID, versionID, path string,
	data []byte,
	maxFiles int,
	maxPackageBytes int64,
) (skills.SkillFileEntry, string, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.SkillFileEntry{}, "", err
	}
	built, err := skills.BuildSkillFileEntry(path, data)
	if err != nil {
		return skills.SkillFileEntry{}, "", err
	}
	// Stage object bytes BEFORE opening DB write transaction so no DB row
	// ever commits pointing to an absent object.
	if err := r.stageContent(ctx, projectID, []skills.SkillPackageFileData{built}); err != nil {
		return skills.SkillFileEntry{}, "", err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.SkillFileEntry{}, "", fmt.Errorf("skills: put file: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := r.lockDraftVersionInTx(ctx, tx, s, skillID, versionID); err != nil {
		return skills.SkillFileEntry{}, "", err
	}
	pid, err := acquireSkillFilesWriteLock(ctx, tx, projectID)
	if err != nil {
		return skills.SkillFileEntry{}, "", err
	}
	// Re-verify under the shared file-write lock so a concurrent orphan sweep
	// cannot delete a blob between pre-staging and DB commit.
	if err := r.stageContent(ctx, projectID, []skills.SkillPackageFileData{built}); err != nil {
		return skills.SkillFileEntry{}, "", err
	}

	existing, err := listVersionFilesInTx(ctx, tx, s, versionID)
	if err != nil {
		return skills.SkillFileEntry{}, "", err
	}
	if err := skills.ValidatePackageLimitsWithCaps(existing, built.Entry.Path, built.Entry.Size, maxFiles, maxPackageBytes); err != nil {
		return skills.SkillFileEntry{}, "", err
	}

	var replacedSHA string
	for _, item := range existing {
		if item.PathLower == built.Entry.PathLower {
			replacedSHA = item.SHA256
			break
		}
	}

	var saved skills.SkillFileEntry
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.skill_version_files (skill_version_id, path, path_lower, size_bytes, sha256, content_type, is_text)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (skill_version_id, path_lower) DO UPDATE SET
			path = EXCLUDED.path,
			size_bytes = EXCLUDED.size_bytes,
			sha256 = EXCLUDED.sha256,
			content_type = EXCLUDED.content_type,
			is_text = EXCLUDED.is_text
		RETURNING id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at`, s),
		versionID, built.Entry.Path, built.Entry.PathLower, built.Entry.Size, built.Entry.SHA256, built.Entry.ContentType, built.Entry.IsText,
	).Scan(&saved.ID, &saved.Path, &saved.PathLower, &saved.Size, &saved.SHA256, &saved.ContentType, &saved.IsText, &saved.CreatedAt)
	if err != nil {
		return skills.SkillFileEntry{}, "", fmt.Errorf("skills: upsert file row: %w", err)
	}

	if replacedSHA == "" {
		if err := incrementContentRefInTx(ctx, tx, s, pid, saved.SHA256, 1); err != nil {
			return skills.SkillFileEntry{}, "", err
		}
	} else if replacedSHA != saved.SHA256 {
		if saved.SHA256 < replacedSHA {
			if err := incrementContentRefInTx(ctx, tx, s, pid, saved.SHA256, 1); err != nil {
				return skills.SkillFileEntry{}, "", err
			}
			if err := decrementContentRefInTx(ctx, tx, s, pid, replacedSHA, 1); err != nil {
				return skills.SkillFileEntry{}, "", err
			}
		} else {
			if err := decrementContentRefInTx(ctx, tx, s, pid, replacedSHA, 1); err != nil {
				return skills.SkillFileEntry{}, "", err
			}
			if err := incrementContentRefInTx(ctx, tx, s, pid, saved.SHA256, 1); err != nil {
				return skills.SkillFileEntry{}, "", err
			}
		}
	}

	manifestSHA, err := recomputeManifestInTx(ctx, tx, s, versionID)
	if err != nil {
		return skills.SkillFileEntry{}, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return skills.SkillFileEntry{}, "", fmt.Errorf("skills: put file: commit: %w", err)
	}
	return saved, manifestSHA, nil
}

func (r *SkillsRepo) RenameVersionFile(ctx context.Context, projectID, skillID, versionID, path, newPath string) (skills.SkillFileEntry, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.SkillFileEntry{}, err
	}
	srcPath, err := skills.NormalizeSkillFilePath(path)
	if err != nil {
		return skills.SkillFileEntry{}, err
	}
	dstPath, err := skills.NormalizeSkillFilePath(newPath)
	if err != nil {
		return skills.SkillFileEntry{}, err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.SkillFileEntry{}, fmt.Errorf("skills: rename file: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := r.lockDraftVersionInTx(ctx, tx, s, skillID, versionID); err != nil {
		return skills.SkillFileEntry{}, err
	}
	current, err := findVersionFileRow(ctx, tx, s, versionID, srcPath)
	if err != nil {
		return skills.SkillFileEntry{}, err
	}

	dstLower := strings.ToLower(dstPath)
	if dstLower != current.PathLower {
		var occupied int
		err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skill_version_files WHERE skill_version_id = $1 AND path_lower = $2`, s),
			versionID, dstLower).Scan(&occupied)
		if err == nil {
			return skills.SkillFileEntry{}, apierr.Conflict(fmt.Sprintf("%q already exists in skill version %s", dstPath, versionID))
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return skills.SkillFileEntry{}, fmt.Errorf("skills: check rename target: %w", err)
		}
	}

	newContentType := skills.DetectContentType(dstPath, current.IsText)
	var updated skills.SkillFileEntry
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		UPDATE %s.skill_version_files
		SET path = $1, path_lower = $2, content_type = $3
		WHERE id = $4
		RETURNING id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at`, s),
		dstPath, dstLower, newContentType, current.ID,
	).Scan(&updated.ID, &updated.Path, &updated.PathLower, &updated.Size, &updated.SHA256, &updated.ContentType, &updated.IsText, &updated.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return skills.SkillFileEntry{}, apierr.Conflict(fmt.Sprintf("%q already exists in skill version %s", dstPath, versionID))
		}
		return skills.SkillFileEntry{}, fmt.Errorf("skills: rename file row: %w", err)
	}

	if _, err := recomputeManifestInTx(ctx, tx, s, versionID); err != nil {
		return skills.SkillFileEntry{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return skills.SkillFileEntry{}, fmt.Errorf("skills: rename file: commit: %w", err)
	}
	return updated, nil
}

func (r *SkillsRepo) DeleteVersionFile(ctx context.Context, projectID, skillID, versionID, path string) error {
	s, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	normalized, err := skills.NormalizeSkillFilePath(path)
	if err != nil {
		return err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("skills: delete file: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := r.lockDraftVersionInTx(ctx, tx, s, skillID, versionID); err != nil {
		return err
	}
	pid, err := acquireSkillFilesWriteLock(ctx, tx, projectID)
	if err != nil {
		return err
	}
	current, err := findVersionFileRow(ctx, tx, s, versionID, normalized)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.skill_version_files WHERE id = $1`, s), current.ID); err != nil {
		return fmt.Errorf("skills: delete file row: %w", err)
	}
	if err := decrementContentRefInTx(ctx, tx, s, pid, current.SHA256, 1); err != nil {
		return err
	}
	if _, err := recomputeManifestInTx(ctx, tx, s, versionID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("skills: delete file: commit: %w", err)
	}
	return nil
}

func (r *SkillsRepo) ImportSkillPackage(ctx context.Context, projectID string, authorID objectids.UserID, pkg skills.SkillPackageImport) (skills.Skill, error) {
	created, err := r.ImportPluginPackages(ctx, projectID, authorID, []skills.SkillPackageImport{pkg})
	if err != nil {
		return skills.Skill{}, err
	}
	return created[0], nil
}

func (r *SkillsRepo) ImportPluginPackages(ctx context.Context, projectID string, authorID objectids.UserID, pkgs []skills.SkillPackageImport) ([]skills.Skill, error) {
	if len(pkgs) == 0 {
		return nil, apierr.BadRequest("no skills to import")
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return nil, err
	}
	ownerID, err := tenantschema.OwnerID(projectID)
	if err != nil {
		return nil, err
	}
	if !authorID.Valid() {
		return nil, apierr.Unauthorized("authenticated skill author is required")
	}

	var allFiles []skills.SkillPackageFileData
	for _, pkg := range pkgs {
		if err := skills.ValidatePackageEntries(pkg.Files); err != nil {
			return nil, err
		}
		allFiles = append(allFiles, pkg.Files...)
	}
	if err := r.stageContent(ctx, projectID, allFiles); err != nil {
		return nil, err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("skills: import package: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	pid, err := acquireSkillFilesWriteLock(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if err := r.stageContent(ctx, projectID, allFiles); err != nil {
		return nil, err
	}

	createdIDs := make([]string, 0, len(pkgs))
	for _, pkg := range pkgs {
		skID, err := insertImportedSkillInTx(ctx, tx, s, ownerID.ID(), pid, authorID, pkg)
		if err != nil {
			return nil, err
		}
		createdIDs = append(createdIDs, skID)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("skills: import package: commit: %w", err)
	}

	result := make([]skills.Skill, 0, len(createdIDs))
	for i, id := range createdIDs {
		sk, err := r.Get(ctx, projectID, id)
		if err != nil {
			return nil, err
		}
		sk.UnusedFrontmatterKeys = pkgs[i].UnusedKeys
		result = append(result, sk)
	}
	return result, nil
}

// insertImportedSkillInTx writes one imported skill as a new row with its base
// version, tags and package files, and answers the new skill id. The name the
// row stores is the one createSkillSQL answers (pkg.Name as written).
func insertImportedSkillInTx(
	ctx context.Context, tx pgx.Tx, s string, ownerID, pid objectids.ProjectID, authorID objectids.UserID, pkg skills.SkillPackageImport,
) (string, error) {
	var skID string
	var createdAt time.Time
	if err := tx.QueryRow(ctx, createSkillSQL(s), pkg.Name, pkg.Description, ownerID, authorID).
		Scan(&skID, &pkg.Name, &pkg.Description, &createdAt); err != nil {
		return "", fmt.Errorf("skills: import create skill: %w", err)
	}

	version, err := upsertBaseSkillVersionWithSpec(
		ctx, tx, s, skID, pkg.Instructions, pkg.Tags, authorID,
		pkg.ManifestSHA256, pkg.Frontmatter, pkg.RunSettings,
	)
	if err != nil {
		return "", err
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.skills SET meta = jsonb_build_object('default_version_id', $1::text) WHERE id = $2`, s), version.ID, skID); err != nil {
		return "", fmt.Errorf("skills: import set default version: %w", err)
	}

	if err := insertVersionFilesInTx(ctx, tx, s, pid, version.ID, pkg.Files); err != nil {
		return "", err
	}
	return skID, nil
}

// insertVersionFilesInTx stores the package files of one version and counts
// their blobs.
func insertVersionFilesInTx(ctx context.Context, tx pgx.Tx, s string, pid objectids.ProjectID, versionID string, files []skills.SkillPackageFileData) error {
	if len(files) == 0 {
		return nil
	}
	refCounts := make(map[string]int64, len(files))
	for _, f := range files {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.skill_version_files (skill_version_id, path, path_lower, size_bytes, sha256, content_type, is_text)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, s),
			versionID, f.Entry.Path, f.Entry.PathLower, f.Entry.Size, f.Entry.SHA256, f.Entry.ContentType, f.Entry.IsText); err != nil {
			return fmt.Errorf("skills: import insert file: %w", err)
		}
		refCounts[f.Entry.SHA256]++
	}
	return incrementSortedContentRefsInTx(ctx, tx, s, pid, refCounts)
}

func (r *SkillsRepo) ExportVersionPackage(ctx context.Context, projectID, skillID, versionID string) (skills.SkillExportPackage, error) {
	var sk skills.Skill
	var err error
	if versionID != "" {
		sk, err = r.GetVersion(ctx, projectID, skillID, versionID)
	} else {
		sk, err = r.Get(ctx, projectID, skillID)
	}
	if err != nil {
		return skills.SkillExportPackage{}, err
	}

	var entries []skills.SkillFileEntry
	if sk.VersionDetails != nil {
		entries = sk.VersionDetails.Files
	}
	files := make([]skills.SkillPackageFileData, 0, len(entries))
	for _, e := range entries {
		data, readErr := r.readStoredContent(ctx, projectID, e)
		if readErr != nil {
			return skills.SkillExportPackage{}, readErr
		}
		files = append(files, skills.SkillPackageFileData{Entry: e, Data: data})
	}
	return skills.SkillExportPackage{Skill: sk, Files: files}, nil
}

// DefaultSkillSweepBatchLimit bounds one SweepOrphanSkillFiles transaction so
// storage deletes never hold a long database transaction or advisory lock.
const DefaultSkillSweepBatchLimit = 128

// SkillFileTenantProjects lists every tenant project schema carrying
// skill_file_content_refs without opening an outer transaction across tenants.
func (r *SkillsRepo) SkillFileTenantProjects(ctx context.Context) ([]objectids.ProjectID, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+tenantschema.SQLProjectID("namespace.nspname")+` AS project_id
		FROM pg_class AS relation
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE relation.relname = 'skill_file_content_refs'
		  AND relation.relkind = 'r'
		  AND `+tenantschema.SQLIsSchema("namespace.nspname")+`
		ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("skills: list tenant schemas: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[objectids.ProjectID])
}

// SweepOrphanSkillFiles reclaims unreferenced skill file blobs older than minAge
// under a per-project non-blocking PostgreSQL advisory lock.
func (r *SkillsRepo) SweepOrphanSkillFiles(ctx context.Context, projectID string, minAge time.Duration, dryRun bool) (skills.SweepResult, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.SweepResult{}, err
	}
	pid, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return skills.SweepResult{}, apierr.NotFound("project not found")
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.SweepResult{}, fmt.Errorf("skills: sweep: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	k1, k2 := skillFilesAdvisoryKeys(pid)
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1::int4, $2::int4)`, k1, k2).Scan(&locked); err != nil {
		return skills.SweepResult{}, fmt.Errorf("skills: sweep lock: %w", err)
	}
	if !locked {
		return skills.SweepResult{}, apierr.Conflict("skill files are currently being modified; try sweep again")
	}

	cutoff := time.Now().UTC().Add(-minAge)
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT sha256
		FROM %s.skill_file_content_refs
		WHERE project_id = $1 AND ref_count = 0 AND orphan_since IS NOT NULL AND orphan_since < $2
		ORDER BY sha256 ASC
		LIMIT $3`, s), pid, cutoff, DefaultSkillSweepBatchLimit)
	if err != nil {
		return skills.SweepResult{}, fmt.Errorf("skills: sweep query: %w", err)
	}
	var stale []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			rows.Close()
			return skills.SweepResult{}, fmt.Errorf("skills: sweep scan: %w", err)
		}
		stale = append(stale, sha)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return skills.SweepResult{}, fmt.Errorf("skills: sweep rows: %w", err)
	}
	rows.Close()

	deleted := stale
	var storeErr error
	if !dryRun && len(stale) > 0 {
		if r.store != nil {
			deleted = make([]string, 0, len(stale))
			for _, sha := range stale {
				ref, refErr := storage.NewObjectRef(projectID, skills.SkillFilesBucket, sha)
				if refErr != nil {
					if storeErr == nil {
						storeErr = refErr
					}
					continue
				}
				if delErr := r.store.Delete(ctx, ref); delErr != nil && !errors.Is(delErr, storage.ErrNotFound) {
					if storeErr == nil {
						storeErr = delErr
					}
					continue
				}
				deleted = append(deleted, sha)
			}
		}
		if len(deleted) > 0 {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`
				DELETE FROM %s.skill_file_content_refs
				WHERE project_id = $1 AND sha256 = ANY($2::char(64)[])`, s), pid, deleted); err != nil {
				return skills.SweepResult{}, fmt.Errorf("skills: sweep delete refs: %w", err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return skills.SweepResult{}, fmt.Errorf("skills: sweep commit: %w", err)
	}
	if storeErr != nil {
		return skills.SweepResult{ProjectID: projectID, Deleted: deleted, DryRun: dryRun}, fmt.Errorf("skills: sweep object delete: %w", storeErr)
	}
	return skills.SweepResult{ProjectID: projectID, Deleted: deleted, DryRun: dryRun}, nil
}
