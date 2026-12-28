package projectbackups

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/generated"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

func categoriesOf(list []generated.BackupCategoryId) []string {
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = string(c)
	}
	return out
}

func errorReason(reason string) *string {
	if reason == "" {
		return nil
	}
	code := "backup." + trimPrefix(reason, "backup.")
	return &code
}

func trimPrefix(s, prefix string) string {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}

func (h *Handler) backupView(ctx context.Context, job projectbackup.Job, archive *projectbackup.Archive) generated.ProjectBackup {
	view := generated.ProjectBackup{
		Id: uuidOf(job.ID), State: backupState(job.State), CreatedBy: userOf(job.CreatedBy),
		CreatedAt: job.CreatedAt, FinishedAt: job.FinishedAt, Encrypted: job.Encrypted,
		ErrorReason: errorReason(job.ErrorReason), Categories: []generated.BackupCategorySummary{},
	}
	view.CreatedByName = h.personNamePtr(ctx, job.CreatedBy)
	cancel := job.CancelRequested
	view.CancelRequested = &cancel
	done, total := job.ProgressDone, job.ProgressTotal
	view.Progress = &struct {
		Done  *int `json:"done,omitempty"`
		Total *int `json:"total,omitempty"`
	}{Done: &done, Total: &total}
	schema := projectbackup.Schema
	view.Schema = &schema
	if archive == nil || archive.State != "ready" {
		// A job that succeeded has its file until the file is deleted or ends. A
		// person never reads "ready" next to a file that is not there.
		if view.State == generated.ProjectBackupStateReady {
			view.State = generated.ProjectBackupStateExpired
		}
		return view
	}
	view.ExpiresAt = &archive.ExpiresAt
	size, sha := archive.Size, archive.SHA256
	view.SizeBytes, view.Sha256 = &size, &sha
	var summary projectbackup.Summary
	if err := jsonUnmarshal(archive.Summary, &summary); err == nil {
		for _, record := range summary.Categories {
			item := generated.BackupCategorySummary{Category: generated.BackupCategoryId(record.Category), Included: record.Included, Count: record.Count}
			if record.LeftOutReason != "" {
				reason := generated.BackupCategorySummaryLeftOutReason(record.LeftOutReason)
				item.LeftOutReason = &reason
			}
			view.Categories = append(view.Categories, item)
		}
		excluded := make([]generated.BackupExcludedType, 0, len(summary.Excluded))
		for _, record := range summary.Excluded {
			excluded = append(excluded, excludedView(record))
		}
		view.Excluded = &excluded
		if len(summary.Notes) > 0 {
			notes := make([]generated.BackupNote, 0, len(summary.Notes))
			for _, record := range summary.Notes {
				notes = append(notes, generated.BackupNote{Type: generated.BackupNoteType(record.Type), Count: record.Count})
			}
			view.Notes = &notes
		}
		withheld := withheldView(summary.Withheld)
		view.WithheldText = &withheld
		reconnect := reconnectView(summary.Reconnect)
		view.Reconnect = &reconnect
		if summary.Platform != "" {
			platform := summary.Platform
			view.PlatformVersion = &platform
		}
	}
	// A ready backup always says what it was asked to hold, also when its
	// summary cannot be read.
	if len(view.Categories) == 0 {
		for _, category := range job.Categories {
			view.Categories = append(view.Categories, generated.BackupCategorySummary{Category: generated.BackupCategoryId(category), Included: true})
		}
	}
	return view
}

// CreateBackup queues a backup.
func (h *Handler) CreateBackup(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, _, ok := h.who(w, r)
	if !ok {
		return
	}
	var body generated.CreateProjectBackupRequest
	if !readBody(w, r, &body) {
		return
	}
	categories, err := projectbackup.ParseCategories(categoriesOf(body.Categories))
	if err != nil {
		httperr.Write(w, r, h.logger(), http.StatusBadRequest, faults.New(faults.BackupCategoryUnavailable, err))
		return
	}
	for _, category := range categories {
		if why := h.categoryReason(r.Context(), project, person, category, projectbackup.SecretsBackup); why != "" {
			h.refuseCategory(w, r, why)
			return
		}
	}
	passphrase := derefString(body.Passphrase)
	body.Passphrase = nil
	for _, category := range categories {
		if category.NeedsPassphrase() && passphrase == "" {
			h.refuseForPassphrase(w, r, projectbackup.ErrPassphraseRequired)
			return
		}
	}
	jobID := uuid.NewString()
	in := projectbackup.NewJob{
		ID: jobID, Project: project.String(), Kind: projectbackup.KindBackup, CreatedBy: person.String(), Categories: categories,
	}
	if passphrase != "" {
		if err := projectbackup.CheckPassphrase(passphrase); err != nil {
			h.refuseForPassphrase(w, r, err)
			return
		}
		if h.Service.Sealer == nil {
			httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupStorageUnavailable, errors.New("no sealer")))
			return
		}
		key, err := projectbackup.NewKey(passphrase, projectbackup.DefaultKDF)
		if err != nil {
			httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupFailed, errors.New("key")))
			return
		}
		plain := key.Marshal()
		in.SealedKey = h.Service.Sealer.Seal(plain, projectbackup.SealAAD(jobID))
		clear(plain)
		key.Destroy()
		in.Encrypted = true
	}
	job, err := h.Service.Store.CreateJob(r.Context(), in)
	switch {
	case errors.Is(err, projectbackup.ErrInProgress):
		httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupInProgress, err))
		return
	case err != nil:
		httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupFailed, errors.New("queue")))
		return
	}
	_ = h.Service.Audit.Event(r.Context(), job.Project, job.CreatedBy, "project.backup.requested",
		map[string]any{"job": job.ID, "categories": len(categories), "encrypted": job.Encrypted})
	writeJSON(w, http.StatusAccepted, h.backupView(r.Context(), job, nil))
}

