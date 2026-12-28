// Package projectbackups serves the routes of project backup and restore
// (issue 3920) under /projects/{projectID}. Every route is gated by one of
// three permissions that only the project role admin holds. The work runs in
// the journal (internal/projectbackup); a route only reads the journal and
// queues a job, except the preview, which reads an archive and writes nothing.
package projectbackups

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/generated"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// The permissions of the three groups of routes.
const (
	PermissionCreate   = "project.backup.create"
	PermissionDownload = "project.backup.download"
	PermissionRestore  = "project.restore.apply"
)

// Paths, relative to /api/v2.
const (
	OptionsPath             = "/projects/{projectID}/backup_options"
	BackupsPath             = "/projects/{projectID}/backups"
	BackupPath              = "/projects/{projectID}/backups/{backup_id}"
	BackupCancelPath        = "/projects/{projectID}/backups/{backup_id}:cancel"
	BackupDownloadPath      = "/projects/{projectID}/backups/{backup_id}/download"
	BackupPreviewPath       = "/projects/{projectID}/backups/{backup_id}:preview"
	RestorePreviewsPath     = "/projects/{projectID}/restore_previews"
	RestorePreviewPath      = "/projects/{projectID}/restore_previews/{previewID}"
	RestorePreviewAgainPath = "/projects/{projectID}/restore_previews/{preview_id}:preview"
	RestoredRunsPath        = "/projects/{projectID}/restored_runs"
	RestoresPath            = "/projects/{projectID}/restores"
	RestorePath             = "/projects/{projectID}/restores/{restore_id}"
	RestoreCancelPath       = "/projects/{projectID}/restores/{restore_id}:cancel"
)

// ProjectMaker makes the project of a restore into a new project, and removes
// it again when the job cannot be queued.
type ProjectMaker interface {
	Make(ctx context.Context, name, ownerEmail string, owner objectids.UserID) (objectids.ProjectID, error)
	Remove(ctx context.Context, project objectids.ProjectID) error
}

// WaitingAgent is a restored agent that has memory entries waiting for approval.
type WaitingAgent struct {
	ID    objectids.ApplicationID
	Name  string
	Count int
}

// MemoryWaiting reads the live state of the memory that a restore wrote.
type MemoryWaiting interface {
	// Waiting lists the agents of the target project with pending entries that
	// the restore wrote, only agents that person may approve for.
	Waiting(ctx context.Context, target objectids.ProjectID, restoreID string, person objectids.UserID) ([]WaitingAgent, error)
}

// Handler serves the routes.
type Handler struct {
	Service *projectbackup.Service
	Sink    projectbackup.Sink
	Maker   ProjectMaker
	// Waiting lists the agents with memory that waits for approval; nil: none.
	Waiting MemoryWaiting
	// CanCreateProject answers whether the caller may create a project in the
	// console's administration mode.
	CanCreateProject func(r *http.Request) (bool, error)
	Logger           *slog.Logger
	// gate bounds the previews that read an archive at the same time.
	gate previewGate
}

// maxPreviews is how many previews one replica runs at once, and
// maxPreviewsPerPerson how many one person may have running. A preview opens
// the archive, which costs a copy to disk and a pass over its bytes.
const (
	maxPreviews          = 4
	maxPreviewsPerPerson = 1
)

type previewGate struct {
	mu     sync.Mutex
	total  int
	people map[string]int
}

// enter takes a slot, or answers false when the replica or the person is busy.
func (g *previewGate) enter(person string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.people == nil {
		g.people = map[string]int{}
	}
	if g.total >= maxPreviews || g.people[person] >= maxPreviewsPerPerson {
		return false
	}
	g.total++
	g.people[person]++
	return true
}

func (g *previewGate) leave(person string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total--
	if g.people[person]--; g.people[person] <= 0 {
		delete(g.people, person)
	}
}

func (h *Handler) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}

