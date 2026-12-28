package projectbackups_test

// The routes of project backup and restore on the real migration corpus. Each
// refusal has its own test, and each says which check it removes.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectbackups"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

type blobs struct{ data map[string][]byte }

func (b *blobs) Put(_ context.Context, p, k string, r io.Reader, _ int64) error {
	data, err := io.ReadAll(r)
	b.data[p+"/"+k] = data
	return err
}
func (b *blobs) Get(_ context.Context, p, k string) (io.ReadCloser, error) {
	data, ok := b.data[p+"/"+k]
	if !ok {
		return nil, errors.New("missing")
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}
func (b *blobs) Delete(_ context.Context, p, k string) error { delete(b.data, p+"/"+k); return nil }

type sealer struct{}

func (sealer) Seal(p, aad []byte) []byte          { return append(append([]byte("S"), aad...), p...) }
func (sealer) Open(e, aad []byte) ([]byte, error) { return e[1+len(aad):], nil }

type audit struct {
	fail   bool
	events []string
}

func (a *audit) Event(_ context.Context, _, _, event string, _ map[string]any) error {
	if a.fail {
		return errors.New("audit down")
	}
	a.events = append(a.events, event)
	return nil
}

// maker fails the test when a project is made: the create right must stop the
// request before this runs.
type maker struct{ t *testing.T }

func (m maker) Make(context.Context, string, string, objectids.UserID) (objectids.ProjectID, error) {
	m.t.Error("a project was made without the create right")
	return objectids.ProjectID{}, errors.New("must not be called")
}
func (maker) Remove(context.Context, objectids.ProjectID) error { return nil }

type fixture struct {
	pool    *pgxpool.Pool
	handler *projectbackups.Handler
	router  chi.Router
	audit   *audit
	blobs   *blobs
	project objectids.ProjectID
	person  objectids.UserID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv(publicproject.Canonical, dbtest.DefaultProject.String())
	database := dbtest.New(t)
	f := &fixture{pool: database.Pool, audit: &audit{}, blobs: &blobs{data: map[string][]byte{}}, project: dbtest.DefaultProject, person: dbtest.DefaultUserID}
	service := &projectbackup.Service{
		Store: projectbackup.NewStore(f.pool), Blobs: f.blobs, Sealer: sealer{}, Audit: f.audit, Owner: "test", TempDir: t.TempDir(),
	}
	f.handler = &projectbackups.Handler{Service: service}
	f.router = chi.NewRouter()
	allow := func(string) func(http.Handler) http.Handler { return func(h http.Handler) http.Handler { return h } }
	f.handler.Mount(f.router, allow)
	return f
}

func (f *fixture) do(t *testing.T, method, path string, body any, signedIn bool) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, "/projects/"+f.project.String()+path, reader)
	request.Header.Set("Content-Type", "application/json")
	if signedIn {
		request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: f.person.String(), Email: "restorer@example.invalid"}))
	}
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func TestMalformedIdsAreNotFoundNeverAServerError(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/backups/not-a-guid", "/backups/not-a-guid/download", "/restores/12345"} {
		if code := f.do(t, http.MethodGet, path, nil, true).Code; code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, code)
		}
	}
	// A project id that is not a GUID.
	request := httptest.NewRequest(http.MethodGet, "/projects/42/backups", nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: f.person.String()}))
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Errorf("a malformed project id = %d, want 404", recorder.Code)
	}
}

func TestCreateWithoutASignedInPersonIsRefused(t *testing.T) {
	f := newFixture(t)
	if code := f.do(t, http.MethodPost, "/backups", map[string]any{"categories": []string{"definitions"}}, false).Code; code != http.StatusUnauthorized {
		t.Errorf("anonymous create = %d, want 401", code)
	}
}

func TestWeakPassphraseIsRefusedAndNeverEchoedOrStored(t *testing.T) {
	f := newFixture(t)
	const weak = "shortcanary1"
	recorder := f.do(t, http.MethodPost, "/backups", map[string]any{"categories": []string{"definitions"}, "passphrase": weak}, true)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "backup.passphrase_too_weak") {
		t.Fatalf("weak passphrase = %d %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), weak) {
		t.Error("the answer echoes the passphrase")
	}
	var jobs int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.project_backup_jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Errorf("a refused request left %d jobs (%v)", jobs, err)
	}
}

