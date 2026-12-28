package projectbackups

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/generated"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

func jsonUnmarshal(data []byte, into any) error { return json.Unmarshal(data, into) }

func withheldView(list []projectbackup.WithheldField) []generated.BackupWithheldField {
	out := make([]generated.BackupWithheldField, 0, len(list))
	for _, item := range list {
		out = append(out, generated.BackupWithheldField{ObjectType: item.ObjectType, ObjectName: item.ObjectName, Field: item.Field})
	}
	return out
}

func reconnectView(in projectbackup.Reconnect) generated.ReconnectList {
	var out generated.ReconnectList
	if len(in.Configurations) > 0 {
		list := make([]struct {
			Title string `json:"title"`
			Type  string `json:"type"`
		}, 0, len(in.Configurations))
		for _, item := range in.Configurations {
			list = append(list, struct {
				Title string `json:"title"`
				Type  string `json:"type"`
			}{item.Title, item.Type})
		}
		out.Configurations = &list
	}
	if len(in.ToolkitFields) > 0 {
		list := make([]struct {
			Field   string `json:"field"`
			Toolkit string `json:"toolkit"`
		}, 0, len(in.ToolkitFields))
		for _, item := range in.ToolkitFields {
			list = append(list, struct {
				Field   string `json:"field"`
				Toolkit string `json:"toolkit"`
			}{item.Field, item.Toolkit})
		}
		out.ToolkitFields = &list
	}
	if len(in.SecretNames) > 0 {
		names := in.SecretNames
		out.SecretNames = &names
	}
	if len(in.SecretsKept) > 0 {
		names := in.SecretsKept
		out.SecretsKept = &names
	}
	if len(in.HostsMissing) > 0 {
		names := in.HostsMissing
		out.HostsMissing = &names
	}
	if len(in.SecretHosts) > 0 {
		lines := make([]struct {
			Hosts []string `json:"hosts"`
			Name  string   `json:"name"`
		}, 0, len(in.SecretHosts))
		for _, line := range in.SecretHosts {
			lines = append(lines, struct {
				Hosts []string `json:"hosts"`
				Name  string   `json:"name"`
			}{line.Hosts, line.Name})
		}
		out.SecretHosts = &lines
	}
	if len(in.EnterAgain) > 0 {
		names := in.EnterAgain
		out.EnterAgain = &names
	}
	if len(in.ModelsMissing) > 0 {
		names := in.ModelsMissing
		out.ModelsMissing = &names
	}
	if len(in.NeedsIndexing) > 0 {
		names := in.NeedsIndexing
		out.NeedsIndexing = &names
	}
	if len(in.MembersNotFound) > 0 {
		names := in.MembersNotFound
		out.MembersNotFound = &names
	}
	switched := struct {
		Heartbeats *int `json:"heartbeats,omitempty"`
		Schedules  *int `json:"schedules,omitempty"`
		Triggers   *int `json:"triggers,omitempty"`
		Webhooks   *int `json:"webhooks,omitempty"`
	}{intPtr(in.SwitchedOff.Heartbeats), intPtr(in.SwitchedOff.Schedules), intPtr(in.SwitchedOff.Triggers), intPtr(in.SwitchedOff.Webhooks)}
	out.SwitchedOff = &switched
	if in.PendingMemory > 0 {
		pending := in.PendingMemory
		out.PendingMemory = &pending
	}
	if in.DisabledMemory > 0 {
		disabled := in.DisabledMemory
		out.DisabledMemory = &disabled
	}
	return out
}

// cannotRestoreView lists what a restore cannot bring back, with the reason.
func cannotRestoreView(in []projectbackup.CannotRestore) *[]struct {
	Count  int                                              `json:"count"`
	Reason generated.RestoreCategoryPlanCannotRestoreReason `json:"reason"`
} {
	if len(in) == 0 {
		return nil
	}
	out := make([]struct {
		Count  int                                              `json:"count"`
		Reason generated.RestoreCategoryPlanCannotRestoreReason `json:"reason"`
	}, 0, len(in))
	for _, item := range in {
		out = append(out, struct {
			Count  int                                              `json:"count"`
			Reason generated.RestoreCategoryPlanCannotRestoreReason `json:"reason"`
		}{item.Count, generated.RestoreCategoryPlanCannotRestoreReason(item.Reason)})
	}
	return &out
}

