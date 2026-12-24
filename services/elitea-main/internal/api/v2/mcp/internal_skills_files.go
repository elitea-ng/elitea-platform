package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	skillsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Rust-runtime compatibility and MCP authoring bounds for skill package files.
const (
	maxMCPSkillFilePathBytes     = 256
	maxMCPSkillPackageFiles      = 256
	maxMCPSkillPackageTotalBytes = 16 * 1024 * 1024
	minMCPSkillReadBytes         = 4
	maxMCPSkillReadBytes         = skillsapi.MaxSkillFileSliceTextBytes
	maxMCPSkillChangesetFiles    = 32
	maxMCPSkillChangesetFileSize = 512 * 1024
	maxMCPSkillChangesetTotal    = 2 * 1024 * 1024

	nonPyScriptGuidance = "Non-.py files under scripts/ cannot be executed by run_skill_script (only scripts/*.py) and are not readable by read_skill_file; put documentation in references/ and data or templates in assets/."
)

var mcpSkillScriptPyPattern = regexp.MustCompile(`^scripts/[A-Za-z0-9_./-]+\.py$`)

func validateEncodedSeparators(raw string) error {
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return apierr.BadRequest("file path contains forbidden encoded separator or null byte")
	}
	return nil
}

// normalizeMCPSkillReadPath validates an existing skill package file path for
// read/rename-source/delete without blocking legacy files that exceed stricter
// MCP write-time rules.
func normalizeMCPSkillReadPath(raw string) (string, error) {
	if err := validateEncodedSeparators(raw); err != nil {
		return "", err
	}
	return skillsapi.NormalizeSkillFilePath(raw)
}

// validateMCPSkillFilePath enforces NormalizeSkillFilePath plus the stricter
// Rust runtime rules required for MCP-authored skill package files.
func validateMCPSkillFilePath(raw string) (normalized string, guidance string, err error) {
	if err := validateEncodedSeparators(raw); err != nil {
		return "", "", err
	}
	normalized, err = skillsapi.NormalizeSkillFilePath(raw)
	if err != nil {
		return "", "", err
	}
	if len(normalized) > maxMCPSkillFilePathBytes {
		return "", "", apierr.BadRequest(fmt.Sprintf("file path exceeds %d bytes", maxMCPSkillFilePathBytes))
	}
	for _, seg := range strings.Split(normalized, "/") {
		if strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".") {
			return "", "", apierr.BadRequest("file path segments cannot start or end with '.'")
		}
	}
	if strings.HasPrefix(normalized, "scripts/") {
		if strings.HasSuffix(strings.ToLower(normalized), ".py") {
			if len(normalized) <= len("scripts/.py") || !mcpSkillScriptPyPattern.MatchString(normalized) {
				return "", "", apierr.BadRequest("Python scripts under scripts/ must match ^scripts/[A-Za-z0-9_./-]+\\.py$ without traversal, dotfiles, or trailing dots")
			}
		} else {
			guidance = nonPyScriptGuidance
		}
	}
	return normalized, guidance, nil
}

func validateMCPSkillTextContent(path, content string) (int, string, string) {
	data := []byte(content)
	if len(data) > maxMCPSkillChangesetFileSize {
		return http.StatusBadRequest, "", fmt.Sprintf("file %q exceeds %d bytes limit", path, maxMCPSkillChangesetFileSize)
	}
	if !skillsapi.IsTextContent(data) {
		return http.StatusBadRequest, "", fmt.Sprintf("file %q must be valid UTF-8 text without NUL bytes", path)
	}
	if _, smuggled := ContainsCredentialMaterial(content); smuggled {
		return http.StatusForbidden, ErrCodeCredentialsViaForm, "Credentials are entered by the user in the credential form (use {{secret.NAME}} references), never authored in skill package files."
	}
	return 0, "", ""
}

func (h *Handler) skillFileStorageAvailable() bool {
	if h == nil || h.internalSkills == nil {
		return false
	}
	repoExec, ok := h.internalSkills.(*repositoryInternalSkillExecutor)
	if !ok {
		return true
	}
	if repoExec.files == nil {
		return false
	}
	_, bounded := repoExec.files.(skillsapi.BoundedPackageFileWriter)
	return bounded
}

func compactSkillFileMap(entry skillsapi.SkillFileEntry) map[string]any {
	return map[string]any{
		"path":         entry.Path,
		"size_bytes":   entry.Size,
		"is_text":      entry.IsText,
		"sha256":       entry.SHA256,
		"content_type": entry.ContentType,
	}
}

