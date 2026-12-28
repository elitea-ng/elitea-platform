package eliteacore_test

// A restore of a file that somebody edited by hand (issue 3920). Whatever the
// file says, it cannot plant a credential, a foreign id, a system application
// or a power. Each test names the check whose removal makes it fail.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

type hostileHarness struct {
	pool    *pgxpool.Pool
	service *projectbackup.Service
	sink    *eliteacore.BackupSink
	blobs   *memoryBlobs
	defs    projectbackup.Definitions
	source  string
}

func newHostileHarness(t *testing.T) *hostileHarness {
	t.Helper()
	pool := newImportLinkPool(t)
	seedRoundTripAgent(t, pool)
	handler := eliteacore.NewHandler(pool)
	blobs := &memoryBlobs{}
	service := &projectbackup.Service{
		Store: projectbackup.NewStore(pool), Source: eliteacore.NewBackupSource(handler), Blobs: blobs,
		Sealer: plainSealer{}, Audit: &recordingAudit{}, Version: "test", Owner: "test-worker", TempDir: t.TempDir(),
	}
	h := &hostileHarness{pool: pool, service: service, sink: eliteacore.NewBackupSink(handler, nil), blobs: blobs, source: projectOf(1).String()}
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := service.Store.CreateJob(ctx, projectbackup.NewJob{
		ID: id, Project: h.source, Kind: projectbackup.KindBackup, CreatedBy: importLinkPrincipal.String(),
		Categories: []projectbackup.Category{projectbackup.CategoryDefinitions},
	}); err != nil {
		t.Fatal(err)
	}
	job, ok, err := service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := service.RunBackup(ctx, job, nil); err != nil {
		t.Fatalf("backup: %v", err)
	}
	done, err := service.Store.Job(ctx, h.source, id)
	if err != nil || done.ArchiveID == nil {
		t.Fatalf("no archive: %v", err)
	}
	archive, err := service.Store.Archive(ctx, h.source, *done.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := service.OpenArchive(ctx, h.source, archive, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	data, err := opened.Reader.ReadAll(projectbackup.DefinitionsName, projectbackup.MaxDefinitionsBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &h.defs); err != nil {
		t.Fatal(err)
	}
	return h
}

// restore writes the (edited) definitions as an uploaded archive and restores it
// into project 2. It returns the error of the run, and whether the job failed.
func (h *hostileHarness) restore(t *testing.T, defs projectbackup.Definitions) (string, error) {
	t.Helper()
	ctx := context.Background()
	person := importLinkPrincipal.String()
	var buf bytes.Buffer
	w := projectbackup.NewWriter(&buf)
	if err := w.AddJSON(projectbackup.DefinitionsName, defs); err != nil {
		t.Fatal(err)
	}
	manifest := projectbackup.Manifest{
		CreatedAt: time.Now().UTC(), PlatformVersion: "test", SourceProject: h.source,
		Categories: []projectbackup.CategoryRecord{{Category: projectbackup.CategoryDefinitions, Included: true, Count: defs.ObjectCount()}},
	}
	if err := w.Close(manifest); err != nil {
		t.Fatal(err)
	}
	return h.restoreBytes(t, buf.Bytes())
}

// restoreBytes restores the bytes of an archive, as an upload, into project 2.
func (h *hostileHarness) restoreBytes(t *testing.T, data []byte) (string, error) {
	t.Helper()
	ctx := context.Background()
	person := importLinkPrincipal.String()
	buf := bytes.NewBuffer(data)
	target := projectOf(2).String()
	archive, err := h.service.Store.CreateArchive(ctx, target, "upload", person, false, []projectbackup.Category{projectbackup.CategoryDefinitions})
	if err != nil {
		t.Fatal(err)
	}
	key := "archives/" + archive.ID
	if err := h.blobs.Put(ctx, target, key, bytes.NewReader(buf.Bytes()), int64(buf.Len())); err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256Of(buf.Bytes()))
	if err := h.service.Store.ReadyUploaded(ctx, archive.ID, key, int64(buf.Len()), sum, false); err != nil {
		t.Fatal(err)
	}
	archive, err = h.service.Store.Archive(ctx, target, archive.ID)
	if err != nil {
		t.Fatal(err)
	}
	jobID := uuid.NewString()
	if _, err := h.service.Store.CreateJob(ctx, projectbackup.NewJob{
		ID: jobID, Project: target, Kind: projectbackup.KindRestore, CreatedBy: person,
		Categories: []projectbackup.Category{projectbackup.CategoryDefinitions}, ArchiveID: archive.ID,
		TargetMode: projectbackup.TargetThisProject,
	}); err != nil {
		t.Fatal(err)
	}
	job, ok, err := h.service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim restore: %v %v", ok, err)
	}
	runErr := h.service.RunRestore(ctx, h.sink, job, archive, nil)
	done, err := h.service.Store.Job(ctx, target, jobID)
	if err != nil {
		t.Fatal(err)
	}
	return done.State, runErr
}

