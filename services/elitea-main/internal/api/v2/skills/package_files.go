package skills

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/url"
	posixpath "path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Package limit constants aligned with the Agent Skills specification and
// current platform caps (skill_files.py / skill_utils.py).
const (
	MaxFileSizeBytes    int64 = 10 * 1024 * 1024 // 10 MiB per file
	MaxPackageSizeBytes int64 = 30 * 1024 * 1024 // 30 MiB per skill version / plugin archive
	MaxPackageFiles           = 500              // 500 files per skill version / plugin archive
	MaxPathLength             = 1024
	MaxPathDepth              = 16

	SkillFilesBucket     = "skill-files"
	InstructionsFileName = "skill.md"
	DefaultSweepMinAge   = time.Hour
)

var allowedPackageRoots = map[string]bool{
	"references": true,
	"scripts":    true,
	"assets":     true,
}

var deterministicMediaTypes = map[string]string{
	".md":   "text/markdown",
	".txt":  "text/plain",
	".json": "application/json",
	".yaml": "application/yaml",
	".yml":  "application/yaml",
	".py":   "text/x-python",
	".sh":   "text/x-shellscript",
	".js":   "application/javascript",
	".ts":   "text/typescript",
	".csv":  "text/csv",
	".xml":  "application/xml",
	".html": "text/html",
	".css":  "text/css",
	".svg":  "image/svg+xml",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".pdf":  "application/pdf",
}

// SkillFileEntry describes one stored file row in skill_version_files.
type SkillFileEntry struct {
	ID          objectids.ObjectID `json:"id,omitzero"`
	Path        string             `json:"path"`
	PathLower   string             `json:"path_lower,omitempty"`
	Size        int64              `json:"size"`
	SHA256      string             `json:"sha256"`
	ContentType string             `json:"content_type"`
	IsText      bool               `json:"is_text"`
	CreatedAt   time.Time          `json:"created_at,omitempty"`
}

// SkillPackageFileData pairs a validated manifest entry with its raw bytes.
type SkillPackageFileData struct {
	Entry SkillFileEntry
	Data  []byte
}

// SkillPackageImport carries a parsed skill document and its package files.
type SkillPackageImport struct {
	Name           string
	Description    string
	Instructions   string
	Tags           []string
	Frontmatter    map[string]any
	RunSettings    map[string]any
	Files          []SkillPackageFileData
	ManifestSHA256 string
	UnusedKeys     []string
}

// SkillExportPackage carries a resolved skill version and all its package bytes.
type SkillExportPackage struct {
	Skill Skill
	Files []SkillPackageFileData
}

// SweepResult summarizes an orphan blob sweep for a project.
type SweepResult struct {
	ProjectID string   `json:"project_id"`
	Deleted   []string `json:"deleted"`
	DryRun    bool     `json:"dry_run"`
}

// PackageFileRepository persists skill package files, ref counts, and atomic
// package imports/exports alongside the base SkillsRepo.
type PackageFileRepository interface {
	ListVersionFiles(ctx context.Context, projectID, skillID, versionID string) ([]SkillFileEntry, error)
	GetVersionFile(ctx context.Context, projectID, skillID, versionID, path string) (SkillFileEntry, []byte, error)
	PutVersionFile(ctx context.Context, projectID, skillID, versionID, path string, data []byte) (SkillFileEntry, error)
	RenameVersionFile(ctx context.Context, projectID, skillID, versionID, path, newPath string) (SkillFileEntry, error)
	DeleteVersionFile(ctx context.Context, projectID, skillID, versionID, path string) error
	ImportSkillPackage(ctx context.Context, projectID string, authorID objectids.UserID, pkg SkillPackageImport) (Skill, error)
	ImportPluginPackages(ctx context.Context, projectID string, authorID objectids.UserID, pkgs []SkillPackageImport) ([]Skill, error)
	ExportVersionPackage(ctx context.Context, projectID, skillID, versionID string) (SkillExportPackage, error)
}

// BoundedPackageFileWriter atomically enforces stricter caller-supplied file
// count and total byte ceilings inside the draft-version write transaction
// and returns the committed manifest SHA-256 alongside the saved entry.
type BoundedPackageFileWriter interface {
	PutVersionFileWithLimits(
		ctx context.Context,
		projectID, skillID, versionID, path string,
		data []byte,
		maxFiles int,
		maxPackageBytes int64,
	) (SkillFileEntry, string, error)
}

// ErrSkillManifestChanged is returned by a file write whose caller expected a
// specific file manifest and found a different one under the write lock.
var ErrSkillManifestChanged = errors.New("skill files changed since the expected manifest")

type expectedManifestKey struct{}

// WithExpectedManifest makes the file writes made with the returned context
// (put, rename, delete) refuse with ErrSkillManifestChanged unless the
// version's current manifest_sha256 equals expected. An empty value means the
// version holds no files. The repository compares it under the version lock
// that it already takes, so a save made by someone else in between is never
// overwritten. Writes without this value are not checked.
func WithExpectedManifest(ctx context.Context, expected string) context.Context {
	return context.WithValue(ctx, expectedManifestKey{}, expected)
}