func TestStrongPassphraseIsSealedInTheJournalAndNeverStoredInClear(t *testing.T) {
	f := newFixture(t)
	const pass = "this canary passphrase is long enough"
	recorder := f.do(t, http.MethodPost, "/backups", map[string]any{"categories": []string{"definitions"}, "passphrase": pass}, true)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("create = %d %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), pass) {
		t.Error("the answer holds the passphrase")
	}
	var sealed []byte
	var dump string
	if err := f.pool.QueryRow(context.Background(), `SELECT sealed_key, j::text FROM centry.project_backup_jobs j`).Scan(&sealed, &dump); err != nil {
		t.Fatal(err)
	}
	if len(sealed) == 0 || !bytes.HasPrefix(sealed, []byte("S")) {
		t.Error("the key is not sealed in the journal")
	}
	if strings.Contains(dump, pass) {
		t.Error("the journal row holds the passphrase")
	}
}

func TestSecondJobOfTheSameProjectIsRefused(t *testing.T) {
	f := newFixture(t)
	body := map[string]any{"categories": []string{"definitions"}}
	if code := f.do(t, http.MethodPost, "/backups", body, true).Code; code != http.StatusAccepted {
		t.Fatalf("first create = %d", code)
	}
	recorder := f.do(t, http.MethodPost, "/backups", body, true)
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "backup.in_progress") {
		t.Errorf("second create = %d %s, want 409 backup.in_progress", recorder.Code, recorder.Body.String())
	}
}

func TestACategoryThatIsNotBuiltIsRefused(t *testing.T) {
	f := newFixture(t)
	recorder := f.do(t, http.MethodPost, "/backups", map[string]any{"categories": []string{"definitions", "secrets"}}, true)
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "backup.category_unavailable") {
		t.Errorf("secrets = %d %s", recorder.Code, recorder.Body.String())
	}
}