func compactSkillFileList(entries []skillsapi.SkillFileEntry) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, compactSkillFileMap(e))
	}
	return out
}

func (executor *repositoryInternalSkillExecutor) resolveSkillVersion(
	ctx context.Context,
	projectID string,
	arguments map[string]any,
) (skillID string, versionID string, skill skillsapi.Skill, errExec *internalApplicationExecution, err error) {
	skillID, idErr := requiredIDArgument(arguments, "skill_id")
	if idErr != nil {
		res, _ := internalSkillBadRequest(idErr.Error())
		return "", "", skillsapi.Skill{}, &res, nil
	}
	if raw, present := arguments["version_id"]; present {
		versionID, idErr = positiveIDValue(raw, "version_id")
		if idErr != nil {
			res, _ := internalSkillBadRequest(idErr.Error())
			return "", "", skillsapi.Skill{}, &res, nil
		}
		skill, err = executor.repo.GetVersion(ctx, projectID, skillID, versionID)
	} else {
		skill, err = executor.repo.Get(ctx, projectID, skillID)
	}
	if err != nil {
		res, repoErr := internalSkillRepositoryError(err)
		return "", "", skillsapi.Skill{}, &res, repoErr
	}
	if versionID == "" {
		if skill.VersionDetails != nil && skill.VersionDetails.ID != "" {
			versionID = skill.VersionDetails.ID
		} else if skill.DefaultVersionID != "" {
			versionID = skill.DefaultVersionID
		}
	}
	if versionID == "" {
		res, _ := internalSkillNotFound("skill version not found")
		return "", "", skillsapi.Skill{}, &res, nil
	}
	return skillID, versionID, skill, nil, nil
}

func checkDraftSkillVersion(skill skillsapi.Skill) (internalApplicationExecution, bool) {
	if skill.VersionDetails == nil {
		return internalApplicationExecution{}, false
	}
	switch skill.VersionDetails.Status {
	case "published":
		res, _ := jsonExecution(http.StatusConflict, map[string]any{
			"error": "Unpublish first. Cannot modify files of a published version.",
		})
		return res, true
	case "embedded":
		res, _ := jsonExecution(http.StatusConflict, map[string]any{
			"error": "Cannot modify files of an embedded version.",
		})
		return res, true
	default:
		return internalApplicationExecution{}, false
	}
}

// expectedManifestArgument is set by builder_apply: the file manifest the
// proposal was made against. A write that finds another manifest answers with
// the same conflict that builder_apply gives when the entity changed.
const expectedManifestArgument = "expected_manifest_sha256"

type builderApplyCallKey struct{}

// withBuilderApplyCall marks a context as belonging to builder_apply. Only
// such calls may pass expectedManifestArgument; for every other caller the
// argument is ignored.
func withBuilderApplyCall(ctx context.Context) context.Context {
	return context.WithValue(ctx, builderApplyCallKey{}, true)
}

func withExpectedManifestArgument(ctx context.Context, arguments map[string]any) (context.Context, *internalApplicationExecution) {
	if applying, _ := ctx.Value(builderApplyCallKey{}).(bool); !applying {
		return ctx, nil
	}
	raw, present := arguments[expectedManifestArgument]
	if !present {
		return ctx, nil
	}
	expected, ok := raw.(string)
	if !ok {
		res, _ := internalSkillBadRequest(expectedManifestArgument + " must be a string")
		return ctx, &res
	}
	return skillsapi.WithExpectedManifest(ctx, expected), nil
}

func skillFileWriteError(err error) (internalApplicationExecution, error) {
	if errors.Is(err, skillsapi.ErrSkillManifestChanged) {
		return jsonExecution(http.StatusConflict, map[string]any{
			"status":  "conflict",
			"message": "Entity changed after changeset was proposed; re-read and re-propose.",
		})
	}
	return internalSkillRepositoryError(err)
}

func skillFilesUnavailable() (internalApplicationExecution, error) {
	return jsonExecution(http.StatusServiceUnavailable, map[string]any{
		"error": "skill package file storage is unavailable",
	})
}