// Mount registers the routes with a gate per permission.
func (h *Handler) Mount(r chi.Router, gate func(permission string) func(http.Handler) http.Handler) {
	r.With(gate(PermissionCreate)).Get(OptionsPath, h.Options)
	r.With(gate(PermissionCreate)).Get(BackupsPath, h.ListBackups)
	r.With(gate(PermissionCreate)).Post(BackupsPath, h.CreateBackup)
	r.With(gate(PermissionCreate)).Get(BackupPath, h.GetBackup)
	r.With(gate(PermissionCreate)).Delete(BackupPath, h.DeleteBackup)
	r.With(gate(PermissionCreate)).Post(BackupCancelPath, h.CancelBackup)
	r.With(gate(PermissionDownload)).Get(BackupDownloadPath, h.Download)
	r.With(gate(PermissionRestore)).Post(BackupPreviewPath, h.PreviewBackup)
	r.With(gate(PermissionRestore)).Post(RestorePreviewsPath, h.PreviewUpload)
	r.With(gate(PermissionRestore)).Post(RestorePreviewAgainPath, h.PreviewUploadAgain)
	r.With(gate(PermissionRestore)).Delete(RestorePreviewPath, h.DeletePreview)
	r.With(gate(PermissionRestore)).Get(RestoredRunsPath, h.ListRestoredRuns)
	r.With(gate(PermissionRestore)).Get(RestoresPath, h.ListRestores)
	r.With(gate(PermissionRestore)).Post(RestoresPath, h.StartRestore)
	r.With(gate(PermissionRestore)).Get(RestorePath, h.GetRestore)
	r.With(gate(PermissionRestore)).Post(RestoreCancelPath, h.CancelRestore)
}

func (h *Handler) ready(w http.ResponseWriter, r *http.Request) bool {
	if h == nil || h.Service == nil || h.Service.Store == nil || h.Service.Blobs == nil {
		httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupStorageUnavailable, errors.New("backup is not composed")))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func notFound(w http.ResponseWriter, r *http.Request, logger *slog.Logger) {
	httperr.Write(w, r, logger, http.StatusNotFound, faults.New(faults.BackupNotFound, errors.New("not found")))
}

// who reads the project of the path and the person of the request. A malformed
// id is a 404, never a 500.
func (h *Handler) who(w http.ResponseWriter, r *http.Request) (project objectids.ProjectID, person objectids.UserID, user auth.User, ok bool) {
	project, ok = objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		notFound(w, r, h.logger())
		return
	}
	user, found := auth.UserFromContext(r.Context())
	if found {
		person, found = user.OwningUserID()
	}
	if !found || !person.Valid() {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in to use backup and restore"})
		ok = false
	}
	return
}

func idParam(r *http.Request, name string) (string, bool) {
	id, ok := objectids.Param[objectids.ObjectID](chi.URLParam(r, name))
	if !ok {
		return "", false
	}
	return id.String(), true
}

// Options answers GET backup_options.
func (h *Handler) Options(w http.ResponseWriter, r *http.Request) {
	project, person, _, ok := h.who(w, r)
	if !ok {
		return
	}
	var out generated.ProjectBackupOptions
	for _, category := range projectbackup.AllCategories {
		option := generated.BackupCategoryOption{
			Category: generated.BackupCategoryId(category), Available: true,
			SelectedByDefault: category.DefaultSelected(), RequiresPassphrase: category.NeedsPassphrase(),
		}
		recommend := category.RecommendPassphrase()
		option.RecommendPassphrase = &recommend
		if why := h.categoryReason(r.Context(), project, person, category, projectbackup.SecretsBackup); why != "" {
			option.Available = false
			reason := generated.BackupCategoryUnavailableReason(why)
			option.UnavailableReason = &reason
		}
		out.Categories = append(out.Categories, option)
	}
	out.Passphrase.MinLength = projectbackup.MinPassphraseRunes
	recoverable := true
	out.Passphrase.CannotBeRecovered = &recoverable
	out.Limits.KeepDays = int(projectbackup.KeepFor.Hours() / 24)
	out.Limits.MaxArchiveBytes = projectbackup.MaxArchiveBytes
	out.Limits.MaxKept = projectbackup.MaxKept
	objects, entries := projectbackup.MaxObjects, projectbackup.MaxEntries
	out.Limits.MaxObjects, out.Limits.MaxEntries = &objects, &entries
	writeJSON(w, http.StatusOK, out)
}