// previewView turns a plan and a manifest into the answer of a preview.
func (h *Handler) previewView(ctx context.Context, project objectids.ProjectID, person objectids.UserID, archive projectbackup.Archive, manifest projectbackup.Manifest, plan projectbackup.Plan, newAllowed bool) generated.RestorePreview {
	var out generated.RestorePreview
	out.Id = uuidOf(archive.ID)
	out.ExpiresAt = archive.ExpiresAt
	out.Source.Schema = manifest.Schema
	out.Source.Encrypted = archive.Encrypted
	created, platform := manifest.CreatedAt, manifest.PlatformVersion
	out.Source.CreatedAt, out.Source.PlatformVersion = &created, &platform
	// A note of the file is shown only for a type that this server knows: the
	// file may have been edited by hand.
	for _, note := range manifest.Notes {
		if note.Type == string(generated.ChatAttachmentsNotScanned) && note.Count > 0 {
			notes := append([]generated.BackupNote{}, derefNotes(out.Notes)...)
			notes = append(notes, generated.BackupNote{Type: generated.BackupNoteType(note.Type), Count: note.Count})
			out.Notes = &notes
		}
	}
	for _, category := range projectbackup.AllCategories {
		inArchive := manifest.Included(category)
		item := generated.RestoreCategoryPlan{
			Category: generated.BackupCategoryId(category), InArchive: inArchive, Count: manifest.Count(category),
			Selectable: inArchive && h.categoryReason(ctx, project, person, category, projectbackup.SecretsRestore) == "", SelectedByDefault: inArchive && category.DefaultSelected(),
		}
		restorable := item.Count
		if category == projectbackup.CategoryChats && plan.Chats != nil {
			restorable = plan.Chats.Chats
			item.CannotRestore = cannotRestoreView(plan.Chats.Cannot)
		}
		item.RestorableCount = &restorable
		if !inArchive {
			reason := generated.BackupCategoryUnavailableReason(projectbackup.ReasonNotInArchive)
			item.UnavailableReason = &reason
		} else if why := h.categoryReason(ctx, project, person, category, projectbackup.SecretsRestore); why != "" {
			reason := generated.BackupCategoryUnavailableReason(why)
			item.UnavailableReason = &reason
		}
		out.Categories = append(out.Categories, item)
	}
	for _, skipped := range plan.Skipped {
		for index := range out.Categories {
			if string(out.Categories[index].Category) != string(skipped.Category) {
				continue
			}
			list := []struct {
				Count  int                                              `json:"count"`
				Reason generated.RestoreCategoryPlanCannotRestoreReason `json:"reason"`
			}{}
			if out.Categories[index].CannotRestore != nil {
				list = *out.Categories[index].CannotRestore
			}
			list = append(list, struct {
				Count  int                                              `json:"count"`
				Reason generated.RestoreCategoryPlanCannotRestoreReason `json:"reason"`
			}{skipped.Count, generated.RestoreCategoryPlanCannotRestoreReason(skipped.Reason)})
			out.Categories[index].CannotRestore = &list
			if out.Categories[index].RestorableCount != nil {
				left := *out.Categories[index].RestorableCount - skipped.Count
				if left < 0 {
					left = 0
				}
				out.Categories[index].RestorableCount = &left
			}
		}
	}
	if len(plan.People) > 0 {
		for index := range out.Categories {
			if out.Categories[index].Category != generated.BackupCategoryId(projectbackup.CategoryMembers) {
				continue
			}
			people := make([]struct {
				Action generated.RestoreCategoryPlanPeopleAction `json:"action"`
				Email  string                                    `json:"email"`
				Roles  []string                                  `json:"roles"`
			}, 0, len(plan.People))
			for _, person := range plan.People {
				roles := person.Roles
				if roles == nil {
					roles = []string{}
				}
				people = append(people, struct {
					Action generated.RestoreCategoryPlanPeopleAction `json:"action"`
					Email  string                                    `json:"email"`
					Roles  []string                                  `json:"roles"`
				}{generated.RestoreCategoryPlanPeopleAction(person.Action), person.Email, roles})
			}
			out.Categories[index].People = &people
		}
	}
	for _, object := range plan.Objects {
		skip := object.Skip
		out.Objects = append(out.Objects, generated.RestoreObjectCount{Type: generated.RestoreObjectCountType(object.Type), Create: object.Create, Rename: object.Rename, Skip: &skip})
	}
	if out.Objects == nil {
		out.Objects = []generated.RestoreObjectCount{}
	}
	clashes := make([]generated.RestoreClash, 0, len(plan.Clashes))
	for _, clash := range plan.Clashes {
		clashes = append(clashes, generated.RestoreClash{Type: clash.Type, Name: clash.Name, NewName: clash.NewName})
	}
	out.Clashes = &clashes
	out.Reconnect = reconnectView(plan.Reconnect)
	// What the backup left out is listed, whatever the file says it holds. The
	// text is a text of the file, so it is cut short and shown as text.
	leftOut := make([]generated.BackupExcludedType, 0, len(manifest.Excluded))
	for _, record := range manifest.Excluded {
		if len(record.Reason) > 300 {
			record.Reason = record.Reason[:300]
		}
		leftOut = append(leftOut, excludedView(record))
	}
	out.LeftOut = &leftOut
	withheld := withheldView(manifest.Withheld)
	out.WithheldText = &withheld
	if len(plan.Warnings) > 0 {
		warnings := make([]generated.RestorePreviewWarnings, 0, len(plan.Warnings))
		for _, code := range plan.Warnings {
			warnings = append(warnings, generated.RestorePreviewWarnings(code))
		}
		out.Warnings = &warnings
	}
	out.Targets.NewProjectAllowed = newAllowed
	out.Targets.ThisProjectAllowed = true
	additive := true
	out.Targets.ThisProjectAdditiveOnly = &additive
	return out
}