func (executor *repositoryInternalSkillExecutor) listFiles(
	ctx context.Context,
	projectID string,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	if executor.files == nil {
		return skillFilesUnavailable()
	}
	skillID, versionID, _, errExec, err := executor.resolveSkillVersion(ctx, projectID, arguments)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if errExec != nil {
		return *errExec, nil
	}
	entries, err := executor.files.ListVersionFiles(ctx, projectID, skillID, versionID)
	if err != nil {
		return internalSkillRepositoryError(err)
	}
	return jsonExecution(http.StatusOK, map[string]any{
		"skill_id":        skillID,
		"version_id":      versionID,
		"manifest_sha256": skillsapi.ComputeManifestSHA256(entries),
		"files":           compactSkillFileList(entries),
	})
}

func (executor *repositoryInternalSkillExecutor) getFile(
	ctx context.Context,
	projectID string,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	if executor.files == nil {
		return skillFilesUnavailable()
	}
	skillID, versionID, _, errExec, err := executor.resolveSkillVersion(ctx, projectID, arguments)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if errExec != nil {
		return *errExec, nil
	}
	rawPath, ok := arguments["path"].(string)
	if !ok {
		return internalSkillBadRequest("path must be a string")
	}
	normalized, pathErr := normalizeMCPSkillReadPath(rawPath)
	if pathErr != nil {
		return internalSkillRepositoryError(pathErr)
	}
	var offsetBytes uint64
	if rawOffset, present := arguments["offset_bytes"]; present {
		parsed, parseErr := strconv.ParseUint(scalarArgument(rawOffset), 10, 64)
		if parseErr != nil {
			return internalSkillBadRequest("offset_bytes must be a non-negative integer")
		}
		offsetBytes = parsed
	}
	maxBytes := maxMCPSkillReadBytes
	if rawMax, present := arguments["max_bytes"]; present {
		parsed, parseErr := boundedIntegerArgument(arguments, "max_bytes", maxMCPSkillReadBytes, minMCPSkillReadBytes, maxMCPSkillReadBytes)
		if parseErr != nil || rawMax == nil {
			return internalSkillBadRequest("max_bytes must be between " + strconv.Itoa(minMCPSkillReadBytes) + " and " + strconv.Itoa(maxMCPSkillReadBytes))
		}
		maxBytes = parsed
	}

	// Check manifest metadata first so binary files are refused cleanly without
	// downloading large object payloads into memory.
	entries, err := executor.files.ListVersionFiles(ctx, projectID, skillID, versionID)
	if err != nil {
		return internalSkillRepositoryError(err)
	}
	var found *skillsapi.SkillFileEntry
	for i := range entries {
		if entries[i].Path == normalized {
			found = &entries[i]
			break
		}
	}
	if found == nil {
		return internalSkillNotFound(fmt.Sprintf("file %q not found in skill version %s", normalized, versionID))
	}
	if !found.IsText {
		return jsonExecution(http.StatusUnprocessableEntity, map[string]any{
			"status":       "refused",
			"code":         "non_text_file",
			"message":      fmt.Sprintf("file %q is binary and cannot be read as UTF-8 text", found.Path),
			"path":         found.Path,
			"size_bytes":   found.Size,
			"content_type": found.ContentType,
			"is_text":      false,
			"sha256":       found.SHA256,
		})
	}

	entry, data, err := executor.files.GetVersionFile(ctx, projectID, skillID, versionID, normalized)
	if err != nil {
		return internalSkillRepositoryError(err)
	}
	if !entry.IsText || !utf8.Valid(data) {
		return jsonExecution(http.StatusUnprocessableEntity, map[string]any{
			"status":       "refused",
			"code":         "non_text_file",
			"message":      fmt.Sprintf("file %q is binary and cannot be read as UTF-8 text", entry.Path),
			"path":         entry.Path,
			"size_bytes":   entry.Size,
			"content_type": entry.ContentType,
			"is_text":      false,
			"sha256":       entry.SHA256,
		})
	}
	total := uint64(len(data))
	if offsetBytes > total {
		return internalSkillBadRequest("offset_bytes exceeds file size")
	}
	if offsetBytes < total && !utf8.RuneStart(data[offsetBytes]) {
		return internalSkillBadRequest("offset_bytes must align on a UTF-8 character boundary")
	}
	end := total
	if end-offsetBytes > uint64(maxBytes) {
		end = offsetBytes + uint64(maxBytes)
		for end > offsetBytes && !utf8.Valid(data[offsetBytes:end]) {
			end--
		}
	}
	content := RedactCredentialString(string(data[offsetBytes:end]))
	return jsonExecution(http.StatusOK, map[string]any{
		"skill_id":     skillID,
		"version_id":   versionID,
		"path":         entry.Path,
		"size_bytes":   entry.Size,
		"sha256":       entry.SHA256,
		"content_type": entry.ContentType,
		"is_text":      true,
		"offset_bytes": offsetBytes,
		"content":      content,
		"eof":          end >= total,
		"truncated":    end < total,
	})
}