// ExpectedManifest returns the manifest set by WithExpectedManifest.
func ExpectedManifest(ctx context.Context) (string, bool) {
	expected, ok := ctx.Value(expectedManifestKey{}).(string)
	return expected, ok
}

// CheckExpectedManifest returns ErrSkillManifestChanged when the manifest of
// current differs from expected.
func CheckExpectedManifest(expected string, current []SkillFileEntry) error {
	if !strings.EqualFold(expected, ComputeManifestSHA256(current)) {
		return ErrSkillManifestChanged
	}
	return nil
}

// ValidateRawFilePathParam inspects the raw URL path tail before chi/url
// decoding so encoded slashes (%2F), backslashes (%5C), NUL (%00), traversal
// segments, CRLF, and Unicode line/paragraph separators cannot escape.
func ValidateRawFilePathParam(rawURI string) error {
	lower := strings.ToLower(rawURI)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return apierr.BadRequest("file path contains forbidden encoded separator or null byte")
	}
	if strings.ContainsAny(rawURI, "\r\n\x00") ||
		strings.Contains(rawURI, "\u2028") ||
		strings.Contains(rawURI, "\u2029") ||
		strings.Contains(rawURI, "\u0085") {
		return apierr.BadRequest("file path contains forbidden control or separator characters")
	}
	decoded, err := url.PathUnescape(rawURI)
	if err != nil {
		return apierr.BadRequest("file path contains invalid URL encoding")
	}
	if strings.ContainsAny(decoded, "\r\n\x00\\") {
		return apierr.BadRequest("file path contains forbidden characters")
	}
	for _, seg := range strings.Split(decoded, "/") {
		if seg == ".." {
			return apierr.BadRequest("file path cannot contain parent traversal")
		}
	}
	return nil
}

// NormalizeSkillFilePath validates and normalizes a relative POSIX path under
// references/..., scripts/..., or assets/....
func NormalizeSkillFilePath(raw string) (string, error) {
	candidate := strings.TrimSpace(raw)
	candidate = strings.TrimPrefix(candidate, "./")
	if candidate == "" {
		return "", apierr.BadRequest("file path is required")
	}
	if !utf8.ValidString(candidate) {
		return "", apierr.BadRequest("file path must be valid UTF-8")
	}
	for _, r := range candidate {
		if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' || r == '\u0085' {
			return "", apierr.BadRequest("file path contains control or separator characters")
		}
	}
	if strings.HasPrefix(candidate, "/") || strings.Contains(candidate, "\\") || strings.ContainsRune(candidate, 0) {
		return "", apierr.BadRequest("file path must be a relative POSIX path under references/, scripts/, or assets/")
	}
	if len(candidate) > MaxPathLength {
		return "", apierr.BadRequest(fmt.Sprintf("file path exceeds %d characters", MaxPathLength))
	}
	if strings.EqualFold(candidate, InstructionsFileName) {
		return "", apierr.BadRequest("SKILL.md is the version's instructions; edit them instead of uploading a file")
	}
	parts := strings.Split(candidate, "/")
	if len(parts) > MaxPathDepth {
		return "", apierr.BadRequest(fmt.Sprintf("file path is nested deeper than %d folders", MaxPathDepth))
	}
	if strings.Contains(parts[0], ":") {
		return "", apierr.BadRequest("file path cannot contain a drive prefix")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", apierr.BadRequest("file path contains invalid segment")
		}
	}
	if len(parts) < 2 || !allowedPackageRoots[parts[0]] {
		return "", apierr.BadRequest("package files must live under references/, scripts/, or assets/")
	}
	return candidate, nil
}

// IsTextContent reports whether data is valid UTF-8 without NUL bytes.
func IsTextContent(data []byte) bool {
	return bytes.IndexByte(data, 0) < 0 && utf8.Valid(data)
}

// DetectContentType returns a deterministic MIME type bounded to 255 characters.
func DetectContentType(filePath string, isText bool) string {
	ext := strings.ToLower(posixpath.Ext(filePath))
	if mt, ok := deterministicMediaTypes[ext]; ok {
		return mt
	}
	if ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			if semi := strings.IndexByte(mt, ';'); semi > 0 {
				mt = strings.TrimSpace(mt[:semi])
			}
			if len(mt) <= 255 {
				return mt
			}
		}
	}
	if isText {
		return "text/plain"
	}
	return "application/octet-stream"
}