// previewOf previews an archive. It answers whether an uploaded archive is to
// be dropped: it is not when the refusal is about the passphrase or the load
// (the person tries again on the same upload, within its day), and it is for
// any other refusal. The header names the upload so that the screen can try
// again with `previewProjectRestoreUpload`.
func (h *Handler) previewOf(w http.ResponseWriter, r *http.Request, project objectids.ProjectID, person objectids.UserID, archive projectbackup.Archive, passphrase string) (dropUpload bool) {
	ctx := r.Context()
	if archive.Origin == "upload" {
		w.Header().Set("Elitea-Preview-Id", archive.ID)
	}
	// A preview copies the archive to disk and reads all of it, so a replica
	// runs a few at a time, and one person one at a time.
	if !h.gate.enter(person.String()) {
		httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupBusy, errors.New("busy")))
		return false
	}
	defer h.gate.leave(person.String())
	var key *projectbackup.Key
	if archive.Encrypted {
		if !h.allow(ctx, person.String()) {
			httperr.Write(w, r, h.logger(), http.StatusTooManyRequests, faults.New(faults.BackupTooManyAttempts, errors.New("too many attempts")))
			return false
		}
		derived, err := h.Service.KeyFor(ctx, project.String(), archive, passphrase)
		if err != nil {
			h.refuseForArchive(w, r, err)
			return !passphraseProblem(err)
		}
		key = derived
		if key != nil {
			defer key.Destroy()
		}
	}
	opened, err := h.Service.OpenArchive(ctx, project.String(), archive, key)
	if err != nil {
		h.refuseForArchive(w, r, err)
		return !passphraseProblem(err)
	}
	defer opened.Close()
	plan, err := h.Service.Preview(ctx, h.Sink, opened, project, person)
	if err != nil {
		if errors.Is(err, projectbackup.ErrUnreadable) || errors.Is(err, projectbackup.ErrLimits) || errors.Is(err, projectbackup.ErrUnsupportedVersion) || errors.Is(err, projectbackup.ErrSecretsNotEncrypted) {
			h.refuseForArchive(w, r, err)
			return true
		}
		httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupArchiveUnreadable, errors.New("the import rules refused the archive")))
		return true
	}
	newAllowed := false
	if h.CanCreateProject != nil {
		newAllowed, _ = h.CanCreateProject(r)
	}
	writeJSON(w, http.StatusOK, h.previewView(r.Context(), project, person, archive, opened.Manifest, plan, newAllowed))
	return false
}