func (executor *repositoryInternalSkillExecutor) putFile(
	ctx context.Context,
	projectID string,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	if executor.files == nil {
		return skillFilesUnavailable()
	}
	rawPath, ok := arguments["path"].(string)
	if !ok {
		return internalSkillBadRequest("path must be a string")
	}
	normalized, guidance, pathErr := validateMCPSkillFilePath(rawPath)
	if pathErr != nil {
		return internalSkillRepositoryError(pathErr)
	}
	content, ok := arguments["content"].(string)
	if !ok {
		return internalSkillBadRequest("content must be a string")
	}
	if status, code, msg := validateMCPSkillTextContent(normalized, content); status != 0 {
		if code != "" {
			return jsonExecution(status, map[string]any{
				"status":  "refused",
				"code":    code,
				"field":   "content",
				"message": msg,
			})
		}
		return jsonExecution(status, map[string]any{"error": msg})
	}

	skillID, versionID, skill, errExec, err := executor.resolveSkillVersion(ctx, projectID, arguments)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if errExec != nil {
		return *errExec, nil
	}
	if conflict, frozen := checkDraftSkillVersion(skill); frozen {
		return conflict, nil
	}

	boundedWriter, ok := executor.files.(skillsapi.BoundedPackageFileWriter)
	if !ok {
		return skillFilesUnavailable()
	}
	guardedCtx, badArg := withExpectedManifestArgument(ctx, arguments)
	if badArg != nil {
		return *badArg, nil
	}
	saved, manifestSHA, err := boundedWriter.PutVersionFileWithLimits(
		guardedCtx, projectID, skillID, versionID, normalized, []byte(content),
		maxMCPSkillPackageFiles, maxMCPSkillPackageTotalBytes,
	)
	if err != nil {
		return skillFileWriteError(err)
	}
	resp := map[string]any{
		"skill_id":        skillID,
		"version_id":      versionID,
		"manifest_sha256": manifestSHA,
		"file":            compactSkillFileMap(saved),
	}
	if guidance != "" {
		resp["guidance"] = guidance
	}
	return jsonExecution(http.StatusOK, resp)
}

