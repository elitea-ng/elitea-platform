package skillpublish

// The gate for what a publish makes readable (#4958). A publish used to carry
// the name, the description and the instructions into the Catalog. It now also
// carries the package files, the front matter and the run settings, so the
// secret check and the validation token cover them too.
//
// One read of the version feeds three things, so what is judged is what is
// written: the scan (findings and warnings), the pin that goes into the
// content hash of the token, and the staging and the rows of the copies.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/publishcontent"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	// fieldFrontmatter and fieldRunSettings name the two JSON documents of a
	// version in a finding.
	fieldFrontmatter = "frontmatter"
	fieldRunSettings = "run_settings"
	// fieldFilePrefix starts the field of a finding about a package file. The
	// path follows it. A finding never holds the matched text.
	fieldFilePrefix = "file:"
	// contentHashVersion is part of the content hash. It was absent before the
	// hash covered the package: a token of the old form never verifies, so the
	// person validates again.
	contentHashVersion = 2
)

// contentReview is the content of one version, read once, and what the gate
// found in it.
type contentReview struct {
	content  repos.SkillVersionContent
	findings []issue
	warnings []issue
	// pin is the SHA-256 of the manifest (path and sha256 of each file), the
	// front matter and the run settings. The content hash of the token covers it.
	pin string
}

// readContentReview reads the content of a version. With scan set it also reads
// the text files and looks for a secret. The limits of a package are checked
// first, so the work is bounded: at most one file is in memory at a time, and a
// file is at most skills.MaxFileSizeBytes.
func (h *Handler) readContentReview(ctx context.Context, projectID string, row skillVersionRow, scan bool) (contentReview, error) {
	content, err := repos.ReadSkillVersionContent(ctx, h.pool, projectID, row.VersionID)
	if err != nil {
		return contentReview{}, err
	}
	review := contentReview{content: content, pin: contentPin(content)}
	if !scan {
		return review, nil
	}
	if len(content.Files) > 0 {
		data := make([]skills.SkillPackageFileData, 0, len(content.Files))
		for _, entry := range content.Files {
			data = append(data, skills.SkillPackageFileData{Entry: entry})
		}
		if err := skills.ValidatePackageEntries(data); err != nil {
			return contentReview{}, err
		}
	}
	review.scan(ctx, h.store, projectID)
	return review, nil
}

// scan fills the findings and the warnings of the review.
func (r *contentReview) scan(ctx context.Context, store storage.ObjectStore, projectID string) {
	for _, doc := range []struct {
		field string
		text  []byte
	}{{fieldFrontmatter, r.content.Frontmatter}, {fieldRunSettings, r.content.RunSettings}} {
		if publishcontent.HasSecret(string(doc.text)) {
			r.findings = append(r.findings, secretIssue(doc.field))
		}
	}
	var binary []string
	for _, entry := range r.content.Files {
		if !entry.IsText {
			binary = append(binary, entry.Path)
			continue
		}
		field := fieldFilePrefix + entry.Path
		text, err := readFileText(ctx, store, projectID, entry)
		if err != nil {
			r.findings = append(r.findings, issue{field, "The file could not be read, so it cannot be checked for secrets",
				"Try again later. A file that cannot be checked is not published"})
			continue
		}
		if publishcontent.HasSecret(text) {
			r.findings = append(r.findings, secretIssue(field))
		}
	}
	if len(binary) > 0 {
		sort.Strings(binary)
		r.warnings = append(r.warnings, issue{"files", "Binary files are not checked for secrets: " + strings.Join(binary, ", "),
			"Check these files yourself before you publish"})
	}
	if n := len(r.content.Files); n > 0 {
		r.warnings = append(r.warnings, issue{"files", fmt.Sprintf("%d package file(s) go to the Catalog and can be read by every person of the deployment", n),
			"Remove a file that is not for everyone"})
	}
}

// secretIssue is the finding for a secret in one field. It names the field,
// never the matched text.
func secretIssue(field string) issue {
	return issue{field, "A value that looks like a secret or an API key is in " + field,
		"Remove the secret — keep credentials in a credential or the vault"}
}

// errFileTooLarge is the error of a stored file that is over the limit of a file.
var errFileTooLarge = errors.New("skill file is over the file limit")

// readFileText reads one text file of a package in full. A whole file is read,
// so a secret cannot hide at the edge of a part. The limit of a file bounds the
// memory. A file that is not there, or that is not what the manifest names,
// is an error.
func readFileText(ctx context.Context, store storage.ObjectStore, projectID string, entry skills.SkillFileEntry) (string, error) {
	if store == nil {
		return "", errors.New("no object store")
	}
	ref, err := storage.NewObjectRef(projectID, skills.SkillFilesBucket, entry.SHA256)
	if err != nil {
		return "", err
	}
	body, _, err := store.Get(ctx, ref, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, skills.MaxFileSizeBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > skills.MaxFileSizeBytes {
		return "", errFileTooLarge
	}
	return string(data), nil
}

// contentPin is the SHA-256 of what a publish writes beside the text fields:
// the manifest in the order of the paths, the front matter and the run settings.
func contentPin(content repos.SkillVersionContent) string {
	type manifestEntry struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	}
	manifest := make([]manifestEntry, 0, len(content.Files))
	for _, entry := range content.Files {
		manifest = append(manifest, manifestEntry{entry.Path, entry.SHA256})
	}
	sort.Slice(manifest, func(i, j int) bool { return manifest[i].Path < manifest[j].Path })
	payload, _ := json.Marshal(map[string]any{
		"manifest":     manifest,
		"frontmatter":  string(content.Frontmatter),
		"run_settings": string(content.RunSettings),
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