// passphraseProblem says whether a refusal is about the passphrase (wrong or
// missing) and so leaves an upload for another try.
func passphraseProblem(err error) bool {
	return errors.Is(err, projectbackup.ErrPassphraseWrong) || errors.Is(err, projectbackup.ErrPassphraseRequired)
}

// PreviewBackup previews a restore of a backup that the server keeps.
func (h *Handler) PreviewBackup(w http.ResponseWriter, r *http.Request) {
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
	var body generated.RestorePreviewFromBackupRequest
	if !readBody(w, r, &body) {
		return
	}
	passphrase := derefString(body.Passphrase)
	body.Passphrase = nil
	job, err := h.Service.Store.Job(r.Context(), project.String(), id)
	if err != nil || job.Kind != projectbackup.KindBackup {
		notFound(w, r, h.logger())
		return
	}
	archive := h.archiveOf(r, project.String(), job)
	if archive == nil || archive.State != "ready" {
		httperr.Write(w, r, h.logger(), http.StatusNotFound, faults.New(faults.BackupNotReady, errors.New("not ready")))
		return
	}
	_ = h.previewOf(w, r, project, person, *archive, passphrase)
}

// PreviewUpload takes an archive that a person uploads and previews it. The
// passphrase part comes before the file part, so the file is never held to wait
// for it.
func (h *Handler) PreviewUpload(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, _, ok := h.who(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, projectbackup.MaxArchiveBytes+(1<<20))
	reader, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send the archive as a multipart form"})
		return
	}
	passphrase := ""
	for {
		part, err := reader.NextPart()
		if err != nil {
			httperr.Write(w, r, h.logger(), http.StatusUnprocessableEntity, faults.New(faults.BackupArchiveUnreadable, errors.New("no file")))
			return
		}
		if part.FormName() == "passphrase" {
			data, _ := io.ReadAll(io.LimitReader(part, 1024))
			passphrase = string(data)
			continue
		}
		if part.FormName() != "file" {
			continue
		}
		archive, err := h.Service.Store.CreateArchive(r.Context(), project.String(), "upload", person.String(), false, nil)
		if errors.Is(err, projectbackup.ErrLimitReached) {
			httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupLimitReached, err))
			return
		}
		if err != nil {
			httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupFailed, errors.New("archive row")))
			return
		}
		key := "uploads/" + archive.ID
		hash := sha256.New()
		counter := &countingReader{r: io.TeeReader(io.LimitReader(part, projectbackup.MaxArchiveBytes+1), hash)}
		if err := h.Service.Blobs.Put(r.Context(), project.String(), key, counter, -1); err != nil {
			h.dropArchive(project.String(), archive.ID, key)
			httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupStorageUnavailable, errors.New("store")))
			return
		}
		if counter.n > projectbackup.MaxArchiveBytes || counter.n == 0 {
			h.dropArchive(project.String(), archive.ID, key)
			h.refuseForArchive(w, r, projectbackup.ErrLimits)
			return
		}
		head := make([]byte, 8)
		if body, err := h.Service.Blobs.Get(r.Context(), project.String(), key); err == nil {
			n, _ := io.ReadFull(body, head)
			_ = body.Close()
			head = head[:n]
		}
		sha := hex.EncodeToString(hash.Sum(nil))
		if err := h.Service.Store.ReadyUploaded(r.Context(), archive.ID, key, counter.n, sha, projectbackup.IsSealed(head)); err != nil {
			h.dropArchive(project.String(), archive.ID, key)
			httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupFailed, errors.New("archive row")))
			return
		}
		ready, err := h.Service.Store.Archive(r.Context(), project.String(), archive.ID)
		if err != nil {
			h.dropArchive(project.String(), archive.ID, key)
			notFound(w, r, h.logger())
			return
		}
		h.previewOfUpload(w, r, project, person, ready, passphrase)
		return
	}
}

func (h *Handler) previewOfUpload(w http.ResponseWriter, r *http.Request, project objectids.ProjectID, person objectids.UserID, archive projectbackup.Archive, passphrase string) {
	if h.previewOf(w, r, project, person, archive, passphrase) {
		h.dropArchive(project.String(), archive.ID, archive.ObjectKey)
	}
}