func (executor *repositoryInternalSkillExecutor) renameFile(
	ctx context.Context,
	projectID string,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	if executor.files == nil {
		return skillFilesUnavailable()
	}
	rawPath, ok := arguments["path"].(string)
	if !ok {
		return internalSkillBadRequest("path must be a string")
	}
	srcPath, pathErr := normalizeMCPSkillReadPath(rawPath)
	if pathErr != nil {
		return internalSkillRepositoryError(pathErr)
	}
	rawNewPath, ok := arguments["new_path"].(string)
	if !ok {
		return internalSkillBadRequest("new_path must be a string")
	}
	dstPath, guidance, pathErr := validateMCPSkillFilePath(rawNewPath)
	if pathErr != nil {
		return internalSkillRepositoryError(pathErr)
	}

	skillID, versionID, skill, errExec, err := executor.resolveSkillVersion(ctx, projectID, arguments)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if errExec != nil {
		return *errExec, nil
	}
	if conflict, frozen := checkDraftSkillVersion(skill); frozen {
		return conflict, nil
	}

	if strings.HasPrefix(dstPath, "scripts/") && strings.HasSuffix(strings.ToLower(dstPath), ".py") {
		entries, err := executor.files.ListVersionFiles(ctx, projectID, skillID, versionID)
		if err != nil {
			return internalSkillRepositoryError(err)
		}
		var srcEntry *skillsapi.SkillFileEntry
		srcLower := strings.ToLower(srcPath)
		for i := range entries {
			if strings.ToLower(entries[i].Path) == srcLower {
				srcEntry = &entries[i]
				break
			}
		}
		if srcEntry == nil {
			return internalSkillNotFound(fmt.Sprintf("file %q not found in skill version %s", srcPath, versionID))
		}
		if !srcEntry.IsText {
			return jsonExecution(http.StatusUnprocessableEntity, map[string]any{
				"status":       "refused",
				"code":         "non_text_file",
				"message":      fmt.Sprintf("binary file %q cannot be renamed to a Python script path", srcEntry.Path),
				"path":         srcEntry.Path,
				"size_bytes":   srcEntry.Size,
				"content_type": srcEntry.ContentType,
				"is_text":      false,
				"sha256":       srcEntry.SHA256,
			})
		}
		if srcEntry.Size > maxMCPSkillChangesetFileSize {
			return internalSkillBadRequest(fmt.Sprintf("file %q exceeds %d bytes limit for Python scripts", srcEntry.Path, maxMCPSkillChangesetFileSize))
		}
		_, data, err := executor.files.GetVersionFile(ctx, projectID, skillID, versionID, srcEntry.Path)
		if err != nil {
			return internalSkillRepositoryError(err)
		}
		if status, code, msg := validateMCPSkillTextContent(dstPath, string(data)); status != 0 {
			if code != "" {
				return jsonExecution(status, map[string]any{
					"status":  "refused",
					"code":    code,
					"field":   "content",
					"message": msg,
				})
			}
			return jsonExecution(status, map[string]any{"error": msg})
		}
	}

	guardedCtx, badArg := withExpectedManifestArgument(ctx, arguments)
	if badArg != nil {
		return *badArg, nil
	}
	updated, err := executor.files.RenameVersionFile(guardedCtx, projectID, skillID, versionID, srcPath, dstPath)
	if err != nil {
		return skillFileWriteError(err)
	}
	updatedEntries, err := executor.files.ListVersionFiles(ctx, projectID, skillID, versionID)
	if err != nil {
		return internalSkillRepositoryError(err)
	}
	resp := map[string]any{
		"skill_id":        skillID,
		"version_id":      versionID,
		"manifest_sha256": skillsapi.ComputeManifestSHA256(updatedEntries),
		"file":            compactSkillFileMap(updated),
	}
	if guidance != "" {
		resp["guidance"] = guidance
	}
	return jsonExecution(http.StatusOK, resp)
}

func (executor *repositoryInternalSkillExecutor) deleteFile(
	ctx context.Context,
	projectID string,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	if executor.files == nil {
		return skillFilesUnavailable()
	}
	rawPath, ok := arguments["path"].(string)
	if !ok {
		return internalSkillBadRequest("path must be a string")
	}
	normalized, pathErr := normalizeMCPSkillReadPath(rawPath)
	if pathErr != nil {
		return internalSkillRepositoryError(pathErr)
	}

	skillID, versionID, skill, errExec, err := executor.resolveSkillVersion(ctx, projectID, arguments)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if errExec != nil {
		return *errExec, nil
	}
	if conflict, frozen := checkDraftSkillVersion(skill); frozen {
		return conflict, nil
	}

	guardedCtx, badArg := withExpectedManifestArgument(ctx, arguments)
	if badArg != nil {
		return *badArg, nil
	}
	if err := executor.files.DeleteVersionFile(guardedCtx, projectID, skillID, versionID, normalized); err != nil {
		return skillFileWriteError(err)
	}
	updatedEntries, err := executor.files.ListVersionFiles(ctx, projectID, skillID, versionID)
	if err != nil {
		return internalSkillRepositoryError(err)
	}
	return jsonExecution(http.StatusOK, map[string]any{
		"skill_id":        skillID,
		"version_id":      versionID,
		"deleted_path":    normalized,
		"manifest_sha256": skillsapi.ComputeManifestSHA256(updatedEntries),
	})
}

// Builder declarative multi-file skill mutation structures and helpers.

type builderSkillFileUpsert struct {
	Path    string
	Content string
}

type builderSkillFileRename struct {
	From string
	To   string
}

type builderSkillFileOps struct {
	Files       []builderSkillFileUpsert
	RenameFiles []builderSkillFileRename
	DeleteFiles []string
	Guidance    []string
}

func (o builderSkillFileOps) empty() bool {
	return len(o.Files) == 0 && len(o.RenameFiles) == 0 && len(o.DeleteFiles) == 0
}

func addUniqueGuidance(list []string, msg string) []string {
	if msg == "" {
		return list
	}
	for _, existing := range list {
		if existing == msg {
			return list
		}
	}
	return append(list, msg)
}

