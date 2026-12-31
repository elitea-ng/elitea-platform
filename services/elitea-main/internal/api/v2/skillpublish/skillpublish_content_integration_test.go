package skillpublish_test

// A copy of a skill version carries the whole version: the package files, the
// run settings, the front matter and the icon, not only the instructions and the
// tags (#4958, #4959). The cases here run the workflow of the user: publish,
// Add to Agent, unpublish, publish again, against a real PostgreSQL and a store
// that holds the blobs under the key space of each project.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skillpublish"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	// runSettingsJSON is the run setting of issue 4959.
	runSettingsJSON = `{"ignore_project_context": true}`
	// frontmatterJSON is a front matter object that the copy must keep.
	frontmatterJSON = `{"license": "MIT"}`
	// tooManyFiles is one more than a package may hold.
	tooManyFiles = skills.MaxPackageFiles + 1
)

// memBlobs is an object store in memory. It keeps each blob under the key
// space of its project, as the real stores do.
type memBlobs struct {
	storage.ObjectStore
	mu    sync.Mutex
	items map[string][]byte
}

func newMemBlobs() *memBlobs { return &memBlobs{items: map[string][]byte{}} }

func blobKey(ref storage.ObjectRef) string {
	return ref.ProjectID() + "/" + ref.Bucket() + "/" + ref.Key()
}

func (m *memBlobs) Put(_ context.Context, ref storage.ObjectRef, body io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if len(opts.ChecksumSHA256) > 0 {
		sum := sha256.Sum256(data)
		if !bytes.Equal(sum[:], opts.ChecksumSHA256) {
			return storage.ObjectInfo{}, fmt.Errorf("checksum mismatch")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[blobKey(ref)] = data
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(data))}, nil
}

func (m *memBlobs) Get(_ context.Context, ref storage.ObjectRef, _ *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.items[blobKey(ref)]
	if !ok {
		return nil, storage.ObjectInfo{}, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), storage.ObjectInfo{Key: ref.Key(), Size: int64(len(data))}, nil
}

func (m *memBlobs) Stat(_ context.Context, ref storage.ObjectRef) (storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.items[blobKey(ref)]
	if !ok {
		return storage.ObjectInfo{}, storage.ErrNotFound
	}
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(data))}, nil
}

func (m *memBlobs) has(project objectids.ProjectID, sha string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.items[project.String()+"/"+skills.SkillFilesBucket+"/"+sha]
	return ok
}

// packageFile is one file of a seeded package.
type packageFile struct {
	path string
	data []byte
}

func shaOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// seedPackage gives a version two settings, its package files, and the blobs of
// the files in the store of the project, as an import of a ZIP does.
func seedPackage(t *testing.T, pool *pgxpool.Pool, store *memBlobs, project objectids.ProjectID, versionID objectids.SkillVersionID, files []packageFile) {
	t.Helper()
	ctx := context.Background()
	schema := schemaOf(project)
	entries := make([]skills.SkillFileEntry, 0, len(files))
	for _, file := range files {
		sha := shaOf(file.data)
		ref, err := storage.NewObjectRef(project.String(), skills.SkillFilesBucket, sha)
		if err != nil {
			t.Fatalf("ref: %v", err)
		}
		if _, err := store.Put(ctx, ref, bytes.NewReader(file.data), storage.PutOptions{}); err != nil {
			t.Fatalf("seed blob: %v", err)
		}
		if _, err := pool.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %q.skill_version_files (skill_version_id, path, path_lower, size_bytes, sha256, content_type, is_text)
			VALUES ($1, $2::varchar, lower($2::varchar), $3, $4, 'text/plain', true)`, schema), versionID, file.path, int64(len(file.data)), sha); err != nil {
			t.Fatalf("seed file row: %v", err)
		}
		if _, err := pool.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %q.skill_file_content_refs (project_id, sha256, ref_count) VALUES ($1, $2, 1)
			ON CONFLICT (project_id, sha256) DO UPDATE SET ref_count = %q.skill_file_content_refs.ref_count + 1`, schema, schema), project, sha); err != nil {
			t.Fatalf("seed content ref: %v", err)
		}
		entries = append(entries, skills.SkillFileEntry{Path: file.path, Size: int64(len(file.data)), SHA256: sha, IsText: true})
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		UPDATE %q.skill_versions SET run_settings = $2::jsonb, frontmatter_json = $3::jsonb, manifest_sha256 = $4 WHERE id = $1`, schema),
		versionID, runSettingsJSON, frontmatterJSON, skills.ComputeManifestSHA256(entries)); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
}

// versionContent is what a version holds beyond its instructions.
type versionContent struct {
	runSettings, frontmatter, manifest string
	icon                               string
	files                              map[string]string // path -> sha256
}

func readContent(t *testing.T, pool *pgxpool.Pool, schema string, versionID objectids.SkillVersionID) versionContent {
	t.Helper()
	ctx := context.Background()
	var got versionContent
	var runSettings, frontmatter, manifest, icon *string
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT run_settings::text, frontmatter_json::text, manifest_sha256, meta->'icon_meta'->>'url'
		FROM %q.skill_versions WHERE id = $1`, schema), versionID).Scan(&runSettings, &frontmatter, &manifest, &icon); err != nil {
		t.Fatalf("read version %s of %s: %v", versionID, schema, err)
	}
	for target, source := range map[*string]*string{&got.runSettings: runSettings, &got.frontmatter: frontmatter, &got.manifest: manifest, &got.icon: icon} {
		if source != nil {
			*target = *source
		}
	}
	got.files = map[string]string{}
	rows, err := pool.Query(ctx, fmt.Sprintf(`SELECT path, sha256 FROM %q.skill_version_files WHERE skill_version_id = $1`, schema), versionID)
	if err != nil {
		t.Fatalf("read files: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var path, sha string
		if err := rows.Scan(&path, &sha); err != nil {
			t.Fatalf("scan file: %v", err)
		}
		got.files[path] = sha
	}
	return got
}