// PreviewUploadAgain previews an upload that is still kept, with the passphrase
// of a new try. The count of tries per person stays: it is the same limit.
func (h *Handler) PreviewUploadAgain(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, _, ok := h.who(w, r)
	id, idOK := idParam(r, "preview_id")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	var body generated.RestorePreviewFromBackupRequest
	if !readBody(w, r, &body) {
		return
	}
	passphrase := derefString(body.Passphrase)
	body.Passphrase = nil
	archive, err := h.Service.Store.Archive(r.Context(), project.String(), id)
	if err != nil || archive.Origin != "upload" || archive.State != "ready" || archive.CreatedBy != person.String() || archive.ExpiresAt.Before(time.Now()) {
		notFound(w, r, h.logger())
		return
	}
	if h.previewOf(w, r, project, person, archive, passphrase) {
		h.dropArchive(project.String(), archive.ID, archive.ObjectKey)
	}
}

func (h *Handler) dropArchive(project, id, key string) {
	ctx := context.Background()
	_, _ = h.Service.Store.DeleteArchive(ctx, project, id)
	if key != "" {
		_ = h.Service.Blobs.Delete(ctx, project, key)
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// restoreSourceView says where the archive of a restore came from.
func restoreSourceView(job projectbackup.Job, sources map[string]projectbackup.RestoreSource) *generated.RestoreSource {
	if job.ArchiveID == nil {
		return nil
	}
	known, ok := sources[*job.ArchiveID]
	if !ok {
		return nil
	}
	out := generated.RestoreSource{Kind: generated.Upload, CreatedAt: known.CreatedAt}
	if known.Origin == "backup" {
		out.Kind = generated.Backup
		if known.BackupID != "" {
			if id, err := uuid.Parse(known.BackupID); err == nil {
				out.BackupId = &id
			}
		}
	}
	var report struct {
		SourceProject   string     `json:"source_project"`
		SourceCreatedAt *time.Time `json:"source_created_at"`
	}
	if len(job.Report) > 0 && json.Unmarshal(job.Report, &report) == nil {
		if id, ok := objectids.Param[objectids.ProjectID](report.SourceProject); ok {
			out.SourceProjectId = &id
		}
		out.ArchiveCreatedAt = report.SourceCreatedAt
	}
	return &out
}

func (h *Handler) restoreView(ctx context.Context, job projectbackup.Job) generated.ProjectRestore {
	view := generated.ProjectRestore{
		Id: uuidOf(job.ID), State: generated.ProjectRestoreState(job.State), CreatedBy: userOf(job.CreatedBy),
		CreatedAt: job.CreatedAt, FinishedAt: job.FinishedAt, ErrorReason: errorReason(job.ErrorReason),
		Categories: []generated.BackupCategoryId{},
	}
	for _, name := range job.Categories {
		view.Categories = append(view.Categories, generated.BackupCategoryId(name))
	}
	view.Target.Mode = generated.RestoreTargetMode(job.TargetMode)
	if job.TargetName != "" {
		name := job.TargetName
		view.Target.Name = &name
	}
	if job.TargetProject != nil {
		if id, ok := objectids.Param[objectids.ProjectID](*job.TargetProject); ok {
			view.Target.ProjectId = &id
		}
	}
	view.CreatedByName = h.personNamePtr(ctx, job.CreatedBy)
	cancel := job.CancelRequested
	view.CancelRequested = &cancel
	done, total := job.ProgressDone, job.ProgressTotal
	view.Progress = &struct {
		Done  *int `json:"done,omitempty"`
		Total *int `json:"total,omitempty"`
	}{Done: &done, Total: &total}
	var report struct {
		Objects   []projectbackup.ObjectPlan `json:"objects"`
		Skipped   []projectbackup.Skipped    `json:"skipped"`
		Reconnect *projectbackup.Reconnect   `json:"reconnect"`
		Failed    []projectbackup.FailedPart `json:"failed_parts"`
		NotChosen []projectbackup.NotChosen  `json:"not_chosen"`
		// CleanupFailed is set when a restore that did not finish could not remove
		// the credentials it had written.
		CleanupFailed bool `json:"credentials_cleanup_failed"`
	}
	if len(job.Report) > 0 && json.Unmarshal(job.Report, &report) == nil {
		if len(report.Failed) > 0 {
			failed := make([]struct {
				Part   generated.ProjectRestoreFailedPartsPart   `json:"part"`
				Reason generated.ProjectRestoreFailedPartsReason `json:"reason"`
			}, 0, len(report.Failed))
			for _, f := range report.Failed {
				failed = append(failed, struct {
					Part   generated.ProjectRestoreFailedPartsPart   `json:"part"`
					Reason generated.ProjectRestoreFailedPartsReason `json:"reason"`
				}{generated.ProjectRestoreFailedPartsPart(f.Part), generated.ProjectRestoreFailedPartsReason(f.Reason)})
			}
			view.FailedParts = &failed
		}
		objects := make([]generated.RestoreObjectCount, 0, len(report.Objects))
		for _, o := range report.Objects {
			skip := o.Skip
			objects = append(objects, generated.RestoreObjectCount{Type: generated.RestoreObjectCountType(o.Type), Create: o.Create, Rename: o.Rename, Skip: &skip})
		}
		view.Objects = &objects
		if report.CleanupFailed {
			failed := true
			view.CredentialsCleanupFailed = &failed
		}
		if len(report.NotChosen) > 0 {
			left := make([]struct {
				Category generated.BackupCategoryId `json:"category"`
				Count    int                        `json:"count"`
			}, 0, len(report.NotChosen))
			for _, n := range report.NotChosen {
				left = append(left, struct {
					Category generated.BackupCategoryId `json:"category"`
					Count    int                        `json:"count"`
				}{generated.BackupCategoryId(n.Category), n.Count})
			}
			view.NotChosen = &left
		}
		if report.Reconnect != nil {
			reconnect := reconnectView(*report.Reconnect)
			view.Reconnect = &reconnect
		}
		skipped := make([]struct {
			Category generated.BackupCategoryId `json:"category"`
			Count    int                        `json:"count"`
			Reason   string                     `json:"reason"`
		}, 0, len(report.Skipped))
		for _, s := range report.Skipped {
			skipped = append(skipped, struct {
				Category generated.BackupCategoryId `json:"category"`
				Count    int                        `json:"count"`
				Reason   string                     `json:"reason"`
			}{generated.BackupCategoryId(s.Category), s.Count, s.Reason})
		}
		view.Skipped = &skipped
	}
	return view
}

// ListRestores answers the restores of the project.
func (h *Handler) ListRestores(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, _, _, ok := h.who(w, r)
	if !ok {
		return
	}
	jobs, err := h.Service.Store.Jobs(r.Context(), project.String(), projectbackup.KindRestore, 50)
	if err != nil {
		httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupRestoreFailed, errors.New("list")))
		return
	}
	out := generated.ProjectRestoreList{Items: []generated.ProjectRestore{}}
	var archiveIDs []string
	for _, job := range jobs {
		if job.ArchiveID != nil {
			archiveIDs = append(archiveIDs, *job.ArchiveID)
		}
	}
	sources, err := h.Service.Store.RestoreSources(r.Context(), project.String(), archiveIDs)
	if err != nil {
		httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupRestoreFailed, errors.New("list")))
		return
	}
	for _, job := range jobs {
		view := h.restoreView(r.Context(), job)
		view.Source = restoreSourceView(job, sources)
		out.Items = append(out.Items, view)
	}
	writeJSON(w, http.StatusOK, out)
}

