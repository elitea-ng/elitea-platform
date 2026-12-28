package projectbackups_test

// Round 1 of the review: the address of another project on every route that
// names an object, the busy answer, and an archive that a restore reads.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func (f *fixture) doIn(t *testing.T, project, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, "/projects/"+project+path, strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: f.person.String(), Email: "restorer@example.invalid"}))
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

// Dropping the project from the lookup of a job answers an object of another
// project: each route here must answer 404 when the project of the address is
// not the project of the object.
func TestAnObjectOfAnotherProjectIsNotFoundOnEveryRoute(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	other := uuid.NewString()
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/backups/" + id},
		{http.MethodDelete, "/backups/" + id},
		{http.MethodPost, "/backups/" + id + ":cancel"},
		{http.MethodGet, "/backups/" + id + "/download"},
		{http.MethodPost, "/backups/" + id + ":preview"},
		{http.MethodGet, "/restores/" + id},
		{http.MethodPost, "/restores/" + id + ":cancel"},
		{http.MethodPost, "/restore_previews/" + id + ":preview"},
		{http.MethodDelete, "/restore_previews/" + id},
	} {
		if code := f.doIn(t, other, route.method, route.path).Code; code != http.StatusNotFound {
			t.Errorf("%s %s in another project = %d, want 404", route.method, route.path, code)
		}
	}
	if len(f.audit.events) != 0 {
		t.Errorf("a download of another project was audited as a success: %v", f.audit.events)
	}
}

// Without the check of ArchiveInUse a kept backup that a restore reads is
// deleted under the restore.
func TestABackupThatARestoreReadsIsNotDeleted(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	ctx := context.Background()
	var archive string
	if err := f.pool.QueryRow(ctx, `SELECT archive_id::text FROM centry.project_backup_jobs WHERE id = $1`, id).Scan(&archive); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO centry.project_backup_jobs (project_guid, kind, created_by, archive_id, target_mode, target_project_guid)
		VALUES ($1, 'restore', $2, $3, 'this_project', $1)`, f.project.String(), f.person.String(), archive); err != nil {
		t.Fatal(err)
	}
	if code := f.do(t, http.MethodDelete, "/backups/"+id, nil, true).Code; code != http.StatusConflict {
		t.Errorf("delete of a backup that is read = %d, want 409", code)
	}
	var state string
	if err := f.pool.QueryRow(ctx, `SELECT state FROM centry.project_backup_archives WHERE id = $1`, archive).Scan(&state); err != nil || state != "ready" {
		t.Errorf("archive state %q (%v)", state, err)
	}
}

// Without the check of HasActiveJob before Make, a project is made and left
// empty each time a restore is refused for a running job.
func TestARestoreIntoANewProjectChecksTheActiveJobBeforeMakingTheProject(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	ctx := context.Background()
	var archive string
	if err := f.pool.QueryRow(ctx, `SELECT archive_id::text FROM centry.project_backup_jobs WHERE id = $1`, id).Scan(&archive); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO centry.project_backup_jobs (project_guid, kind, created_by, categories) VALUES ($1, 'backup', $2, '{definitions}')`, f.project.String(), f.person.String()); err != nil {
		t.Fatal(err)
	}
	f.handler.CanCreateProject = func(*http.Request) (bool, error) { return true, nil }
	f.handler.Maker = maker{t}
	body := map[string]any{
		"preview_id": archive, "categories": []string{"definitions"},
		"target": map[string]any{"mode": "new_project", "name": "copy"},
	}
	recorder := f.do(t, http.MethodPost, "/restores", body, true)
	if recorder.Code != http.StatusConflict {
		t.Errorf("restore while a job runs = %d %s", recorder.Code, recorder.Body.String())
	}
}

// A preview again of an upload that another person made is not found.
func TestAnUploadOfAnotherPersonCannotBePreviewedAgain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	other := uuid.NewString()
	var id string
	if err := f.pool.QueryRow(ctx, `INSERT INTO centry.project_backup_archives (project_guid, origin, state, created_by, expires_at, encrypted)
		VALUES ($1, 'upload', 'ready', $2, clock_timestamp() + interval '1 hour', false) RETURNING id::text`, f.project.String(), other).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if code := f.do(t, http.MethodPost, "/restore_previews/"+id+":preview", map[string]any{}, true).Code; code != http.StatusNotFound {
		t.Errorf("preview again of another person's upload = %d, want 404", code)
	}
}