func readyBackup(t *testing.T, f *fixture) string {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := f.handler.Service.Store.CreateJob(ctx, projectbackup.NewJob{
		ID: id, Project: f.project.String(), Kind: projectbackup.KindBackup, CreatedBy: f.person.String(),
		Categories: []projectbackup.Category{projectbackup.CategoryDefinitions},
	}); err != nil {
		t.Fatal(err)
	}
	archive, err := f.handler.Service.Store.CreateArchive(ctx, f.project.String(), "backup", f.person.String(), false, []projectbackup.Category{projectbackup.CategoryDefinitions})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.blobs.Put(ctx, f.project.String(), "archives/"+archive.ID, strings.NewReader("ARCHIVE-BYTES"), 13); err != nil {
		t.Fatal(err)
	}
	if err := f.handler.Service.Store.ReadyArchive(ctx, archive.ID, "archives/"+archive.ID, 13, strings.Repeat("a", 64), projectbackup.Summary{}); err != nil {
		t.Fatal(err)
	}
	job, ok, err := f.handler.Service.Store.Claim(ctx, "test", time.Minute)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err := f.handler.Service.Store.Finish(ctx, job.ID, "test", projectbackup.StateSucceeded, "", archive.ID, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDownloadIsAuditedFirstAndSendsNothingWhenTheAuditFails(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	f.audit.fail = true
	recorder := f.do(t, http.MethodGet, "/backups/"+id+"/download", nil, true)
	if recorder.Code != http.StatusServiceUnavailable || strings.Contains(recorder.Body.String(), "ARCHIVE-BYTES") {
		t.Fatalf("download with a failing audit = %d %q, want 503 and no bytes", recorder.Code, recorder.Body.String())
	}
	f.audit.fail = false
	recorder = f.do(t, http.MethodGet, "/backups/"+id+"/download", nil, true)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "ARCHIVE-BYTES" {
		t.Fatalf("download = %d %q", recorder.Code, recorder.Body.String())
	}
	if len(f.audit.events) == 0 || f.audit.events[len(f.audit.events)-1] != "project.backup.downloaded" {
		t.Errorf("events %v", f.audit.events)
	}
}

func TestADeleteWaitsForARunningJob(t *testing.T) {
	f := newFixture(t)
	recorder := f.do(t, http.MethodPost, "/backups", map[string]any{"categories": []string{"definitions"}}, true)
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &created)
	if code := f.do(t, http.MethodDelete, "/backups/"+created.ID, nil, true).Code; code != http.StatusConflict {
		t.Errorf("delete of a queued backup = %d, want 409", code)
	}
}

func TestStartRestoreOfAnUnknownPreviewIsNotFound(t *testing.T) {
	f := newFixture(t)
	body := map[string]any{
		"preview_id": uuid.NewString(), "categories": []string{"definitions"},
		"target": map[string]any{"mode": "this_project"},
	}
	recorder := f.do(t, http.MethodPost, "/restores", body, true)
	if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "backup.preview_not_found") {
		t.Errorf("unknown preview = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestARestoreIntoANewProjectNeedsTheCreateRight(t *testing.T) {
	f := newFixture(t)
	id := readyBackup(t, f)
	var archiveID string
	if err := f.pool.QueryRow(context.Background(), `SELECT archive_id::text FROM centry.project_backup_jobs WHERE id = $1`, id).Scan(&archiveID); err != nil {
		t.Fatal(err)
	}
	f.handler.CanCreateProject = func(*http.Request) (bool, error) { return false, nil }
	f.handler.Maker = maker{t}
	body := map[string]any{
		"preview_id": archiveID, "categories": []string{"definitions"},
		"target": map[string]any{"mode": "new_project", "name": "copy"},
	}
	recorder := f.do(t, http.MethodPost, "/restores", body, true)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "backup.project_create_not_allowed") {
		t.Errorf("new project without the right = %d %s", recorder.Code, recorder.Body.String())
	}
	var jobs int
	_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.project_backup_jobs WHERE kind = 'restore'`).Scan(&jobs)
	if jobs != 0 {
		t.Errorf("a refused restore queued %d jobs", jobs)
	}
}

type fakeWaiting struct {
	agents []projectbackups.WaitingAgent
	asked  int
}

func (w *fakeWaiting) Waiting(context.Context, objectids.ProjectID, string, objectids.UserID) ([]projectbackups.WaitingAgent, error) {
	w.asked++
	return w.agents, nil
}

// Without the call in GetRestore the list is missing, and the web would have to
// ask every agent of the project; a restore that did not succeed lists none.
func TestReadOfARestoreListsTheAgentsWithWaitingMemory(t *testing.T) {
	f := newFixture(t)
	agent := objectids.ApplicationIDFromTestNumber(7)
	waiting := &fakeWaiting{agents: []projectbackups.WaitingAgent{{ID: agent, Name: "Support agent", Count: 3}}}
	f.handler.Waiting = waiting
	id := readyBackup(t, f)
	var archiveID string
	if err := f.pool.QueryRow(context.Background(), `SELECT archive_id::text FROM centry.project_backup_jobs WHERE id = $1`, id).Scan(&archiveID); err != nil {
		t.Fatal(err)
	}
	restoreID := uuid.NewString()
	if _, err := f.handler.Service.Store.CreateJob(context.Background(), projectbackup.NewJob{
		ID: restoreID, Project: f.project.String(), Kind: projectbackup.KindRestore, CreatedBy: f.person.String(),
		Categories: []projectbackup.Category{projectbackup.CategoryDefinitions}, ArchiveID: archiveID,
		TargetMode: projectbackup.TargetThisProject, TargetProject: f.project.String(),
	}); err != nil {
		t.Fatal(err)
	}
	queued := f.do(t, http.MethodGet, "/restores/"+restoreID, nil, true)
	if queued.Code != http.StatusOK || strings.Contains(queued.Body.String(), "pending_memory_agents") || waiting.asked != 0 {
		t.Fatalf("a restore that has not succeeded lists agents: %d %s", queued.Code, queued.Body.String())
	}
	if _, err := f.pool.Exec(context.Background(), `UPDATE centry.project_backup_jobs SET state = 'succeeded', finished_at = now() WHERE id = $1`, restoreID); err != nil {
		t.Fatal(err)
	}
	done := f.do(t, http.MethodGet, "/restores/"+restoreID, nil, true)
	var view struct {
		Agents []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Count int    `json:"count"`
		} `json:"pending_memory_agents"`
	}
	if err := json.Unmarshal(done.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Agents) != 1 || view.Agents[0].ID != agent.String() || view.Agents[0].Name != "Support agent" || view.Agents[0].Count != 3 {
		t.Fatalf("pending_memory_agents = %+v (%s)", view.Agents, done.Body.String())
	}
}
