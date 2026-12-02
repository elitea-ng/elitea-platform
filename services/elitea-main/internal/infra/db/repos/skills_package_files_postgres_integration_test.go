package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type memSkillObject struct {
	data        []byte
	contentType string
}

type memSkillObjectStore struct {
	storage.ObjectStore
	mu      sync.Mutex
	objects map[string]memSkillObject
}

func newMemSkillObjectStore() *memSkillObjectStore {
	return &memSkillObjectStore{objects: make(map[string]memSkillObject)}
}

func objectMapKey(ref storage.ObjectRef) string {
	return ref.ProjectID() + "/" + ref.Bucket() + "/" + ref.Key()
}

func (m *memSkillObjectStore) Put(_ context.Context, ref storage.ObjectRef, body io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	b, err := io.ReadAll(body)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if len(opts.ChecksumSHA256) > 0 {
		sum := sha256.Sum256(b)
		if !bytes.Equal(sum[:], opts.ChecksumSHA256) {
			return storage.ObjectInfo{}, errors.New("checksum mismatch on put")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[objectMapKey(ref)] = memSkillObject{data: b, contentType: opts.ContentType}
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(b)), ContentType: opts.ContentType}, nil
}

func (m *memSkillObjectStore) Get(_ context.Context, ref storage.ObjectRef, _ *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[objectMapKey(ref)]
	if !ok {
		return nil, storage.ObjectInfo{}, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(obj.data)), storage.ObjectInfo{
		Key: ref.Key(), Size: int64(len(obj.data)), ContentType: obj.contentType,
	}, nil
}

func (m *memSkillObjectStore) Stat(_ context.Context, ref storage.ObjectRef) (storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[objectMapKey(ref)]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(obj.data)), ContentType: obj.contentType}, nil
}

func (m *memSkillObjectStore) Delete(_ context.Context, ref storage.ObjectRef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, objectMapKey(ref))
	return nil
}

func (m *memSkillObjectStore) Capabilities() storage.Capabilities {
	return storage.Capabilities{ChecksumSHA256: true}
}

func TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity(t *testing.T) {
	pool := newSkillsTestPool(t)
	store := newMemSkillObjectStore()
	repo := NewSkillsRepo(pool).WithObjectStore(store)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: "1"}), 30*time.Second)
	defer cancel()

	created, err := repo.Create(ctx, "1", skills.Skill{
		AuthorID:     1,
		Name:         "package-skill",
		Description:  "package lifecycle test",
		Instructions: "Base instructions",
		VersionDetails: &skills.SkillVersion{
			Frontmatter: map[string]any{"disable-model-invocation": true, "argument-hint": "<target>"},
			RunSettings: map[string]any{"ignore_project_context": true},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	baseVerID := created.VersionDetails.ID

	entry, err := repo.PutVersionFile(ctx, "1", created.ID, baseVerID, "references/guide.md", []byte("# Guide v1\n"))
	if err != nil {
		t.Fatalf("PutVersionFile: %v", err)
	}
	if entry.Path != "references/guide.md" || entry.SHA256 == "" || !entry.IsText {
		t.Fatalf("unexpected entry: %+v", entry)
	}

	// Verify manifest_sha256 persisted and returned on Get.
	fetched, err := repo.Get(ctx, "1", created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if fetched.VersionDetails.ManifestSHA256 == "" || len(fetched.VersionDetails.Files) != 1 {
		t.Fatalf("expected manifest_sha256 & 1 file, got %+v", fetched.VersionDetails)
	}

	// Clone into named version v2 -> shares ref_count=2 on the blob.
	v2, err := repo.CreateVersion(ctx, "1", created.ID, skills.VersionCreateInput{AuthorID: 1, Name: "v2"})
	if err != nil {
		t.Fatalf("CreateVersion: %v", err)
	}
	v2Files, err := repo.ListVersionFiles(ctx, "1", created.ID, v2.VersionDetails.ID)
	if err != nil || len(v2Files) != 1 || v2Files[0].SHA256 != entry.SHA256 {
		t.Fatalf("cloned files mismatch: %+v err=%v", v2Files, err)
	}

	var refCount int
	if err := pool.QueryRow(ctx, "SELECT ref_count FROM p_1.skill_file_content_refs WHERE project_id = '1' AND sha256 = $1", entry.SHA256).Scan(&refCount); err != nil {
		t.Fatalf("query ref_count: %v", err)
	}
	if refCount != 2 {
		t.Fatalf("ref_count = %d, want 2", refCount)
	}

	// Delete file in v2 -> ref_count drops to 1; base still reads intact.
	if err := repo.DeleteVersionFile(ctx, "1", created.ID, v2.VersionDetails.ID, "references/guide.md"); err != nil {
		t.Fatalf("DeleteVersionFile: %v", err)
	}
	_, gotBytes, err := repo.GetVersionFile(ctx, "1", created.ID, baseVerID, "references/guide.md")
	if err != nil || string(gotBytes) != "# Guide v1\n" {
		t.Fatalf("GetVersionFile base: %q err=%v", string(gotBytes), err)
	}

	// Rename file on base version.
	renamed, err := repo.RenameVersionFile(ctx, "1", created.ID, baseVerID, "references/guide.md", "references/handbook.md")
	if err != nil || renamed.Path != "references/handbook.md" {
		t.Fatalf("RenameVersionFile: %+v err=%v", renamed, err)
	}

	// Corrupt stored bytes -> GetVersionFile must fail closed with 503.
	ref, _ := storage.NewObjectRef("1", skills.SkillFilesBucket, entry.SHA256)
	store.mu.Lock()
	store.objects[objectMapKey(ref)] = memSkillObject{data: []byte("corrupt!"), contentType: "text/markdown"}
	store.mu.Unlock()
	if _, _, corruptErr := repo.GetVersionFile(ctx, "1", created.ID, baseVerID, "references/handbook.md"); corruptErr == nil {
		t.Fatal("expected checksum mismatch error")
	} else {
		var ae *apierr.APIError
		if !errors.As(corruptErr, &ae) || ae.Status != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for corrupt blob, got %v", corruptErr)
		}
	}

	// Missing blob -> 410 Gone.
	_ = store.Delete(ctx, ref)
	if _, _, goneErr := repo.GetVersionFile(ctx, "1", created.ID, baseVerID, "references/handbook.md"); goneErr == nil {
		t.Fatal("expected missing blob error")
	} else {
		var ae *apierr.APIError
		if !errors.As(goneErr, &ae) || ae.Status != http.StatusGone {
			t.Fatalf("expected 410 for missing blob, got %v", goneErr)
		}
	}

	// Restore original blob and test Export + Restore + Delete + Sweep.
	sum := sha256.Sum256([]byte("# Guide v1\n"))
	_, _ = store.Put(ctx, ref, bytes.NewReader([]byte("# Guide v1\n")), storage.PutOptions{ChecksumSHA256: sum[:]})

	if err := repo.DeleteVersionFile(ctx, "1", created.ID, baseVerID, "references/handbook.md"); err != nil {
		t.Fatalf("DeleteVersionFile base: %v", err)
	}
	swept, err := repo.SweepOrphanSkillFiles(ctx, "1", 0, false)
	if err != nil || len(swept.Deleted) != 1 || swept.Deleted[0] != entry.SHA256 {
		t.Fatalf("SweepOrphanSkillFiles got %+v err=%v", swept, err)
	}
	if _, statErr := store.Stat(ctx, ref); !errors.Is(statErr, storage.ErrNotFound) {
		t.Fatalf("expected swept blob deleted from store, got %v", statErr)
	}

	// Atomic ImportPluginPackages writes skills + files together.
	f1, _ := skills.BuildSkillFileEntry("scripts/check.py", []byte("print(1)\n"))
	pluginSkills, err := repo.ImportPluginPackages(ctx, "1", 1, []skills.SkillPackageImport{
		{
			Name:           "plugin-one",
			Description:    "one",
			Instructions:   "Run check.py",
			Files:          []skills.SkillPackageFileData{f1},
			ManifestSHA256: skills.ComputeManifestSHA256([]skills.SkillFileEntry{f1.Entry}),
		},
		{
			Name:         "plugin-two",
			Description:  "two",
			Instructions: "Cmd skill",
			Frontmatter:  map[string]any{"user-invocable": true, "argument-hint": "<id>"},
		},
	})
	if err != nil || len(pluginSkills) != 2 {
		t.Fatalf("ImportPluginPackages: %d err=%v", len(pluginSkills), err)
	}
	exp, err := repo.ExportVersionPackage(ctx, "1", pluginSkills[0].ID, "")
	if err != nil || len(exp.Files) != 1 || hex.EncodeToString(sha256.New().Sum(nil)) == "" {
		t.Fatalf("ExportVersionPackage: %+v err=%v", exp, err)
	}
}
