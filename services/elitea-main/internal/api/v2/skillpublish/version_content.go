package skillpublish

// What a copy of a skill version carries. A publish makes two copies of a
// version (the snapshot in the source project and the version in the catalog),
// and "Add to Agent" makes a third one from the catalog. Each copy carries the
// whole version, not the instructions and the tags only:
//
//   - the name, instructions and tags of the version, written by insertVersion;
//   - the presentation keys of its meta, the icon (presentationMeta, an allow list);
//   - the Agent Skills front matter, the run settings and the package files, with
//     their blobs in the object store (repos.SkillVersionContent).
//
// The other keys of the meta, the lineage keys (source_*, parent_*, published_by)
// among them, are not copied. Each copy writes its own lineage.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	// metaKeyPublishedBy is the lineage key that names the publisher.
	metaKeyPublishedBy = "published_by"
	// metaKeyPrefixSource and metaKeyPrefixParent start the lineage keys that
	// name the project and the version a copy was made from.
	metaKeyPrefixSource = "source_"
	metaKeyPrefixParent = "parent_"

	// versionContentFailedCode is the error code of a copy that stops because
	// the content of the version could not be copied.
	versionContentFailedCode = "version_content_failed"
	// versionContentFailedMessage is what the caller reads. The cause is in the
	// log, not in the answer.
	versionContentFailedMessage = "The files of the skill version could not be copied. Try again later."
)

// isLineageKey reports whether a version meta key names where a copy came from.
func isLineageKey(key string) bool {
	return strings.HasPrefix(key, metaKeyPrefixSource) || strings.HasPrefix(key, metaKeyPrefixParent) || key == metaKeyPublishedBy
}

// presentationMetaKeys are the version meta keys that a copy carries: the keys
// that the Catalog and the skill list show. It is an allow list, so a new
// private key of a version never goes to the Catalog by default. A version
// from an import can hold any key in its meta.
var presentationMetaKeys = []string{
	// metaKeyIcon is the icon of the skill, a {name, url} object.
	metaKeyIcon,
}

// metaKeyIcon is the meta key of the icon of a skill version.
const metaKeyIcon = "icon_meta"

// presentationMeta is the part of the meta of a version that a copy keeps, for
// example `icon_meta`. It returns a new map.
func presentationMeta(meta map[string]any) map[string]any {
	out := make(map[string]any, len(presentationMetaKeys))
	for _, key := range presentationMetaKeys {
		if value, ok := meta[key]; ok {
			out[key] = value
		}
	}
	return out
}

// copyMeta is the meta of a copy: the presentation keys of the source, then the
// lineage keys of the copy. A lineage key wins over a key of the same name.
func copyMeta(source map[string]any, lineage map[string]any) map[string]any {
	out := presentationMeta(source)
	for key, value := range lineage {
		out[key] = value
	}
	return out
}

// stageContent reads the content of a version in its project and puts the blobs
// of its files in the key space of each target project. It runs before the
// transaction of the copy.
func (h *Handler) stageContent(ctx context.Context, fromProject string, versionID objectids.SkillVersionID, toProjects ...string) (repos.SkillVersionContent, error) {
	content, err := repos.ReadSkillVersionContent(ctx, h.pool, fromProject, versionID)
	if err != nil {
		return repos.SkillVersionContent{}, err
	}
	return content, h.stageRead(ctx, fromProject, content, toProjects...)
}

// stageRead puts the blobs of content, already read, in the key space of each
// target project.
func (h *Handler) stageRead(ctx context.Context, fromProject string, content repos.SkillVersionContent, toProjects ...string) error {
	// A copy inside the project still checks the limits, so the check does not
	// depend on which target comes first.
	if err := repos.StageSkillVersionContent(ctx, h.store, fromProject, fromProject, content); err != nil {
		return err
	}
	for _, to := range toProjects {
		if err := repos.StageSkillVersionContent(ctx, h.store, fromProject, to, content); err != nil {
			return err
		}
	}
	return nil
}

// contentFailureText is the status and the message that a copy which could not
// carry the content gives. A typed error keeps its status and its message (a
// package over the limits, a stored file that is gone). Any other error is
// logged and answered in general words.
func contentFailureText(err error) (int, string) {
	var apiErr *apierr.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status, apiErr.Message
	}
	return http.StatusInternalServerError, versionContentFailedMessage
}

// contentFailure writes the answer for a copy that could not carry the content.
func contentFailure(ctx context.Context, w http.ResponseWriter, step string, err error) {
	status, message := contentFailureText(err)
	var apiErr *apierr.APIError
	if !errors.As(err, &apiErr) {
		slog.ErrorContext(ctx, "skill version content copy failed", "step", step, "error", err)
	}
	writeJSON(w, status, map[string]any{"error": versionContentFailedCode, "msg": message})
}