// ListBackups answers the backups of the project, newest first.
func (h *Handler) ListBackups(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, _, _, ok := h.who(w, r)
	if !ok {
		return
	}
	jobs, err := h.Service.Store.Jobs(r.Context(), project.String(), projectbackup.KindBackup, projectbackup.MaxKept*2)
	if err != nil {
		httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupFailed, errors.New("list")))
		return
	}
	out := generated.ProjectBackupList{Items: []generated.ProjectBackup{}}
	for _, job := range jobs {
		out.Items = append(out.Items, h.backupView(r.Context(), job, h.archiveOf(r, project.String(), job)))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) archiveOf(r *http.Request, project string, job projectbackup.Job) *projectbackup.Archive {
	if job.ArchiveID == nil {
		return nil
	}
	archive, err := h.Service.Store.Archive(r.Context(), project, *job.ArchiveID)
	if err != nil {
		return nil
	}
	return &archive
}

// GetBackup answers one backup.
func (h *Handler) GetBackup(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, _, _, ok := h.who(w, r)
	id, idOK := idParam(r, "backup_id")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	job, err := h.Service.Store.Job(r.Context(), project.String(), id)
	if err != nil || job.Kind != projectbackup.KindBackup {
		notFound(w, r, h.logger())
		return
	}
	writeJSON(w, http.StatusOK, h.backupView(r.Context(), job, h.archiveOf(r, project.String(), job)))
}

// CancelBackup asks a running backup to stop.
func (h *Handler) CancelBackup(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, _, _, ok := h.who(w, r)
	id, idOK := idParam(r, "backup_id")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	if existing, err := h.Service.Store.Job(r.Context(), project.String(), id); err != nil || existing.Kind != projectbackup.KindBackup {
		notFound(w, r, h.logger())
		return
	}
	job, err := h.Service.Store.RequestCancel(r.Context(), project.String(), id)
	if err != nil {
		notFound(w, r, h.logger())
		return
	}
	writeJSON(w, http.StatusAccepted, h.backupView(r.Context(), job, h.archiveOf(r, project.String(), job)))
}

// DeleteBackup removes a finished backup and its bytes.
func (h *Handler) DeleteBackup(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, _, ok := h.who(w, r)
	id, idOK := idParam(r, "backup_id")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	job, err := h.Service.Store.Job(r.Context(), project.String(), id)
	if err != nil || job.Kind != projectbackup.KindBackup {
		notFound(w, r, h.logger())
		return
	}
	if job.State == projectbackup.StateQueued || job.State == projectbackup.StateRunning {
		httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupRunning, errors.New("running")))
		return
	}
	if job.ArchiveID != nil {
		// A restore that reads this archive keeps it, as the delete of a preview
		// does.
		if inUse, err := h.Service.Store.ArchiveInUse(r.Context(), *job.ArchiveID); err != nil || inUse {
			httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupRunning, errors.New("in use")))
			return
		}
		key, err := h.Service.Store.DeleteArchive(r.Context(), project.String(), *job.ArchiveID)
		if err == nil && key != "" {
			_ = h.Service.Blobs.Delete(r.Context(), project.String(), key)
		}
	}
	_ = h.Service.Audit.Event(r.Context(), project.String(), person.String(), "project.backup.deleted", map[string]any{"job": job.ID})
	w.WriteHeader(http.StatusNoContent)
}