// ListRestoredRuns answers the run history that restores brought into the
// project. It is history only.
func (h *Handler) ListRestoredRuns(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, _, _, ok := h.who(w, r)
	if !ok {
		return
	}
	out := generated.RestoredRunList{Items: []generated.RestoredRun{}}
	lister, can := h.Service.History.(projectbackup.HistoryLister)
	if !can {
		writeJSON(w, http.StatusOK, out)
		return
	}
	runs, err := lister.RestoredHistory(r.Context(), project, 100)
	if err != nil {
		httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupRestoreFailed, errors.New("list history")))
		return
	}
	for _, run := range runs {
		item := generated.RestoredRun{Kind: generated.RestoredRunKind(run.Kind), RestoredAt: run.RestoredAt}
		if id, ok := objectids.Param[objectids.ObjectID](run.ID); ok {
			item.Id = id
		}
		if run.Agent != "" {
			if agent, ok := objectids.Param[objectids.ApplicationID](run.Agent); ok {
				item.AgentId = &agent
			}
		}
		item.Title, item.Status, item.Origin, item.Error = &run.Title, &run.Status, &run.Origin, &run.Error
		item.StartedAt, item.FinishedAt, item.Score, item.Done, item.Total = run.StartedAt, run.FinishedAt, run.Score, run.Done, run.Total
		out.Items = append(out.Items, item)
	}
	writeJSON(w, http.StatusOK, out)
}