// BuildSkillFileEntry constructs a validated manifest entry and byte payload.
func BuildSkillFileEntry(path string, data []byte) (SkillPackageFileData, error) {
	normalized, err := NormalizeSkillFilePath(path)
	if err != nil {
		return SkillPackageFileData{}, err
	}
	if int64(len(data)) > MaxFileSizeBytes {
		return SkillPackageFileData{}, apierr.BadRequest(fmt.Sprintf(
			"file %q is %s; maximum allowed per file is %s",
			normalized, describeSize(int64(len(data))), describeSize(MaxFileSizeBytes),
		))
	}
	sum := sha256.Sum256(data)
	isText := IsTextContent(data)
	return SkillPackageFileData{
		Entry: SkillFileEntry{
			Path:        normalized,
			PathLower:   strings.ToLower(normalized),
			Size:        int64(len(data)),
			SHA256:      hex.EncodeToString(sum[:]),
			ContentType: DetectContentType(normalized, isText),
			IsText:      isText,
		},
		Data: data,
	}, nil
}

// ValidatePackageLimits enforces per-file, total-file-count, and total-size caps.
func ValidatePackageLimits(existing []SkillFileEntry, incomingPath string, incomingSize int64) error {
	return ValidatePackageLimitsWithCaps(existing, incomingPath, incomingSize, MaxPackageFiles, MaxPackageSizeBytes)
}

// ValidatePackageLimitsWithCaps enforces per-file and caller-supplied package
// count and total byte ceilings (bounded to MaxPackageFiles and MaxPackageSizeBytes).
func ValidatePackageLimitsWithCaps(existing []SkillFileEntry, incomingPath string, incomingSize int64, maxFiles int, maxPackageBytes int64) error {
	if maxFiles <= 0 || maxFiles > MaxPackageFiles {
		maxFiles = MaxPackageFiles
	}
	if maxPackageBytes <= 0 || maxPackageBytes > MaxPackageSizeBytes {
		maxPackageBytes = MaxPackageSizeBytes
	}
	if incomingSize < 0 {
		return apierr.BadRequest("file size cannot be negative")
	}
	if incomingSize > MaxFileSizeBytes {
		return apierr.BadRequest(fmt.Sprintf(
			"file %q is %s; maximum allowed per file is %s",
			incomingPath, describeSize(incomingSize), describeSize(MaxFileSizeBytes),
		))
	}
	incomingLower := strings.ToLower(incomingPath)
	var count int
	var totalBytes int64
	for _, entry := range existing {
		if strings.ToLower(entry.Path) == incomingLower {
			continue
		}
		count++
		totalBytes += entry.Size
	}
	if count+1 > maxFiles {
		return apierr.BadRequest(fmt.Sprintf("a skill version can hold at most %d files", maxFiles))
	}
	if totalBytes+incomingSize > maxPackageBytes {
		return apierr.BadRequest(fmt.Sprintf(
			"package files would total %s; maximum allowed is %s",
			describeSize(totalBytes+incomingSize), describeSize(maxPackageBytes),
		))
	}
	return nil
}

// ValidatePackageEntries checks an entire package slice for duplicate
// case-insensitive paths and aggregate size/count caps.
func ValidatePackageEntries(entries []SkillPackageFileData) error {
	seen := make(map[string]struct{}, len(entries))
	acc := make([]SkillFileEntry, 0, len(entries))
	for _, item := range entries {
		lower := strings.ToLower(item.Entry.Path)
		if _, dup := seen[lower]; dup {
			return apierr.BadRequest(fmt.Sprintf("duplicate package file path %q (case-insensitive)", item.Entry.Path))
		}
		if err := ValidatePackageLimits(acc, item.Entry.Path, item.Entry.Size); err != nil {
			return err
		}
		seen[lower] = struct{}{}
		acc = append(acc, item.Entry)
	}
	return nil
}

// ComputeManifestSHA256 computes a deterministic domain-separated SHA-256 hex
// digest over the version's sorted file manifest, or "" when empty.
func ComputeManifestSHA256(entries []SkillFileEntry) string {
	if len(entries) == 0 {
		return ""
	}
	sorted := make([]SkillFileEntry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool {
		li := strings.ToLower(sorted[i].Path)
		lj := strings.ToLower(sorted[j].Path)
		if li != lj {
			return li < lj
		}
		return sorted[i].Path < sorted[j].Path
	})

	h := sha256.New()
	_, _ = h.Write([]byte("elitea-skill-manifest-v1\n"))
	for _, e := range sorted {
		_, _ = h.Write([]byte(strings.ToLower(e.Path)))
		_, _ = h.Write([]byte{'\t'})
		_, _ = h.Write([]byte(strconv.FormatInt(e.Size, 10)))
		_, _ = h.Write([]byte{'\t'})
		_, _ = h.Write([]byte(e.SHA256))
		_, _ = h.Write([]byte{'\t'})
		if e.IsText {
			_, _ = h.Write([]byte{'1'})
		} else {
			_, _ = h.Write([]byte{'0'})
		}
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func describeSize(size int64) string {
	if size >= 1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(size)/(1024*1024))
	}
	return fmt.Sprintf("%.0f KB", float64(size)/1024)
}