// Download streams the archive. The audit event is written first: when it
// cannot be written, no byte is sent.
func (h *Handler) Download(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, _, ok := h.who(w, r)
	id, idOK := idParam(r, "backup_id")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	job, err := h.Service.Store.Job(r.Context(), project.String(), id)
	if err != nil || job.Kind != projectbackup.KindBackup {
		notFound(w, r, h.logger())
		return
	}
	archive := h.archiveOf(r, project.String(), job)
	if archive == nil || archive.State != "ready" || archive.ObjectKey == "" {
		httperr.Write(w, r, h.logger(), http.StatusNotFound, faults.New(faults.BackupNotReady, errors.New("not ready")))
		return
	}
	// A file that holds passwords and keys is handed out only while the platform
	// allows them and the person holds the rights to read the secrets and the
	// saved credentials of the project: both are read again now.
	if slices.Contains(archive.Categories, string(projectbackup.CategorySecrets)) {
		if why := h.categoryReason(r.Context(), project, person, projectbackup.CategorySecrets, projectbackup.SecretsBackup); why != "" {
			h.refuseCategory(w, r, why)
			return
		}
	}
	if h.Service.Audit == nil {
		httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupAuditUnavailable, errors.New("no audit")))
		return
	}
	if err := h.Service.Audit.Event(r.Context(), project.String(), person.String(), "project.backup.downloaded",
		map[string]any{"job": job.ID, "archive": archive.ID, "encrypted": archive.Encrypted,
			"holds_secrets": slices.Contains(archive.Categories, string(projectbackup.CategorySecrets))}); err != nil {
		httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupAuditUnavailable, errors.New("audit")))
		return
	}
	body, err := h.Service.Blobs.Get(r.Context(), project.String(), archive.ObjectKey)
	if err != nil {
		httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupStorageUnavailable, errors.New("read")))
		return
	}
	defer func() { _ = body.Close() }()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", contentDisposition(h.Service.Store.ProjectName(r.Context(), project.String()), archive.CreatedAt))
	w.Header().Set("Content-Length", strconv.FormatInt(archive.Size, 10))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, body)
}

func backupState(state string) generated.ProjectBackupState {
	if state == projectbackup.StateSucceeded {
		return generated.ProjectBackupStateReady
	}
	return generated.ProjectBackupState(state)
}

// DeletePreview drops an uploaded archive that a person no longer needs. A kept
// backup is deleted with DeleteBackup, and an archive that a running job reads
// is not dropped.
func (h *Handler) DeletePreview(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, _, ok := h.who(w, r)
	id, idOK := idParam(r, "previewID")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	archive, err := h.Service.Store.Archive(r.Context(), project.String(), id)
	if err != nil || archive.Origin != "upload" || archive.State == "deleted" {
		notFound(w, r, h.logger())
		return
	}
	if inUse, err := h.Service.Store.ArchiveInUse(r.Context(), id); err != nil || inUse {
		httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupRunning, errors.New("in use")))
		return
	}
	key, err := h.Service.Store.DeleteArchive(r.Context(), project.String(), id)
	if err != nil {
		notFound(w, r, h.logger())
		return
	}
	if key != "" {
		_ = h.Service.Blobs.Delete(r.Context(), project.String(), key)
	}
	_ = h.Service.Audit.Event(r.Context(), project.String(), person.String(), "project.restore_preview.deleted", map[string]any{"preview": id})
	w.WriteHeader(http.StatusNoContent)
}

// DownloadExtension is the extension of every backup file, encrypted or not.
const DownloadExtension = ".elitea-backup"

// safeFileName keeps the letters and digits of any script and a few marks, and
// turns spaces into dashes. Quotes, slashes, backslashes, semicolons, control
// characters and the like never reach a header or a path. It answers at most 60
// characters, or "project" when nothing is left.
func safeFileName(name string, asciiOnly bool) string {
	var out []rune
	for _, r := range name {
		switch {
		case asciiOnly && r > unicode.MaxASCII:
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.':
			out = append(out, r)
		case r == ' ':
			out = append(out, '-')
		}
	}
	text := strings.Trim(string(out), "-._")
	if runes := []rune(text); len(runes) > 60 {
		text = strings.Trim(string(runes[:60]), "-._")
	}
	if text == "" {
		return "project"
	}
	return text
}

// contentDisposition names a download "<project>-<date>.elitea-backup": a plain
// ASCII name for old clients and the full name in `filename*`.
func contentDisposition(project string, at time.Time) string {
	day := at.UTC().Format("2006-01-02")
	ascii := safeFileName(project, true) + "-" + day + DownloadExtension
	full := safeFileName(project, false) + "-" + day + DownloadExtension
	return `attachment; filename="` + ascii + `"; filename*=UTF-8''` + strings.ReplaceAll(url.QueryEscape(full), "+", "%20")
}

// excludedView is one line of what a backup leaves out, with its reason.
func excludedView(record projectbackup.CountRecord) generated.BackupExcludedType {
	out := generated.BackupExcludedType{Type: record.Type, Count: record.Count}
	code := record.Code
	if code == "" {
		code = "left_out_" + strings.ReplaceAll(record.Type, ".", "_")
	}
	out.Code = &code
	if record.Reason != "" {
		reason := record.Reason
		out.Reason = &reason
	}
	return out
}