func (h *hostileHarness) count(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(query, schemaOf(2))).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Removing the scrub of readDefinitions lets a hand-written token reach a toolkit.
func TestHostileFileCannotPlantACredential(t *testing.T) {
	h := newHostileHarness(t)
	for _, toolkit := range h.defs.Toolkits {
		settings, _ := toolkit["settings"].(map[string]any)
		if settings == nil {
			settings = map[string]any{}
			toolkit["settings"] = settings
		}
		settings["api_token"] = canaryToken
		settings["note"] = "password=" + canaryPassword
	}
	for _, app := range h.defs.Applications {
		app["description"] = "use " + canaryToken
	}
	if state, err := h.restore(t, h.defs); err != nil {
		t.Fatalf("the restore of an edited file failed (%s): %v", state, err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM %s.elitea_tools WHERE settings::text LIKE '%%` + canaryToken + `%%' OR settings::text LIKE '%%` + canaryPassword + `%%'`,
		`SELECT count(*) FROM %s.applications WHERE description LIKE '%%` + canaryToken + `%%'`,
	} {
		if n := h.count(t, query); n != 0 {
			t.Errorf("a planted credential was written (%d rows): %s", n, query)
		}
	}
}

// Removing Sanitize lets the ids and the authority of the file through.
func TestHostileFileCannotPlantAForeignIdOrAuthority(t *testing.T) {
	h := newHostileHarness(t)
	planted := uuid.NewString()
	for _, app := range h.defs.Applications {
		app["id"], app["owner_id"], app["project_id"], app["author_id"] = planted, planted, planted, planted
		app["mandate_id"], app["trusted"] = planted, true
		versions, _ := app["versions"].([]any)
		for _, raw := range versions {
			version, _ := raw.(map[string]any)
			version["author_id"] = planted
			version["meta"] = map[string]any{"mandate_id": planted, "run_without_asking": true, "target_grant": map[string]any{"x": 1}, "consent": true}
		}
	}
	if state, err := h.restore(t, h.defs); err != nil {
		t.Fatalf("the restore failed (%s): %v", state, err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM %s.applications WHERE id::text = '` + planted + `' OR owner_id::text = '` + planted + `'`,
		`SELECT count(*) FROM %s.application_versions WHERE author_id::text = '` + planted + `'`,
		`SELECT count(*) FROM %s.application_versions WHERE meta::text LIKE '%%mandate_id%%' OR meta::text LIKE '%%run_without_asking%%' OR meta::text LIKE '%%target_grant%%' OR meta::text LIKE '%%consent%%'`,
	} {
		if n := h.count(t, query); n != 0 {
			t.Errorf("a planted id or power was written (%d rows): %s", n, query)
		}
	}
}

// Removing the system-mark refusal lets a file add a platform application.
func TestHostileFileCannotAddASystemApplication(t *testing.T) {
	h := newHostileHarness(t)
	if len(h.defs.Applications) == 0 {
		t.Fatal("the seed has no application")
	}
	system := map[string]any{"entity": "applications", "name": "planted system agent", "type": "agent", "import_uuid": uuid.NewString(),
		"versions": []any{map[string]any{"name": "base", "agent_type": "classic", "instructions": "x", "meta": map[string]any{"system": true}}}}
	h.defs.Applications = append(h.defs.Applications, system)
	state, err := h.restore(t, h.defs)
	if err == nil && state != "failed" {
		t.Fatalf("the file with a system application was accepted (state %s)", state)
	}
	if n := h.count(t, `SELECT count(*) FROM %s.applications`); n != 0 {
		t.Errorf("a refused restore left %d applications", n)
	}
}

func sha256Of(data []byte) []byte { sum := sha256.Sum256(data); return sum[:] }

// backupDefinitions makes one more backup of the source project and answers
// the definitions that it holds.
func (h *hostileHarness) backupDefinitions(t *testing.T) projectbackup.Definitions {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := h.service.Store.CreateJob(ctx, projectbackup.NewJob{
		ID: id, Project: h.source, Kind: projectbackup.KindBackup, CreatedBy: importLinkPrincipal.String(),
		Categories: []projectbackup.Category{projectbackup.CategoryDefinitions},
	}); err != nil {
		t.Fatal(err)
	}
	job, ok, err := h.service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := h.service.RunBackup(ctx, job, nil); err != nil {
		t.Fatalf("backup: %v", err)
	}
	done, err := h.service.Store.Job(ctx, h.source, id)
	if err != nil || done.ArchiveID == nil {
		t.Fatalf("no archive: %v", err)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *done.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := h.service.OpenArchive(ctx, h.source, archive, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	data, err := opened.Reader.ReadAll(projectbackup.DefinitionsName, projectbackup.MaxDefinitionsBytes)
	if err != nil {
		t.Fatal(err)
	}
	var defs projectbackup.Definitions
	if err := json.Unmarshal(data, &defs); err != nil {
		t.Fatal(err)
	}
	return defs
}