func parseBuilderSkillFileOps(op string, changes map[string]any, upsertKey string) (builderSkillFileOps, int, string, string) {
	var parsed builderSkillFileOps
	if changes == nil {
		return parsed, 0, "", ""
	}
	if rawFiles, present := changes[upsertKey]; present {
		arr, ok := rawFiles.([]any)
		if !ok {
			return parsed, http.StatusBadRequest, "", upsertKey + " must be an array of {path, content} objects"
		}
		if len(arr) > maxMCPSkillChangesetFiles {
			return parsed, http.StatusBadRequest, "", fmt.Sprintf("%s exceeds maximum %d files per changeset", upsertKey, maxMCPSkillChangesetFiles)
		}
		seen := make(map[string]struct{}, len(arr))
		totalBytes := 0
		for i, item := range arr {
			obj, ok := item.(map[string]any)
			if !ok {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("%s[%d] must be an object with path and content", upsertKey, i)
			}
			for k := range obj {
				if k != "path" && k != "content" {
					return parsed, http.StatusBadRequest, "", fmt.Sprintf("%s[%d] contains unsupported field %q", upsertKey, i, k)
				}
			}
			rawPath, ok := obj["path"].(string)
			if !ok {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("%s[%d].path must be a string", upsertKey, i)
			}
			norm, guidance, pathErr := validateMCPSkillFilePath(rawPath)
			if pathErr != nil {
				return parsed, http.StatusBadRequest, "", pathErr.Error()
			}
			content, ok := obj["content"].(string)
			if !ok {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("%s[%d].content must be a string", upsertKey, i)
			}
			if status, code, msg := validateMCPSkillTextContent(norm, content); status != 0 {
				return parsed, status, code, msg
			}
			totalBytes += len(content)
			if totalBytes > maxMCPSkillChangesetTotal {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("total authored file bytes exceed %d bytes per changeset", maxMCPSkillChangesetTotal)
			}
			lower := strings.ToLower(norm)
			if _, dup := seen[lower]; dup {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("duplicate file path %q (case-insensitive) in changeset", norm)
			}
			seen[lower] = struct{}{}
			parsed.Files = append(parsed.Files, builderSkillFileUpsert{Path: norm, Content: content})
			parsed.Guidance = addUniqueGuidance(parsed.Guidance, guidance)
		}
	}

	if rawRenames, present := changes["rename_files"]; present {
		if op == "create" {
			return parsed, http.StatusBadRequest, "", "rename_files is only valid on skill update"
		}
		arr, ok := rawRenames.([]any)
		if !ok {
			return parsed, http.StatusBadRequest, "", "rename_files must be an array of {from, to} objects"
		}
		if len(arr) > maxMCPSkillChangesetFiles {
			return parsed, http.StatusBadRequest, "", fmt.Sprintf("rename_files exceeds maximum %d items per changeset", maxMCPSkillChangesetFiles)
		}
		seenFrom := make(map[string]struct{}, len(arr))
		seenTo := make(map[string]struct{}, len(arr))
		for i, item := range arr {
			obj, ok := item.(map[string]any)
			if !ok {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("rename_files[%d] must be an object with from and to", i)
			}
			for k := range obj {
				if k != "from" && k != "to" {
					return parsed, http.StatusBadRequest, "", fmt.Sprintf("rename_files[%d] contains unsupported field %q", i, k)
				}
			}
			rawFrom, ok := obj["from"].(string)
			if !ok {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("rename_files[%d].from must be a string", i)
			}
			fromPath, pathErr := normalizeMCPSkillReadPath(rawFrom)
			if pathErr != nil {
				return parsed, http.StatusBadRequest, "", pathErr.Error()
			}
			rawTo, ok := obj["to"].(string)
			if !ok {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("rename_files[%d].to must be a string", i)
			}
			toPath, guidance, pathErr := validateMCPSkillFilePath(rawTo)
			if pathErr != nil {
				return parsed, http.StatusBadRequest, "", pathErr.Error()
			}
			fromLower := strings.ToLower(fromPath)
			toLower := strings.ToLower(toPath)
			if _, dup := seenFrom[fromLower]; dup {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("duplicate rename source %q (case-insensitive)", fromPath)
			}
			if _, dup := seenTo[toLower]; dup {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("duplicate rename destination %q (case-insensitive)", toPath)
			}
			seenFrom[fromLower] = struct{}{}
			seenTo[toLower] = struct{}{}
			parsed.RenameFiles = append(parsed.RenameFiles, builderSkillFileRename{From: fromPath, To: toPath})
			parsed.Guidance = addUniqueGuidance(parsed.Guidance, guidance)
		}
	}

	if rawDeletes, present := changes["delete_files"]; present {
		if op == "create" {
			return parsed, http.StatusBadRequest, "", "delete_files is only valid on skill update"
		}
		arr, ok := rawDeletes.([]any)
		if !ok {
			return parsed, http.StatusBadRequest, "", "delete_files must be an array of file paths"
		}
		if len(arr) > maxMCPSkillChangesetFiles {
			return parsed, http.StatusBadRequest, "", fmt.Sprintf("delete_files exceeds maximum %d items per changeset", maxMCPSkillChangesetFiles)
		}
		seen := make(map[string]struct{}, len(arr))
		for i, item := range arr {
			rawPath, ok := item.(string)
			if !ok {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("delete_files[%d] must be a string", i)
			}
			norm, pathErr := normalizeMCPSkillReadPath(rawPath)
			if pathErr != nil {
				return parsed, http.StatusBadRequest, "", pathErr.Error()
			}
			lower := strings.ToLower(norm)
			if _, dup := seen[lower]; dup {
				return parsed, http.StatusBadRequest, "", fmt.Sprintf("duplicate delete path %q (case-insensitive)", norm)
			}
			seen[lower] = struct{}{}
			parsed.DeleteFiles = append(parsed.DeleteFiles, norm)
		}
	}

	return parsed, 0, "", ""
}