// A restore that ended "partial" names its failed parts over HTTP, with a
// registered fault code as the reason. Without the field in the view the web
// can only say "something failed".
func TestAPartialRestoreNamesItsFailedPartsOverHTTP(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	var id string
	if err := f.pool.QueryRow(ctx, `INSERT INTO centry.project_backup_jobs
		(project_guid, kind, state, created_by, target_mode, target_project_guid, finished_at, error_reason, applied_at, report)
		VALUES ($1, 'restore', 'partial', $2, 'this_project', $1, clock_timestamp(), 'restore_incomplete', clock_timestamp(),
		        '{"objects":[],"skipped":[],"failed_parts":[{"part":"secrets","reason":"backup.secrets_not_allowed"},{"part":"members","reason":"backup.restore_failed"}]}'::jsonb)
		RETURNING id::text`, f.project.String(), f.person.String()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	recorder := f.do(t, http.MethodGet, "/restores/"+id, nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("get = %d %s", recorder.Code, recorder.Body.String())
	}
	var view struct {
		State       string `json:"state"`
		FailedParts []struct {
			Part   string `json:"part"`
			Reason string `json:"reason"`
		} `json:"failed_parts"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.State != "partial" || len(view.FailedParts) != 2 ||
		view.FailedParts[0].Part != "secrets" || view.FailedParts[0].Reason != "backup.secrets_not_allowed" ||
		view.FailedParts[1].Part != "members" || view.FailedParts[1].Reason != "backup.restore_failed" {
		t.Errorf("view: %s", recorder.Body.String())
	}
}

// A restore that has written its definitions finishes, so a cancel is refused
// with its own code and leaves no flag. Before that point it is accepted.
func TestCancelOfARestoreAfterItsDefinitionsAreWrittenIsRefused(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	job := func(applied bool) string {
		t.Helper()
		var id string
		if err := f.pool.QueryRow(ctx, `INSERT INTO centry.project_backup_jobs
			(project_guid, kind, state, created_by, target_mode, target_project_guid, applied_at)
			VALUES ($1, 'restore', 'running', $2, 'this_project', $1, CASE WHEN $3 THEN clock_timestamp() END)
			RETURNING id::text`, f.project.String(), f.person.String(), applied).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	flag := func(id string) (set bool) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `SELECT cancel_requested FROM centry.project_backup_jobs WHERE id = $1`, id).Scan(&set); err != nil {
			t.Fatal(err)
		}
		return set
	}

	late := job(true)
	refused := f.do(t, http.MethodPost, "/restores/"+late+":cancel", nil, true)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "backup.restore_too_late") {
		t.Errorf("cancel after the definitions = %d %s, want 409 backup.restore_too_late", refused.Code, refused.Body.String())
	}
	if flag(late) {
		t.Error("a refused cancel left its flag on the job")
	}
	if _, err := f.pool.Exec(ctx, `UPDATE centry.project_backup_jobs SET state = 'succeeded', finished_at = clock_timestamp() WHERE id = $1`, late); err != nil {
		t.Fatal(err)
	}

	early := job(false)
	if accepted := f.do(t, http.MethodPost, "/restores/"+early+":cancel", nil, true); accepted.Code != http.StatusAccepted {
		t.Errorf("cancel before the definitions = %d %s, want 202", accepted.Code, accepted.Body.String())
	}
	if !flag(early) {
		t.Error("an accepted cancel set no flag")
	}
}

// Opening an encrypted archive to start a restore reads all of it, so it
// takes a slot of the same gate as a preview: with no slot the answer is
// "busy" and the archive is not read. Without the gate the request thread reads
// it whatever the load.
func TestStartRestoreOfAnEncryptedArchiveAnswersBusyWhenTheGateIsFull(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	archive, err := f.handler.Service.Store.CreateArchive(ctx, f.project.String(), "upload", f.person.String(), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.handler.Service.Store.ReadyUploaded(ctx, archive.ID, "uploads/"+archive.ID, 10, strings.Repeat("0", 64), true); err != nil {
		t.Fatal(err)
	}
	release, ok := f.handler.HoldPreviewSlot(f.person.String())
	if !ok {
		t.Fatal("no slot to hold")
	}
	defer release()
	body := map[string]any{
		"preview_id": archive.ID, "categories": []string{"definitions"}, "passphrase": "a passphrase that is long enough",
		"target": map[string]any{"mode": "this_project"},
	}
	recorder := f.do(t, http.MethodPost, "/restores", body, true)
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "backup.busy") {
		t.Errorf("start with a full gate = %d %s", recorder.Code, recorder.Body.String())
	}
	var jobs int
	_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_jobs WHERE kind = 'restore'`).Scan(&jobs)
	if jobs != 0 {
		t.Errorf("a busy answer queued %d jobs", jobs)
	}
}

// The download is named "<project>-<date>.elitea-backup", with quotes, slashes
// and the like taken out of the plain name, and the full name in filename*.
// Without the clean-up a project called a"b/c; \ breaks out of the header.
func TestTheDownloadIsNamedAfterTheProjectWithASafeName(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	name := `Отчёты "Q1"/..\; проект 東京`
	if _, err := f.pool.Exec(context.Background(), `UPDATE centry.project SET name = $1 WHERE id = $2`, name, f.project.String()); err != nil {
		t.Fatal(err)
	}
	recorder := f.do(t, http.MethodGet, "/backups/"+id+"/download", nil, true)
	if recorder.Code != http.StatusOK {
		t.Fatalf("download = %d", recorder.Code)
	}
	header := recorder.Header().Get("Content-Disposition")
	if !strings.HasPrefix(header, `attachment; filename="`) || !strings.Contains(header, ".elitea-backup\"") {
		t.Fatalf("header %q", header)
	}
	plain := header[len(`attachment; filename="`):strings.Index(header, `"; filename*=`)]
	for _, bad := range []string{`"`, `/`, `\`, `;`, " "} {
		if strings.Contains(plain, bad) {
			t.Errorf("the plain name %q holds %q", plain, bad)
		}
	}
	for _, r := range plain {
		if r > 127 {
			t.Errorf("the plain name %q is not ASCII", plain)
			break
		}
	}
	if !strings.Contains(header, "filename*=UTF-8''%D0%9E%D1%82%D1%87%D1%91%D1%82%D1%8B") {
		t.Errorf("the full name is missing or not escaped: %q", header)
	}
	if strings.Contains(header, "project-backup-") || strings.Contains(header, ".zip") || strings.Contains(header, ".elbk") {
		t.Errorf("an old name: %q", header)
	}
}

// A backup that is "ready" has a size and says what it holds; one whose file
// is gone reads "expired", never "ready" with nothing in it.
func TestAReadyBackupNeverShowsNothingInIt(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	read := func() (state string, size *int64, categories int) {
		recorder := f.do(t, http.MethodGet, "/backups/"+id, nil, true)
		if recorder.Code != http.StatusOK {
			t.Fatalf("get = %d %s", recorder.Code, recorder.Body.String())
		}
		var view struct {
			State      string            `json:"state"`
			SizeBytes  *int64            `json:"size_bytes"`
			Categories []json.RawMessage `json:"categories"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view.State, view.SizeBytes, len(view.Categories)
	}
	if state, size, categories := read(); state != "ready" || size == nil || categories == 0 {
		t.Fatalf("a ready backup: state %s, size %v, %d categories", state, size, categories)
	}
	if _, err := f.pool.Exec(context.Background(), `UPDATE centry.project_backup_archives SET state = 'deleted'`); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := read(); state != "expired" {
		t.Errorf("a backup whose file is gone reads %q, want expired", state)
	}
}

// "Made by" is the name of the person, not the id.
func TestAListShowsTheNameOfThePersonWhoMadeTheBackup(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	var want string
	if err := f.pool.QueryRow(context.Background(), `SELECT COALESCE(NULLIF(name, ''), email, '') FROM public.auth_core__user WHERE id = $1`, f.person.String()).Scan(&want); err != nil || want == "" {
		t.Fatalf("the test user has no name or e-mail: %v %q", err, want)
	}
	recorder := f.do(t, http.MethodGet, "/backups/"+id, nil, true)
	var view struct {
		CreatedByName *string `json:"created_by_name"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.CreatedByName == nil || *view.CreatedByName != want {
		t.Errorf("created_by_name = %v, want %q", view.CreatedByName, want)
	}
}
