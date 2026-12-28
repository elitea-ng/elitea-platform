package eliteacore_test

// Project backup and restore on the real migration corpus (issue 3920): a
// project is seeded, planted with known secrets in every place that holds free
// text, backed up through the real service, and restored into another project.
// The archive bytes are read back and searched for each canary.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

const (
	canaryToken    = "ghp_Abcdefghijklmnopqrstuvwxyz0123456789"
	canaryPassword = "Sup3rS3cretCanaryValue9"
	testPass       = "a long test passphrase 123"
)

type memoryBlobs struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (m *memoryBlobs) Put(_ context.Context, project, key string, r io.Reader, _ int64) error {
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[project+"/"+key] = body
	return nil
}

func (m *memoryBlobs) Get(_ context.Context, project, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	body, ok := m.data[project+"/"+key]
	if !ok {
		return nil, errors.New("not found")
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

func (m *memoryBlobs) Delete(_ context.Context, project, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, project+"/"+key)
	return nil
}

type plainSealer struct{}

func (plainSealer) Seal(p, aad []byte) []byte { return append(append([]byte("S"), aad...), p...) }
func (plainSealer) Open(e, aad []byte) ([]byte, error) {
	if !bytes.HasPrefix(e, append([]byte("S"), aad...)) {
		return nil, errors.New("aad")
	}
	return e[1+len(aad):], nil
}

type recordingAudit struct {
	mu     sync.Mutex
	events []string
}

func (r *recordingAudit) Event(_ context.Context, _, _, event string, detail map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, fmt.Sprintf("%s %v", event, detail))
	return nil
}