func simulateSkillFileMutations(existing []skillsapi.SkillFileEntry, ops builderSkillFileOps) (int, string) {
	type simFile struct {
		path string
		size int64
	}
	state := make(map[string]simFile, len(existing))
	for _, e := range existing {
		state[strings.ToLower(e.Path)] = simFile{path: e.Path, size: e.Size}
	}
	for _, delPath := range ops.DeleteFiles {
		lower := strings.ToLower(delPath)
		if _, ok := state[lower]; !ok {
			return http.StatusNotFound, fmt.Sprintf("file %q not found in skill version", delPath)
		}
		delete(state, lower)
	}
	for _, ren := range ops.RenameFiles {
		fromLower := strings.ToLower(ren.From)
		toLower := strings.ToLower(ren.To)
		cur, ok := state[fromLower]
		if !ok {
			return http.StatusNotFound, fmt.Sprintf("file %q not found for rename", ren.From)
		}
		if toLower != fromLower {
			if _, occupied := state[toLower]; occupied {
				return http.StatusConflict, fmt.Sprintf("rename destination %q already exists", ren.To)
			}
		}
		delete(state, fromLower)
		state[toLower] = simFile{path: ren.To, size: cur.size}
	}
	for _, f := range ops.Files {
		state[strings.ToLower(f.Path)] = simFile{path: f.Path, size: int64(len(f.Content))}
	}
	if len(state) > maxMCPSkillPackageFiles {
		return http.StatusBadRequest, fmt.Sprintf("a skill version can hold at most %d files for runtime hydration", maxMCPSkillPackageFiles)
	}
	var total int64
	for _, f := range state {
		total += f.size
	}
	if total > maxMCPSkillPackageTotalBytes {
		return http.StatusBadRequest, fmt.Sprintf("skill package files would exceed %d bytes runtime limit", maxMCPSkillPackageTotalBytes)
	}
	return 0, ""
}

func skillFileEntriesFromState(state map[string]any) []skillsapi.SkillFileEntry {
	raw, ok := state["files"].([]any)
	if !ok {
		if typed, ok := state["files"].([]map[string]any); ok {
			out := make([]skillsapi.SkillFileEntry, 0, len(typed))
			for _, m := range typed {
				out = append(out, skillFileEntryFromMap(m))
			}
			return out
		}
		return nil
	}
	out := make([]skillsapi.SkillFileEntry, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, skillFileEntryFromMap(m))
		}
	}
	return out
}

func skillFileEntryFromMap(m map[string]any) skillsapi.SkillFileEntry {
	p, _ := m["path"].(string)
	sha, _ := m["sha256"].(string)
	ct, _ := m["content_type"].(string)
	isText, _ := m["is_text"].(bool)
	size, _ := integerArg(m["size_bytes"])
	if size == 0 {
		size, _ = integerArg(m["size"])
	}
	return skillsapi.SkillFileEntry{
		Path:        p,
		PathLower:   strings.ToLower(p),
		Size:        size,
		SHA256:      sha,
		ContentType: ct,
		IsText:      isText,
	}
}

