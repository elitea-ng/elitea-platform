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
	"strconv"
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
	OptionsPath         = "/projects/{projectID}/backup_options"
	BackupsPath         = "/projects/{projectID}/backups"
	BackupPath          = "/projects/{projectID}/backups/{backupID}"
	BackupCancelPath    = "/projects/{projectID}/backups/{backupID}:cancel"
	BackupDownloadPath  = "/projects/{projectID}/backups/{backupID}/download"
	BackupPreviewPath   = "/projects/{projectID}/backups/{backupID}:preview"
	RestorePreviewsPath = "/projects/{projectID}/restore_previews"
	RestoresPath        = "/projects/{projectID}/restores"
	RestorePath         = "/projects/{projectID}/restores/{restoreID}"
	RestoreCancelPath   = "/projects/{projectID}/restores/{restoreID}:cancel"
)

// ProjectMaker makes the project of a restore into a new project, and removes
// it again when the job cannot be queued.
type ProjectMaker interface {
	Make(ctx context.Context, name, ownerEmail string, owner objectids.UserID) (objectids.ProjectID, error)
	Remove(ctx context.Context, project objectids.ProjectID) error
}

// Handler serves the routes.
type Handler struct {
	Service *projectbackup.Service
	Sink    projectbackup.Sink
	Maker   ProjectMaker
	// CanCreateProject answers whether the caller may create a project in the
	// console's administration mode.
	CanCreateProject func(r *http.Request) (bool, error)
	Logger           *slog.Logger

	limiter attemptLimiter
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
	if _, _, _, ok := h.who(w, r); !ok {
		return
	}
	var out generated.ProjectBackupOptions
	for _, category := range projectbackup.AllCategories {
		option := generated.BackupCategoryOption{
			Category: generated.BackupCategoryId(category), Available: true,
			SelectedByDefault: projectbackup.DefaultSelected(category), RequiresPassphrase: projectbackup.NeedsPassphrase(category),
		}
		recommend := projectbackup.RecommendPassphrase(category)
		option.RecommendPassphrase = &recommend
		if !buildable(category) {
			option.Available = false
			reason := generated.BackupCategoryUnavailableReason(projectbackup.ReasonNotYetAvailable)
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

// buildable lists the categories that this version makes.
func buildable(c projectbackup.Category) bool {
	return c == projectbackup.CategoryDefinitions || c == projectbackup.CategoryAgentMemory
}

type attemptLimiter struct {
	mu   sync.Mutex
	seen map[string][]time.Time
}

const (
	maxAttempts   = 6
	attemptWindow = 10 * time.Minute
)

// allow counts one attempt of a person to open an encrypted archive. The count
// is per replica and in memory; it slows a guess, and the key derivation is
// the other brake.
func (l *attemptLimiter) allow(person string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string][]time.Time{}
	}
	now := time.Now()
	kept := l.seen[person][:0]
	for _, at := range l.seen[person] {
		if now.Sub(at) < attemptWindow {
			kept = append(kept, at)
		}
	}
	if len(kept) >= maxAttempts {
		l.seen[person] = kept
		return false
	}
	l.seen[person] = append(kept, now)
	return true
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

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
