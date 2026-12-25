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

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: "00000000-0000-0000-0000-000000000001"}), 30*time.Second)
	defer cancel()

	created, err := repo.Create(ctx, skillsProject, skills.Skill{
		AuthorID:     objectids.UserIDFromTestNumber(1),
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

	entry, err := repo.PutVersionFile(ctx, skillsProject, created.ID, baseVerID, "references/guide.md", []byte("# Guide v1\n"))
	if err != nil {
		t.Fatalf("PutVersionFile: %v", err)
	}
	if entry.Path != "references/guide.md" || entry.SHA256 == "" || !entry.IsText {
		t.Fatalf("unexpected entry: %+v", entry)
	}

	// Verify manifest_sha256 persisted and returned on Get.
	fetched, err := repo.Get(ctx, skillsProject, created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if fetched.VersionDetails.ManifestSHA256 == "" || len(fetched.VersionDetails.Files) != 1 {
		t.Fatalf("expected manifest_sha256 & 1 file, got %+v", fetched.VersionDetails)
	}

	// Clone into named version v2 -> shares ref_count=2 on the blob.
	v2, err := repo.CreateVersion(ctx, skillsProject, created.ID, skills.VersionCreateInput{AuthorID: objectids.UserIDFromTestNumber(1), Name: "v2"})
	if err != nil {
		t.Fatalf("CreateVersion: %v", err)
	}
	v2Files, err := repo.ListVersionFiles(ctx, skillsProject, created.ID, v2.VersionDetails.ID)
	if err != nil || len(v2Files) != 1 || v2Files[0].SHA256 != entry.SHA256 {
		t.Fatalf("cloned files mismatch: %+v err=%v", v2Files, err)
	}

	var refCount int
	if err := pool.QueryRow(ctx, "SELECT ref_count FROM p_00000000000000000000000000000001.skill_file_content_refs WHERE project_id = '00000000-0000-0000-0000-000000000001' AND sha256 = $1", entry.SHA256).Scan(&refCount); err != nil {
		t.Fatalf("query ref_count: %v", err)
	}
	if refCount != 2 {
		t.Fatalf("ref_count = %d, want 2", refCount)
	}

	// Delete file in v2 -> ref_count drops to 1; base still reads intact.
	if err := repo.DeleteVersionFile(ctx, skillsProject, created.ID, v2.VersionDetails.ID, "references/guide.md"); err != nil {
		t.Fatalf("DeleteVersionFile: %v", err)
	}
	_, gotBytes, err := repo.GetVersionFile(ctx, skillsProject, created.ID, baseVerID, "references/guide.md")
	if err != nil || string(gotBytes) != "# Guide v1\n" {
		t.Fatalf("GetVersionFile base: %q err=%v", string(gotBytes), err)
	}

	// Rename file on base version.
	renamed, err := repo.RenameVersionFile(ctx, skillsProject, created.ID, baseVerID, "references/guide.md", "references/handbook.md")
	if err != nil || renamed.Path != "references/handbook.md" {
		t.Fatalf("RenameVersionFile: %+v err=%v", renamed, err)
	}

	// Corrupt stored bytes -> GetVersionFile must fail closed with 503.
	ref, _ := storage.NewObjectRef(skillsProject, skills.SkillFilesBucket, entry.SHA256)
	store.mu.Lock()
	store.objects[objectMapKey(ref)] = memSkillObject{data: []byte("corrupt!"), contentType: "text/markdown"}
	store.mu.Unlock()
	if _, _, corruptErr := repo.GetVersionFile(ctx, skillsProject, created.ID, baseVerID, "references/handbook.md"); corruptErr == nil {
		t.Fatal("expected checksum mismatch error")
	} else {
		var ae *apierr.APIError
		if !errors.As(corruptErr, &ae) || ae.Status != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for corrupt blob, got %v", corruptErr)
		}
	}

	// Missing blob -> 410 Gone.
	_ = store.Delete(ctx, ref)
	if _, _, goneErr := repo.GetVersionFile(ctx, skillsProject, created.ID, baseVerID, "references/handbook.md"); goneErr == nil {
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

	if err := repo.DeleteVersionFile(ctx, skillsProject, created.ID, baseVerID, "references/handbook.md"); err != nil {
		t.Fatalf("DeleteVersionFile base: %v", err)
	}
	swept, err := repo.SweepOrphanSkillFiles(ctx, skillsProject, 0, false)
	if err != nil || len(swept.Deleted) != 1 || swept.Deleted[0] != entry.SHA256 {
		t.Fatalf("SweepOrphanSkillFiles got %+v err=%v", swept, err)
	}
	if _, statErr := store.Stat(ctx, ref); !errors.Is(statErr, storage.ErrNotFound) {
		t.Fatalf("expected swept blob deleted from store, got %v", statErr)
	}

	// Atomic ImportPluginPackages writes skills + files together.
	f1, _ := skills.BuildSkillFileEntry("scripts/check.py", []byte("print(1)\n"))
	pluginSkills, err := repo.ImportPluginPackages(ctx, skillsProject, objectids.UserIDFromTestNumber(1), []skills.SkillPackageImport{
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
	exp, err := repo.ExportVersionPackage(ctx, skillsProject, pluginSkills[0].ID, "")
	if err != nil || len(exp.Files) != 1 || hex.EncodeToString(sha256.New().Sum(nil)) == "" {
		t.Fatalf("ExportVersionPackage: %+v err=%v", exp, err)
	}
}

// TestSkillsRepoPostgres_NewVersionWithInstructionsKeepsBasePackageFiles is
// #4389: the web form sends the instructions on screen, and a version created
// that way used to start with no package files. It keeps every file, the
// frontmatter and the run settings of its base.
func TestSkillsRepoPostgres_NewVersionWithInstructionsKeepsBasePackageFiles(t *testing.T) {
	pool := newSkillsTestPool(t)
	repo := NewSkillsRepo(pool).WithObjectStore(newMemSkillObjectStore())
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: "00000000-0000-0000-0000-000000000001"}), 30*time.Second)
	defer cancel()

	created, err := repo.Create(ctx, skillsProject, skills.Skill{
		AuthorID: objectids.UserIDFromTestNumber(1), Name: "keeps-files", Description: "keeps files", Instructions: "Base instructions",
		VersionDetails: &skills.SkillVersion{RunSettings: map[string]any{"ignore_project_context": true}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	baseID := created.VersionDetails.ID
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_versions SET meta = '{"icon_meta": {"name": "i.png", "url": "/icons/i.png"}}'::jsonb WHERE id = $1`, baseID); err != nil {
		t.Fatalf("set icon: %v", err)
	}
	for path, body := range map[string]string{"references/rules.md": "# Rules\n", "scripts/calc.py": "print(1)\n"} {
		if _, err := repo.PutVersionFile(ctx, skillsProject, created.ID, baseID, path, []byte(body)); err != nil {
			t.Fatalf("PutVersionFile %s: %v", path, err)
		}
	}

	v2, err := repo.CreateVersion(ctx, skillsProject, created.ID, skills.VersionCreateInput{
		AuthorID: objectids.UserIDFromTestNumber(1), Name: "v2", Instructions: "Edited instructions",
	})
	if err != nil {
		t.Fatalf("CreateVersion: %v", err)
	}
	files, err := repo.ListVersionFiles(ctx, skillsProject, created.ID, v2.VersionDetails.ID)
	if err != nil {
		t.Fatalf("ListVersionFiles: %v", err)
	}
	if len(files) != 2 || files[0].Path != "references/rules.md" || files[1].Path != "scripts/calc.py" {
		t.Fatalf("new version files = %+v, want both base files", files)
	}
	if v2.VersionDetails.ParentVersionID != "" {
		t.Errorf("parent_version_id = %q, want empty: the content was not cloned", v2.VersionDetails.ParentVersionID)
	}
	baseNow, err := repo.Get(ctx, skillsProject, created.ID)
	if err != nil || baseNow.VersionDetails.ManifestSHA256 == "" || v2.VersionDetails.ManifestSHA256 != baseNow.VersionDetails.ManifestSHA256 {
		t.Errorf("manifest sha: new %q, base %q (err %v)", v2.VersionDetails.ManifestSHA256, baseNow.VersionDetails.ManifestSHA256, err)
	}
	if icon, _ := v2.VersionDetails.Meta["icon_meta"].(map[string]any); icon["url"] != "/icons/i.png" {
		t.Errorf("meta = %v, want the base's icon", v2.VersionDetails.Meta)
	}
	if v2.Instructions != "Edited instructions" {
		t.Errorf("instructions = %q, want the supplied ones", v2.Instructions)
	}
	if v2.VersionDetails.RunSettings["ignore_project_context"] != true {
		t.Errorf("run settings = %v, want the base's", v2.VersionDetails.RunSettings)
	}
}

func TestSkillsRepoPostgres_CrossSkillSourceVersionAndVersionLifecycleRefs(t *testing.T) {
	pool := newSkillsTestPool(t)
	store := newMemSkillObjectStore()
	repo := NewSkillsRepo(pool).WithObjectStore(store)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: "00000000-0000-0000-0000-000000000001"}), 30*time.Second)
	defer cancel()

	skillA, err := repo.Create(ctx, skillsProject, skills.Skill{
		AuthorID:     objectids.UserIDFromTestNumber(1),
		Name:         "source-skill-a",
		Description:  "A",
		Instructions: "A base",
	})
	if err != nil {
		t.Fatalf("Create A: %v", err)
	}
	skillB, err := repo.Create(ctx, skillsProject, skills.Skill{
		AuthorID:     objectids.UserIDFromTestNumber(1),
		Name:         "target-skill-b",
		Description:  "B",
		Instructions: "B base",
	})
	if err != nil {
		t.Fatalf("Create B: %v", err)
	}
	verA := skillA.VersionDetails.ID
	secretEntry, err := repo.PutVersionFile(ctx, skillsProject, skillA.ID, verA, "references/secret.md", []byte("only-in-A\n"))
	if err != nil {
		t.Fatalf("PutVersionFile A: %v", err)
	}

	// Cross-skill source_version_id must fail closed whether instructions are empty or non-empty.
	for _, instr := range []string{"", "explicit override"} {
		_, crossErr := repo.CreateVersion(ctx, skillsProject, skillB.ID, skills.VersionCreateInput{
			Name:            "stolen-" + instr,
			AuthorID:        objectids.UserIDFromTestNumber(1),
			SourceVersionID: verA,
			Instructions:    instr,
		})
		if crossErr == nil {
			t.Fatalf("expected cross-skill CreateVersion with instructions=%q to fail", instr)
		}
		var ae *apierr.APIError
		if !errors.As(crossErr, &ae) || ae.Status != http.StatusNotFound {
			t.Fatalf("expected 404 NotFound for cross-skill source_version_id, got %v", crossErr)
		}
	}
	if bFiles, listErr := repo.ListVersionFiles(ctx, skillsProject, skillB.ID, skillB.VersionDetails.ID); listErr != nil || len(bFiles) != 0 {
		t.Fatalf("expected zero files on skill B, got %+v err=%v", bFiles, listErr)
	}

	// Same-skill clone -> RestoreVersion -> DeleteVersion -> Delete releases all ref counts cleanly.
	vA2, err := repo.CreateVersion(ctx, skillsProject, skillA.ID, skills.VersionCreateInput{
		Name:            "v2",
		AuthorID:        objectids.UserIDFromTestNumber(1),
		SourceVersionID: verA,
	})
	if err != nil {
		t.Fatalf("CreateVersion A v2: %v", err)
	}
	if _, err := repo.RestoreVersion(ctx, skillsProject, skillA.ID, verA); err != nil {
		t.Fatalf("RestoreVersion A: %v", err)
	}
	if err := repo.DeleteVersion(ctx, skillsProject, skillA.ID, vA2.VersionDetails.ID); err != nil {
		t.Fatalf("DeleteVersion A v2: %v", err)
	}
	if err := repo.Delete(ctx, skillsProject, skillA.ID); err != nil {
		t.Fatalf("Delete skill A: %v", err)
	}
	var refCount int
	if err := pool.QueryRow(ctx, "SELECT ref_count FROM p_00000000000000000000000000000001.skill_file_content_refs WHERE project_id = '00000000-0000-0000-0000-000000000001' AND sha256 = $1", secretEntry.SHA256).Scan(&refCount); err != nil {
		t.Fatalf("query ref_count after Delete: %v", err)
	}
	if refCount != 0 {
		t.Fatalf("expected ref_count=0 after Delete skill A, got %d", refCount)
	}
}