func serializeBuilderSkillFileOps(target map[string]any, ops builderSkillFileOps) {
	if len(ops.Files) > 0 {
		upserts := make([]any, 0, len(ops.Files))
		for _, f := range ops.Files {
			upserts = append(upserts, map[string]any{"path": f.Path, "content": f.Content})
		}
		target["file_upserts"] = upserts
	}
	if len(ops.RenameFiles) > 0 {
		renames := make([]any, 0, len(ops.RenameFiles))
		for _, r := range ops.RenameFiles {
			renames = append(renames, map[string]any{"from": r.From, "to": r.To})
		}
		target["rename_files"] = renames
	}
	if len(ops.DeleteFiles) > 0 {
		deletes := make([]any, 0, len(ops.DeleteFiles))
		for _, d := range ops.DeleteFiles {
			deletes = append(deletes, d)
		}
		target["delete_files"] = deletes
	}
}

// filesBeforeUpserts returns the files that exist when the upserts of a
// changeset run: apply deletes first, then renames, then upserts.
func filesBeforeUpserts(existing []skillsapi.SkillFileEntry, ops builderSkillFileOps) map[string]skillsapi.SkillFileEntry {
	state := make(map[string]skillsapi.SkillFileEntry, len(existing))
	for _, e := range existing {
		state[strings.ToLower(e.Path)] = e
	}
	for _, delPath := range ops.DeleteFiles {
		delete(state, strings.ToLower(delPath))
	}
	for _, ren := range ops.RenameFiles {
		fromLower := strings.ToLower(ren.From)
		cur, ok := state[fromLower]
		if !ok {
			continue
		}
		delete(state, fromLower)
		cur.Path = ren.To
		state[strings.ToLower(ren.To)] = cur
	}
	return state
}

// summarizeSkillFileDiff replaces raw file bodies inside builder_propose's diff
// with compact metadata so responses stay bounded while AfterJSON retains exact bytes.
// An upsert onto a path that already holds other content is marked
// replaces_existing and shows the old size and digest next to the new ones.
func summarizeSkillFileDiff(diff []map[string]any, existing []skillsapi.SkillFileEntry, ops builderSkillFileOps) []map[string]any {
	current := filesBeforeUpserts(existing, ops)
	for i := range diff {
		if diff[i]["field"] != "file_upserts" {
			continue
		}
		raw, ok := diff[i]["after"].([]any)
		if !ok {
			continue
		}
		summary := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			p, _ := m["path"].(string)
			content, _ := m["content"].(string)
			sum := sha256.Sum256([]byte(content))
			digest := hex.EncodeToString(sum[:])
			entry := map[string]any{
				"path":       p,
				"size_bytes": len(content),
				"sha256":     digest,
			}
			if old, found := current[strings.ToLower(p)]; found && old.SHA256 != digest {
				entry["replaces_existing"] = true
				entry["old_size_bytes"] = old.Size
				entry["old_sha256"] = old.SHA256
			}
			summary = append(summary, entry)
		}
		diff[i]["after"] = summary
	}
	return diff
}

func parsePositiveIDArg(raw any) (int64, bool) {
	if raw == nil {
		return 0, false
	}
	parsed, err := strconv.ParseInt(strings.TrimSpace(scalarArgument(raw)), 10, 64)
	if err != nil || parsed <= 0 {
		return 0, false
	}
	return parsed, true
}

func sortSkillFileEntries(entries []skillsapi.SkillFileEntry) {
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
}

func partialFailureStatus(opStatus int) int {
	// Keep 4xx statuses so callers see the exact refusal class; map 5xx/unset
	// to 422 so callInternalBuilderTool preserves the safe typed partial_failure
	// payload instead of replacing it with the generic 5xx redaction string.
	if opStatus >= http.StatusBadRequest && opStatus < http.StatusInternalServerError {
		return opStatus
	}
	return http.StatusUnprocessableEntity
}

func extractSkillFileErrorMessage(res internalApplicationExecution, err error) string {
	if err != nil || res.status >= http.StatusInternalServerError {
		return "skill file operation failed"
	}
	var body map[string]any
	if json.Unmarshal(res.body, &body) == nil {
		if msg, ok := body["message"].(string); ok && msg != "" {
			return msg
		}
		if msg, ok := body["error"].(string); ok && msg != "" {
			return msg
		}
	}
	return fmt.Sprintf("HTTP %d", res.status)
}