// categoryReason says why a person cannot choose a category now, as one of the
// wire reasons, or "" when it is available. Passwords and keys also need the
// platform setting and the person's right to manage the project's secrets; an
// unreadable setting reads as off.
func (h *Handler) categoryReason(ctx context.Context, project objectids.ProjectID, person objectids.UserID, category projectbackup.Category, use projectbackup.SecretsUse) string {
	if !h.Service.Builds(category) {
		return projectbackup.ReasonNotYetAvailable
	}
	if category == projectbackup.CategoryMembers {
		if may, err := h.Service.Members.May(ctx, project, person); err != nil || !may {
			return projectbackup.ReasonPermissionMissing
		}
		return ""
	}
	if category != projectbackup.CategorySecrets {
		return ""
	}
	allowed, err := h.Service.SecretsPolicy.AllowSecrets(ctx)
	if err != nil {
		return projectbackup.ReasonSettingUnreadable
	}
	if !allowed {
		return projectbackup.ReasonSettingOff
	}
	if may, err := h.Service.SecretsPolicy.MayManageSecrets(ctx, project, person, use); err != nil || !may {
		return projectbackup.ReasonPermissionMissing
	}
	return ""
}

const (
	maxAttempts   = 6
	attemptWindow = 10 * time.Minute
)

// allow counts one attempt of a person to open an encrypted archive. The count
// is in the database, so it holds across replicas. When the count cannot be
// read the attempt is refused: a guess is never let through for lack of a count.
func (h *Handler) allow(ctx context.Context, person string) bool {
	ok, err := h.Service.Store.Attempt(ctx, person, maxAttempts, attemptWindow)
	if err != nil {
		h.logger().Warn("project backup: the attempt count could not be read")
		return false
	}
	return ok
}

// refuseCategory answers a request that names a category that cannot be used.
func (h *Handler) refuseCategory(w http.ResponseWriter, r *http.Request, why string) {
	switch why {
	case projectbackup.ReasonSettingOff, projectbackup.ReasonSettingUnreadable:
		httperr.Write(w, r, h.logger(), http.StatusForbidden, faults.New(faults.BackupSecretsNotAllowed, errors.New("category not allowed by the platform")))
	case projectbackup.ReasonPermissionMissing:
		httperr.Write(w, r, h.logger(), http.StatusForbidden, faults.New(faults.BackupMembersNotAllowed, errors.New("category needs a right the person lacks")))
	default:
		httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupCategoryUnavailable, errors.New("category not available")))
	}
}

func (h *Handler) refuseForPassphrase(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, projectbackup.ErrPassphraseRequired):
		httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupPassphraseRequired, err))
	case errors.Is(err, projectbackup.ErrPassphraseWrong):
		httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupPassphraseWrong, err))
	case errors.Is(err, projectbackup.ErrPassphraseWeak):
		httperr.Write(w, r, h.logger(), http.StatusBadRequest, faults.New(faults.BackupPassphraseTooWeak, err))
	default:
		return false
	}
	return true
}

func (h *Handler) refuseForArchive(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case h.refuseForPassphrase(w, r, err):
	case errors.Is(err, projectbackup.ErrMembersNotAllowed):
		httperr.Write(w, r, h.logger(), http.StatusForbidden, faults.New(faults.BackupMembersNotAllowed, err))
	case errors.Is(err, projectbackup.ErrSecretsNotEncrypted):
		httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupSecretsNeedEncryption, err))
	case errors.Is(err, projectbackup.ErrUnsupportedVersion):
		httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupArchiveUnsupportedVersion, err))
	case errors.Is(err, projectbackup.ErrLimits):
		httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupArchiveLimitsExceeded, err))
	case errors.Is(err, projectbackup.ErrUnreadable):
		httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupArchiveUnreadable, err))
	default:
		httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupFailed, err))
	}
}

func readBody(w http.ResponseWriter, r *http.Request, into any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(into); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the request body is not valid"})
		return false
	}
	return true
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func uuidOf(s string) objectids.ObjectID {
	id, _ := objectids.Param[objectids.ObjectID](s)
	return id
}

func userOf(s string) objectids.UserID {
	id, _ := objectids.Param[objectids.UserID](s)
	return id
}

func intPtr(v int) *int { return &v }

// personNamePtr is the display name of the person who made a job, for a list. A
// person whose account is gone has none.
func (h *Handler) personNamePtr(ctx context.Context, person string) *string {
	if h.Service == nil || h.Service.Store == nil {
		return nil
	}
	if name := h.Service.Store.PersonName(ctx, person); name != "" {
		return &name
	}
	return nil
}