func refCount(t *testing.T, pool *pgxpool.Pool, schema string, project objectids.ProjectID, sha string) int {
	t.Helper()
	var count int
	err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT COALESCE(SUM(ref_count), 0) FROM %q.skill_file_content_refs WHERE project_id = $1 AND sha256 = $2`, schema),
		project, sha).Scan(&count)
	if err != nil {
		t.Fatalf("read ref count: %v", err)
	}
	return count
}

var packageFor4958 = []packageFile{
	{path: "references/guide.md", data: []byte("# Guide\nRead this first.\n")},
	{path: "scripts/run.py", data: []byte("print('run')\n")},
}

// wantContent checks one version against the source package.
func wantContent(t *testing.T, label string, got versionContent, source versionContent) {
	t.Helper()
	if len(got.files) != len(source.files) {
		t.Errorf("%s: files = %v, want %v", label, got.files, source.files)
	}
	for path, sha := range source.files {
		if got.files[path] != sha {
			t.Errorf("%s: file %q has sha %q, want %q", label, path, got.files[path], sha)
		}
	}
	if got.runSettings == "" {
		t.Errorf("%s: run_settings is empty, want the run settings of the source", label)
	}
	if got.frontmatter == "" {
		t.Errorf("%s: frontmatter_json is empty, want the front matter of the source", label)
	}
	if got.manifest != source.manifest {
		t.Errorf("%s: manifest_sha256 = %q, want %q", label, got.manifest, source.manifest)
	}
	if got.icon != source.icon || got.icon == "" {
		t.Errorf("%s: icon url = %q, want %q", label, got.icon, source.icon)
	}
}

// TestPublishAndAddToAgentCarryFilesAndRunSettings is the workflow of #4958 and
// #4959: publish a skill that has package files and a run setting, add it to an
// agent from the catalog, unpublish it and publish it again.
func TestPublishAndAddToAgentCarryFilesAndRunSettings(t *testing.T) {
	pool := newSkillPublishPool(t)
	store := newMemBlobs()
	router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(store))

	skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
	seedPackage(t, pool, store, userProjectID, versionID, packageFor4958)
	source := readContent(t, pool, userSchema, versionID)
	if len(source.files) != len(packageFor4958) {
		t.Fatalf("seed: source files = %v", source.files)
	}

	publish := func(name string, from objectids.SkillVersionID) (objectids.SkillVersionID, objectids.SkillVersionID, objectids.SkillID) {
		recorder := do(t, router, http.MethodPost,
			fmt.Sprintf("/elitea_core/publish_skill/prompt_lib/%s/%s/%s", userProject, skillID, from),
			map[string]any{"version_name": name})
		if recorder.Code != http.StatusOK {
			t.Fatalf("publish %s status = %d (body %s)", name, recorder.Code, recorder.Body.String())
		}
		body := decode(t, recorder)
		return idField[objectids.SkillVersionID](t, body, "source_version_id"),
			idField[objectids.SkillVersionID](t, body, "public_version_id"),
			idField[objectids.SkillID](t, body, "public_skill_id")
	}
	snapshotID, publicVersionID, publicSkillID := publish("v1", versionID)

	// Publish: the snapshot in the source project and the version in the catalog.
	wantContent(t, "source snapshot", readContent(t, pool, userSchema, snapshotID), source)
	catalog := readContent(t, pool, publicSchema, publicVersionID)
	wantContent(t, "catalog version", catalog, source)
	for _, file := range packageFor4958 {
		if !store.has(publicProjectID, shaOf(file.data)) {
			t.Errorf("the blob of %q is not in the key space of the catalog project", file.path)
		}
		if got := refCount(t, pool, publicSchema, publicProjectID, shaOf(file.data)); got != 1 {
			t.Errorf("catalog ref count of %q = %d, want 1", file.path, got)
		}
		// The snapshot shares the blob with the draft: two rows name it.
		if got := refCount(t, pool, userSchema, userProjectID, shaOf(file.data)); got != 2 {
			t.Errorf("source ref count of %q = %d, want 2 (the draft and the snapshot)", file.path, got)
		}
	}

	// Add to Agent: the copy in another project.
	dbtest.On(pool).CreateProject(t, consumerProjectID, "consumer")
	agent := seedAgent(t, pool, consumerProjectID, "alpha")
	recorder := do(t, router, http.MethodPost, "/elitea_core/attach_public_skill/prompt_lib/"+consumerProject, map[string]any{
		"public_skill_id": publicSkillID, "public_version_id": publicVersionID,
		"agent_version_ids": []objectids.ApplicationVersionID{agent},
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("attach status = %d (body %s)", recorder.Code, recorder.Body.String())
	}
	attached := decode(t, recorder)
	copyID := idField[objectids.SkillVersionID](t, attached, "skill_version_id")
	wantContent(t, "copy made by Add to Agent", readContent(t, pool, consumerSchema, copyID), source)
	for _, file := range packageFor4958 {
		if !store.has(consumerProjectID, shaOf(file.data)) {
			t.Errorf("the blob of %q is not in the key space of the consuming project", file.path)
		}
		if got := refCount(t, pool, consumerSchema, consumerProjectID, shaOf(file.data)); got != 1 {
			t.Errorf("consumer ref count of %q = %d, want 1", file.path, got)
		}
	}

	// Unpublish: the catalog version goes, and its blob counts go with it.
	recorder = do(t, router, http.MethodPost,
		fmt.Sprintf("/elitea_core/unpublish_skill/prompt_lib/%s/%s/%s", userProject, skillID, snapshotID), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("unpublish status = %d (body %s)", recorder.Code, recorder.Body.String())
	}
	for _, file := range packageFor4958 {
		if got := refCount(t, pool, publicSchema, publicProjectID, shaOf(file.data)); got != 0 {
			t.Errorf("after unpublish the catalog ref count of %q = %d, want 0", file.path, got)
		}
	}

	// Publish again, from the version that unpublish made a draft: the files and
	// the settings are still there to carry.
	_, again, _ := publish("v2", snapshotID)
	wantContent(t, "catalog version after publish again", readContent(t, pool, publicSchema, again), source)
}

// TestPublishRefusesAPackageThatCannotBeCopied: a version with files is not
// published without them. The request answers why, and writes no row.
func TestPublishRefusesAPackageThatCannotBeCopied(t *testing.T) {
	cases := []struct {
		name       string
		withStore  bool
		dropBlobs  bool
		extraFiles int
		wantStatus int
	}{
		// A file that cannot be read cannot be checked for secrets, so the gate stops the publish (400).
		{name: "no object store", withStore: false, wantStatus: http.StatusBadRequest},
		{name: "a stored file is gone", withStore: true, dropBlobs: true, wantStatus: http.StatusBadRequest},
		{name: "a package over the file limit", withStore: true, extraFiles: tooManyFiles, wantStatus: http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := newSkillPublishPool(t)
			store := newMemBlobs()
			handler := skillpublish.NewHandler(pool)
			if tc.withStore {
				handler = handler.WithObjectStore(store)
			}
			router := newRouter(handler)
			skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
			files := append([]packageFile{}, packageFor4958...)
			for i := 0; i < tc.extraFiles; i++ {
				files = append(files, packageFile{path: fmt.Sprintf("extra/file-%03d.txt", i), data: []byte(fmt.Sprintf("file %d", i))})
			}
			seedPackage(t, pool, store, userProjectID, versionID, files)
			if tc.dropBlobs {
				store.mu.Lock()
				store.items = map[string][]byte{}
				store.mu.Unlock()
			}

			recorder := do(t, router, http.MethodPost,
				fmt.Sprintf("/elitea_core/publish_skill/prompt_lib/%s/%s/%s", userProject, skillID, versionID),
				map[string]any{"version_name": "v1"})
			if recorder.Code != tc.wantStatus {
				t.Fatalf("publish status = %d, want %d (body %s)", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			if count := countRows(t, pool, fmt.Sprintf(`SELECT COUNT(*) FROM %s.skill_versions WHERE status = 'published'`, publicSchema)); count != 0 {
				t.Errorf("a refused publish left %d catalog versions", count)
			}
			if count := countRows(t, pool, fmt.Sprintf(`SELECT COUNT(*) FROM %s.skill_versions WHERE skill_id = $1`, userSchema), skillID); count != 1 {
				t.Errorf("a refused publish left %d source versions, want 1", count)
			}
		})
	}
}

// TestExportForkCarriesTheRunSettingsAndFrontMatter: the JSON fork payload names
// the two columns, so a fork keeps them. The files travel in the ZIP export.
func TestExportForkCarriesTheRunSettingsAndFrontMatter(t *testing.T) {
	pool := newSkillPublishPool(t)
	store := newMemBlobs()
	router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(store))
	skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
	seedPackage(t, pool, store, userProjectID, versionID, packageFor4958)

	recorder := do(t, router, http.MethodGet,
		fmt.Sprintf("/elitea_core/skill_export_fork/prompt_lib/%s/%s/%s", userProject, skillID, versionID), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("export status = %d (body %s)", recorder.Code, recorder.Body.String())
	}
	exported, _ := decode(t, recorder)["skills"].([]any)
	versions, _ := exported[0].(map[string]any)["versions"].([]any)
	version, _ := versions[0].(map[string]any)
	runSettings, _ := version["run_settings"].(map[string]any)
	if runSettings["ignore_project_context"] != true {
		t.Errorf("fork payload run_settings = %v, want ignore_project_context true", version["run_settings"])
	}
	if frontmatter, _ := version["frontmatter_json"].(map[string]any); frontmatter["license"] != "MIT" {
		t.Errorf("fork payload frontmatter_json = %v, want the front matter of the source", version["frontmatter_json"])
	}
}