// GetRestore answers one restore.
func (h *Handler) GetRestore(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, _, ok := h.who(w, r)
	id, idOK := idParam(r, "restore_id")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	job, err := h.Service.Store.Job(r.Context(), project.String(), id)
	if err != nil || job.Kind != projectbackup.KindRestore {
		notFound(w, r, h.logger())
		return
	}
	view := h.restoreView(r.Context(), job)
	if h.Waiting != nil && job.State == projectbackup.StateSucceeded && job.TargetProject != nil {
		if target, ok := objectids.Param[objectids.ProjectID](*job.TargetProject); ok {
			waiting, err := h.Waiting.Waiting(r.Context(), target, job.ID, person)
			if err != nil {
				h.logger().Warn("restore: could not read the memory that waits for approval", "reason", "read_failed")
			} else if len(waiting) > 0 {
				list := make([]struct {
					Count int                `json:"count"`
					Id    objectids.ObjectID `json:"id"`
					Name  string             `json:"name"`
				}, 0, len(waiting))
				for _, agent := range waiting {
					list = append(list, struct {
						Count int                `json:"count"`
						Id    objectids.ObjectID `json:"id"`
						Name  string             `json:"name"`
					}{agent.Count, objectids.ObjectID(agent.ID), agent.Name})
				}
				view.PendingMemoryAgents = &list
			}
		}
	}
	writeJSON(w, http.StatusOK, view)
}

// CancelRestore asks a restore to stop. A restore that has begun to write the
// definitions finishes or rolls back as one.
func (h *Handler) CancelRestore(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, _, _, ok := h.who(w, r)
	id, idOK := idParam(r, "restore_id")
	if !ok {
		return
	}
	if !idOK {
		notFound(w, r, h.logger())
		return
	}
	if existing, err := h.Service.Store.Job(r.Context(), project.String(), id); err != nil || existing.Kind != projectbackup.KindRestore {
		notFound(w, r, h.logger())
		return
	}
	job, err := h.Service.Store.RequestCancel(r.Context(), project.String(), id)
	if err != nil {
		notFound(w, r, h.logger())
		return
	}
	if job.AppliedAt != nil {
		httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupRestoreTooLate, errors.New("the definitions are written")))
		return
	}
	writeJSON(w, http.StatusAccepted, h.restoreView(r.Context(), job))
}