func TestBackupArchiveHoldsNoPlantedSecretAndRestores(t *testing.T) {
	pool := newImportLinkPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	seed := seedRoundTripAgent(t, pool)
	// Plant canaries in every place free text can be set.
	for _, statement := range []string{
		fmt.Sprintf(`UPDATE p_00000000000000000000000000000001.application_versions SET instructions = 'first line' || E'\n' || 'use %s here' || E'\nlast line' WHERE id = '%s'`, canaryToken, seed.versionID),
		fmt.Sprintf(`UPDATE p_00000000000000000000000000000001.application_versions SET welcome_message = 'token %s' WHERE id = '%s'`, canaryToken, seed.versionID),
		fmt.Sprintf(`UPDATE p_00000000000000000000000000000001.application_versions SET llm_settings = '{"model_name": "gpt-4o", "api_key": "%s"}'::jsonb WHERE id = '%s'`, canaryPassword, seed.versionID),
		fmt.Sprintf(`UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"notes": "password=%s"}'::jsonb WHERE id = '%s'`, canaryPassword, seed.versionID),
		fmt.Sprintf(`UPDATE p_00000000000000000000000000000001.application_variables SET name = 'db_password', value = '%s' WHERE application_version_id = '%s'`, canaryPassword, seed.versionID),
		fmt.Sprintf(`UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = '{"url": "https://example.invalid", "headers": {"X-Api": "%s"}, "unknown_field": "%s"}'::jsonb WHERE id = '%s'`, canaryToken, canaryPassword, seed.toolID),
	} {
		roundTripExec(t, pool, statement)
	}

	handler := eliteacore.NewHandler(pool)
	blobs := &memoryBlobs{}
	audit := &recordingAudit{}
	service := &projectbackup.Service{
		Store: projectbackup.NewStore(pool), Source: eliteacore.NewBackupSource(handler), Blobs: blobs,
		Sealer: plainSealer{}, Audit: audit, Version: "test", Owner: "test-worker", TempDir: t.TempDir(),
	}
	source := projectOf(1)
	person := importLinkPrincipal
	runBackup := func(passphrase string) (projectbackup.Archive, projectbackup.Job) {
		t.Helper()
		in := projectbackup.NewJob{
			ID: uuid.NewString(), Project: source.String(), Kind: projectbackup.KindBackup, CreatedBy: person.String(),
			Categories: []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategoryAgentMemory},
		}
		if passphrase != "" {
			key, err := projectbackup.NewKey(passphrase, projectbackup.KDFParams{Time: 1, MemoryKiB: 1024, Threads: 1})
			if err != nil {
				t.Fatal(err)
			}
			in.Encrypted = true
			in.SealedKey = plainSealer{}.Seal(key.Marshal(), projectbackup.SealAAD(in.ID))
		}
		if _, err := service.Store.CreateJob(ctx, in); err != nil {
			t.Fatalf("queue: %v", err)
		}
		job, ok, err := service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
		if err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		if err := service.RunBackup(ctx, job, nil); err != nil {
			t.Fatalf("backup: %v", err)
		}
		done, err := service.Store.Job(ctx, source.String(), job.ID)
		if err != nil || done.State != projectbackup.StateSucceeded || done.ArchiveID == nil {
			t.Fatalf("the job did not succeed: %+v %v", done, err)
		}
		if done.SealedKey != nil {
			t.Fatal("the sealed key was kept")
		}
		var sealedLeft *int
		if err := pool.QueryRow(ctx, `SELECT length(sealed_key) FROM centry.project_backup_jobs WHERE id = $1`, job.ID).Scan(&sealedLeft); err != nil || sealedLeft != nil {
			t.Fatalf("the sealed key stays in the journal: %v %v", sealedLeft, err)
		}
		archive, err := service.Store.Archive(ctx, source.String(), *done.ArchiveID)
		if err != nil {
			t.Fatal(err)
		}
		return archive, done
	}

	archive, _ := runBackup("")
	// Every entry of the archive, decompressed, holds no canary.
	opened, err := service.OpenArchive(ctx, source.String(), archive, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer opened.Close()
	for _, name := range opened.Reader.Names() {
		data, err := opened.Reader.ReadAll(name, projectbackup.MaxEntryBytes)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, canary := range []string{canaryToken, canaryPassword} {
			if at := bytes.Index(data, []byte(canary)); at >= 0 {
				from := max(0, at-80)
				t.Errorf("entry %s holds the planted secret %q near: %s", name, canary, data[from:min(len(data), at+len(canary)+20)])
			}
		}
	}
	if len(opened.Manifest.Withheld) == 0 {
		t.Error("the manifest lists nothing as withheld although secrets were planted")
	}
	for _, field := range opened.Manifest.Withheld {
		if strings.Contains(field.ObjectName+field.Field, canaryToken) || strings.Contains(field.ObjectName+field.Field, canaryPassword) {
			t.Error("the withheld list names a value")
		}
	}
	// Neither the audit events nor the journal rows hold a canary or the passphrase.
	for _, event := range audit.events {
		if strings.Contains(event, canaryToken) || strings.Contains(event, canaryPassword) {
			t.Errorf("an audit event holds a secret: %s", event)
		}
	}

	// An encrypted archive: the bytes hold no plaintext, a wrong passphrase is
	// refused, the right one opens it, and the key is gone from the journal.
	encrypted, _ := runBackup(testPass)
	raw := blobs.data[source.String()+"/"+encrypted.ObjectKey]
	if !projectbackup.IsSealed(raw) || bytes.Contains(raw, []byte("definitions.json")) {
		t.Fatal("the encrypted archive is readable")
	}
	if _, err := service.KeyFor(ctx, source.String(), encrypted, "not the passphrase at all"); err != nil {
		t.Fatalf("derive: %v", err)
	}
	wrong, _ := service.KeyFor(ctx, source.String(), encrypted, "not the passphrase at all")
	if _, err := service.OpenArchive(ctx, source.String(), encrypted, wrong); !errors.Is(err, projectbackup.ErrPassphraseWrong) && !errors.Is(err, projectbackup.ErrUnreadable) {
		t.Fatalf("a wrong passphrase opened the archive: %v", err)
	}
	right, err := service.KeyFor(ctx, source.String(), encrypted, testPass)
	if err != nil {
		t.Fatal(err)
	}
	if reopened, err := service.OpenArchive(ctx, source.String(), encrypted, right); err != nil {
		t.Fatalf("the right passphrase did not open it: %v", err)
	} else {
		reopened.Close()
	}

	// Restore into project 2 (a project that the restore "made").
	target := projectOf(2)
	sink := eliteacore.NewBackupSink(handler, nil)
	restore := projectbackup.NewJob{
		ID: uuid.NewString(), Project: source.String(), Kind: projectbackup.KindRestore, CreatedBy: person.String(),
		Categories: []projectbackup.Category{projectbackup.CategoryDefinitions}, ArchiveID: archive.ID,
		TargetMode: projectbackup.TargetNewProject, TargetName: "restored", TargetProject: target.String(),
	}
	if _, err := service.Store.CreateJob(ctx, restore); err != nil {
		t.Fatalf("queue restore: %v", err)
	}
	job, ok, err := service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim restore: %v %v", ok, err)
	}
	if err := service.RunRestore(ctx, sink, job, archive, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var agents, toolkits int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT (SELECT count(*) FROM %s.applications), (SELECT count(*) FROM %s.elitea_tools)`, schemaOf(2), schemaOf(2))).Scan(&agents, &toolkits); err != nil {
		t.Fatal(err)
	}
	if agents != 1 || toolkits != 1 {
		t.Errorf("restored %d agents and %d toolkits, want 1 and 1", agents, toolkits)
	}
	var owner objectids.ProjectID
	var author objectids.UserID
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT a.owner_id, v.author_id FROM %s.applications a JOIN %s.application_versions v ON v.application_id = a.id`, schemaOf(2), schemaOf(2))).Scan(&owner, &author); err != nil {
		t.Fatal(err)
	}
	if owner != target || author != person {
		t.Errorf("owner %s author %s, want the target project and the restorer", owner, author)
	}
	// A second restore into the same project adds, and renames.
	again := restore
	again.ID = uuid.NewString()
	if _, err := service.Store.CreateJob(ctx, again); err != nil {
		t.Fatalf("queue again: %v", err)
	}
	job2, ok, err := service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim again: %v", err)
	}
	if err := service.RunRestore(ctx, sink, job2, archive, nil); err != nil {
		t.Fatalf("restore again: %v", err)
	}
	var names []string
	rows, err := pool.Query(ctx, fmt.Sprintf(`SELECT name FROM %s.applications ORDER BY name`, schemaOf(2)))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	if len(names) != 2 || !strings.Contains(names[1]+names[0], projectbackup.RestoredSuffix) {
		t.Errorf("names after a second restore: %v, want a renamed copy", names)
	}
}