// StartRestore queues a restore of a previewed archive.
func (h *Handler) StartRestore(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	project, person, user, ok := h.who(w, r)
	if !ok {
		return
	}
	var body generated.StartProjectRestoreRequest
	if !readBody(w, r, &body) {
		return
	}
	passphrase := derefString(body.Passphrase)
	body.Passphrase = nil
	ctx := r.Context()
	archive, err := h.Service.Store.Archive(ctx, project.String(), uuid.UUID(body.PreviewId).String())
	if err != nil || archive.State != "ready" || archive.ExpiresAt.Before(time.Now()) {
		httperr.Write(w, r, h.logger(), http.StatusNotFound, faults.New(faults.BackupPreviewNotFound, errors.New("no such preview")))
		return
	}
	categories, err := projectbackup.ParseCategories(categoriesOf(body.Categories))
	if err != nil {
		httperr.Write(w, r, h.logger(), http.StatusBadRequest, faults.New(faults.BackupCategoryUnavailable, err))
		return
	}
	for _, category := range categories {
		if why := h.categoryReason(ctx, project, person, category, projectbackup.SecretsRestore); why != "" {
			h.refuseCategory(w, r, why)
			return
		}
	}
	in := projectbackup.NewJob{
		ID: uuid.NewString(), Project: project.String(), Kind: projectbackup.KindRestore, CreatedBy: person.String(),
		Categories: categories, ArchiveID: archive.ID, Encrypted: archive.Encrypted,
	}
	if archive.Encrypted {
		if !h.allow(ctx, person.String()) {
			httperr.Write(w, r, h.logger(), http.StatusTooManyRequests, faults.New(faults.BackupTooManyAttempts, errors.New("too many attempts")))
			return
		}
		// Opening the archive reads all of it, as a preview does: it takes a slot
		// of the same gate, and answers "busy" when the replica has none.
		if !h.gate.enter(person.String()) {
			httperr.Write(w, r, h.logger(), http.StatusServiceUnavailable, faults.New(faults.BackupBusy, errors.New("busy")))
			return
		}
		refused := func() bool {
			defer h.gate.leave(person.String())
			key, err := h.Service.KeyFor(ctx, project.String(), archive, passphrase)
			if err != nil || key == nil || h.Service.Sealer == nil {
				if err == nil {
					err = projectbackup.ErrPassphraseRequired
				}
				h.refuseForArchive(w, r, err)
				return true
			}
			opened, err := h.Service.OpenArchive(ctx, project.String(), archive, key)
			if err != nil {
				key.Destroy()
				h.refuseForArchive(w, r, err)
				return true
			}
			opened.Close()
			plain := key.Marshal()
			in.SealedKey = h.Service.Sealer.Seal(plain, projectbackup.SealAAD(in.ID))
			clear(plain)
			key.Destroy()
			return false
		}()
		if refused {
			return
		}
	}
	switch string(body.Target.Mode) {
	case projectbackup.TargetThisProject:
		in.TargetMode = projectbackup.TargetThisProject
	case projectbackup.TargetNewProject:
		if h.CanCreateProject == nil || h.Maker == nil {
			httperr.Write(w, r, h.logger(), http.StatusForbidden, faults.New(faults.BackupProjectCreateNotAllowed, errors.New("not composed")))
			return
		}
		// The project is made only when the restore can be queued: a project that
		// has a job running is refused before one is created.
		if active, err := h.Service.Store.HasActiveJob(ctx, project.String()); err != nil || active {
			if err == nil {
				err = projectbackup.ErrInProgress
			}
			httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupInProgress, err))
			return
		}
		allowed, err := h.CanCreateProject(r)
		if err != nil || !allowed {
			httperr.Write(w, r, h.logger(), http.StatusForbidden, faults.New(faults.BackupProjectCreateNotAllowed, errors.New("not allowed")))
			return
		}
		name := derefString(body.Target.Name)
		if name == "" {
			name = "Restored project"
		}
		made, err := h.Maker.Make(ctx, name, user.Email, person)
		if err != nil {
			httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupRestoreFailed, errors.New("create the project")))
			return
		}
		in.TargetMode, in.TargetName, in.TargetProject = projectbackup.TargetNewProject, name, made.String()
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the target mode is not known"})
		return
	}
	job, err := h.Service.Store.CreateJob(ctx, in)
	if err != nil {
		if in.TargetProject != "" {
			if made, ok := objectids.Param[objectids.ProjectID](in.TargetProject); ok {
				_ = h.Maker.Remove(context.WithoutCancel(ctx), made)
			}
		}
		if errors.Is(err, projectbackup.ErrInProgress) {
			httperr.Write(w, r, h.logger(), http.StatusConflict, faults.New(faults.BackupInProgress, err))
			return
		}
		httperr.Write(w, r, h.logger(), http.StatusInternalServerError, faults.New(faults.BackupRestoreFailed, errors.New("queue")))
		return
	}
	_ = h.Service.Audit.Event(ctx, job.Project, job.CreatedBy, "project.restore.requested",
		map[string]any{"job": job.ID, "archive": archive.ID, "mode": in.TargetMode, "categories": len(categories)})
	writeJSON(w, http.StatusAccepted, h.restoreView(r.Context(), job))
}

func derefNotes(in *[]generated.BackupNote) []generated.BackupNote {
	if in == nil {
		return nil
	}
	return *in
}
