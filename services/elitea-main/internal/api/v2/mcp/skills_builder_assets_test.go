package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	skillsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type memSkillFile struct {
	entry skillsapi.SkillFileEntry
	data  []byte
}

// memSkillsRepo implements skillsapi.Repository and skillsapi.PackageFileRepository
// in memory for Wave 7S unit tests (no Postgres required).
type memSkillsRepo struct {
	mu            sync.Mutex
	nextSkillID   int
	nextVerID     int
	skillsByID    map[string]skillsapi.Skill
	filesByVerID  map[string]map[string]memSkillFile // verID -> pathLower -> file
	putFailOn     string
	listErr       error
	listFailAfter int // if > 0, return listErr once listCalls > listFailAfter
	listCalls     int
	putCalls      int
	updateCalls   int
	createCalls   int
	// beforeWrite runs once, just before the next file write takes the lock:
	// a save made by someone else between the apply check and the write.
	beforeWrite     func()
	beforeWriteSkip int // writes that pass before the hook runs
}

func newMemSkillsRepo() *memSkillsRepo {
	return &memSkillsRepo{
		nextSkillID:  100,
		nextVerID:    200,
		skillsByID:   make(map[string]skillsapi.Skill),
		filesByVerID: make(map[string]map[string]memSkillFile),
	}
}

func (r *memSkillsRepo) seedSkill(id, verID, name, desc, instructions, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if status == "" {
		status = "draft"
	}
	v := skillsapi.SkillVersion{
		ID:           verID,
		Name:         "base",
		Instructions: instructions,
		Status:       status,
		Tags:         []string{"ops"},
		Meta:         map[string]any{"owner": "team"},
		RunSettings:  map[string]any{"timeout_seconds": 30},
	}
	r.skillsByID[id] = skillsapi.Skill{
		ID:               id,
		ProjectID:        guidText(7),
		Name:             name,
		Description:      desc,
		Instructions:     instructions,
		Tags:             []string{"ops"},
		DefaultVersionID: verID,
		VersionDetails:   &v,
	}
	r.filesByVerID[verID] = make(map[string]memSkillFile)
}

func (r *memSkillsRepo) seedFile(verID, path string, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	built, err := skillsapi.BuildSkillFileEntry(path, data)
	if err != nil {
		panic(err)
	}
	if r.filesByVerID[verID] == nil {
		r.filesByVerID[verID] = make(map[string]memSkillFile)
	}
	r.filesByVerID[verID][built.Entry.PathLower] = memSkillFile{entry: built.Entry, data: append([]byte(nil), data...)}
	r.recomputeLocked(verID)
}

func (r *memSkillsRepo) recomputeLocked(verID string) {
	entries := r.listLocked(verID)
	manifest := skillsapi.ComputeManifestSHA256(entries)
	for id, sk := range r.skillsByID {
		if sk.VersionDetails != nil && sk.VersionDetails.ID == verID {
			cp := *sk.VersionDetails
			cp.ManifestSHA256 = manifest
			sk.VersionDetails = &cp
			r.skillsByID[id] = sk
		}
	}
}

func (r *memSkillsRepo) listLocked(verID string) []skillsapi.SkillFileEntry {
	m := r.filesByVerID[verID]
	out := make([]skillsapi.SkillFileEntry, 0, len(m))
	for _, f := range m {
		out = append(out, f.entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// concurrentWrite runs the one-shot hook; call it before taking r.mu.
func (r *memSkillsRepo) concurrentWrite() {
	r.mu.Lock()
	hook := r.beforeWrite
	if r.beforeWriteSkip > 0 {
		r.beforeWriteSkip--
		hook = nil
	} else {
		r.beforeWrite = nil
	}
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// checkManifestLocked mirrors the repository: compare under the version lock.
func (r *memSkillsRepo) checkManifestLocked(ctx context.Context, verID string) error {
	expected, guarded := skillsapi.ExpectedManifest(ctx)
	if !guarded {
		return nil
	}
	return skillsapi.CheckExpectedManifest(expected, r.listLocked(verID))
}

func (r *memSkillsRepo) checkDraftLocked(skillID, verID string) error {
	sk, ok := r.skillsByID[skillID]
	if !ok || sk.VersionDetails == nil || sk.VersionDetails.ID != verID {
		return apierr.NotFound("skill version not found")
	}
	switch sk.VersionDetails.Status {
	case "published":
		return apierr.Conflict("Unpublish first. Cannot modify files of a published version.")
	case "embedded":
		return apierr.Conflict("Cannot modify files of an embedded version.")
	}
	return nil
}

func (r *memSkillsRepo) List(_ context.Context, _ string, _ skillsapi.ListParams) (skillsapi.ListResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := make([]skillsapi.Skill, 0, len(r.skillsByID))
	for _, sk := range r.skillsByID {
		items = append(items, sk)
	}
	return skillsapi.ListResponse{Items: items, Total: len(items)}, nil
}

func (r *memSkillsRepo) AttachSkill(context.Context, string, string, skillsapi.SkillRelation) (skillsapi.SkillAttachment, error) {
	return skillsapi.SkillAttachment{}, nil
}
func (r *memSkillsRepo) DetachSkill(context.Context, string, string, skillsapi.SkillRelation) error {
	return nil
}

func (r *memSkillsRepo) Get(_ context.Context, _, skillID string) (skillsapi.Skill, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sk, ok := r.skillsByID[skillID]
	if !ok {
		return skillsapi.Skill{}, apierr.NotFound("skill not found")
	}
	return sk, nil
}

func (r *memSkillsRepo) GetVersion(_ context.Context, _, skillID, versionID string) (skillsapi.Skill, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sk, ok := r.skillsByID[skillID]
	if !ok || sk.VersionDetails == nil || sk.VersionDetails.ID != versionID {
		return skillsapi.Skill{}, apierr.NotFound("skill version not found")
	}
	return sk, nil
}

func (r *memSkillsRepo) GetByName(context.Context, string, string) (skillsapi.Skill, bool, error) {
	return skillsapi.Skill{}, false, nil
}

func (r *memSkillsRepo) Create(_ context.Context, projectID string, skill skillsapi.Skill) (skillsapi.Skill, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.createCalls++
	r.nextSkillID++
	r.nextVerID++
	id := guidText(uint64(r.nextSkillID))
	vid := guidText(uint64(r.nextVerID))
	v := skillsapi.SkillVersion{
		ID:           vid,
		Name:         "base",
		Instructions: skill.Instructions,
		Tags:         skill.Tags,
		Status:       "draft",
	}
	created := skillsapi.Skill{
		ID:               id,
		ProjectID:        projectID,
		Name:             skill.Name,
		Description:      skill.Description,
		Instructions:     skill.Instructions,
		Tags:             skill.Tags,
		DefaultVersionID: vid,
		VersionDetails:   &v,
	}
	r.skillsByID[id] = created
	r.filesByVerID[vid] = make(map[string]memSkillFile)
	return created, nil
}

func (r *memSkillsRepo) Update(_ context.Context, _, skillID string, skill skillsapi.Skill) (skillsapi.Skill, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateCalls++
	sk, ok := r.skillsByID[skillID]
	if !ok {
		return skillsapi.Skill{}, apierr.NotFound("skill not found")
	}
	sk.Name = skill.Name
	sk.Description = skill.Description
	if !skill.MetadataOnly && skill.VersionDetails != nil {
		cp := *skill.VersionDetails
		cp.Instructions = skill.Instructions
		cp.Tags = skill.Tags
		if sk.VersionDetails != nil {
			cp.ManifestSHA256 = sk.VersionDetails.ManifestSHA256
			cp.Status = sk.VersionDetails.Status
		}
		sk.VersionDetails = &cp
		sk.Instructions = skill.Instructions
		sk.Tags = skill.Tags
	}
	r.skillsByID[skillID] = sk
	return sk, nil
}

func (r *memSkillsRepo) UpdateVersion(_ context.Context, _, skillID, versionID string, skill skillsapi.Skill) (skillsapi.Skill, error) {
	return r.Update(context.Background(), "", skillID, skill)
}

func (r *memSkillsRepo) CreateVersion(context.Context, string, string, skillsapi.VersionCreateInput) (skillsapi.Skill, error) {
	return skillsapi.Skill{}, errors.New("not implemented")
}
func (r *memSkillsRepo) DeleteVersion(context.Context, string, string, string) error { return nil }
func (r *memSkillsRepo) RestoreVersion(context.Context, string, string, string) (skillsapi.Skill, error) {
	return skillsapi.Skill{}, errors.New("not implemented")
}
func (r *memSkillsRepo) SetDefaultVersion(context.Context, string, string, string) (skillsapi.Skill, error) {
	return skillsapi.Skill{}, errors.New("not implemented")
}
func (r *memSkillsRepo) Delete(_ context.Context, _, skillID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.skillsByID, skillID)
	return nil
}

func (r *memSkillsRepo) ListVersionFiles(_ context.Context, _, skillID, versionID string) ([]skillsapi.SkillFileEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listCalls++
	if r.listErr != nil && (r.listFailAfter == 0 || r.listCalls > r.listFailAfter) {
		return nil, r.listErr
	}
	sk, ok := r.skillsByID[skillID]
	if !ok || sk.VersionDetails == nil || sk.VersionDetails.ID != versionID {
		return nil, apierr.NotFound("skill version not found")
	}
	return r.listLocked(versionID), nil
}

func (r *memSkillsRepo) GetVersionFile(_ context.Context, _, skillID, versionID, path string) (skillsapi.SkillFileEntry, []byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sk, ok := r.skillsByID[skillID]
	if !ok || sk.VersionDetails == nil || sk.VersionDetails.ID != versionID {
		return skillsapi.SkillFileEntry{}, nil, apierr.NotFound("skill version not found")
	}
	f, ok := r.filesByVerID[versionID][strings.ToLower(path)]
	if !ok || f.entry.Path != path {
		return skillsapi.SkillFileEntry{}, nil, apierr.NotFound("file not found")
	}
	return f.entry, append([]byte(nil), f.data...), nil
}

func (r *memSkillsRepo) PutVersionFile(ctx context.Context, projectID, skillID, versionID, path string, data []byte) (skillsapi.SkillFileEntry, error) {
	saved, _, err := r.PutVersionFileWithLimits(ctx, projectID, skillID, versionID, path, data, skillsapi.MaxPackageFiles, skillsapi.MaxPackageSizeBytes)
	return saved, err
}

func (r *memSkillsRepo) PutVersionFileWithLimits(ctx context.Context, _, skillID, versionID, path string, data []byte, maxFiles int, maxPackageBytes int64) (skillsapi.SkillFileEntry, string, error) {
	r.concurrentWrite()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.putCalls++
	if r.putFailOn != "" && r.putFailOn == path {
		return skillsapi.SkillFileEntry{}, "", &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "storage_down", Message: "injected blob store failure"}
	}
	if err := r.checkDraftLocked(skillID, versionID); err != nil {
		return skillsapi.SkillFileEntry{}, "", err
	}
	if err := r.checkManifestLocked(ctx, versionID); err != nil {
		return skillsapi.SkillFileEntry{}, "", err
	}
	built, err := skillsapi.BuildSkillFileEntry(path, data)
	if err != nil {
		return skillsapi.SkillFileEntry{}, "", err
	}
	if err := skillsapi.ValidatePackageLimitsWithCaps(r.listLocked(versionID), built.Entry.Path, built.Entry.Size, maxFiles, maxPackageBytes); err != nil {
		return skillsapi.SkillFileEntry{}, "", err
	}
	if r.filesByVerID[versionID] == nil {
		r.filesByVerID[versionID] = make(map[string]memSkillFile)
	}
	r.filesByVerID[versionID][built.Entry.PathLower] = memSkillFile{entry: built.Entry, data: append([]byte(nil), data...)}
	r.recomputeLocked(versionID)
	return built.Entry, skillsapi.ComputeManifestSHA256(r.listLocked(versionID)), nil
}

func (r *memSkillsRepo) RenameVersionFile(ctx context.Context, _, skillID, versionID, path, newPath string) (skillsapi.SkillFileEntry, error) {
	r.concurrentWrite()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkDraftLocked(skillID, versionID); err != nil {
		return skillsapi.SkillFileEntry{}, err
	}
	if err := r.checkManifestLocked(ctx, versionID); err != nil {
		return skillsapi.SkillFileEntry{}, err
	}
	srcLower := strings.ToLower(path)
	dstLower := strings.ToLower(newPath)
	cur, ok := r.filesByVerID[versionID][srcLower]
	if !ok {
		return skillsapi.SkillFileEntry{}, apierr.NotFound("file not found")
	}
	if dstLower != srcLower {
		if _, dup := r.filesByVerID[versionID][dstLower]; dup {
			return skillsapi.SkillFileEntry{}, apierr.Conflict("destination already exists")
		}
	}
	delete(r.filesByVerID[versionID], srcLower)
	cur.entry.Path = newPath
	cur.entry.PathLower = dstLower
	cur.entry.ContentType = skillsapi.DetectContentType(newPath, cur.entry.IsText)
	r.filesByVerID[versionID][dstLower] = cur
	r.recomputeLocked(versionID)
	return cur.entry, nil
}

func (r *memSkillsRepo) DeleteVersionFile(ctx context.Context, _, skillID, versionID, path string) error {
	r.concurrentWrite()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkDraftLocked(skillID, versionID); err != nil {
		return err
	}
	if err := r.checkManifestLocked(ctx, versionID); err != nil {
		return err
	}
	lower := strings.ToLower(path)
	if _, ok := r.filesByVerID[versionID][lower]; !ok {
		return apierr.NotFound("file not found")
	}
	delete(r.filesByVerID[versionID], lower)
	r.recomputeLocked(versionID)
	return nil
}

func (r *memSkillsRepo) ImportSkillPackage(context.Context, string, objectids.UserID, skillsapi.SkillPackageImport) (skillsapi.Skill, error) {
	return skillsapi.Skill{}, errors.New("not implemented")
}
func (r *memSkillsRepo) ImportPluginPackages(context.Context, string, objectids.UserID, []skillsapi.SkillPackageImport) ([]skillsapi.Skill, error) {
	return nil, errors.New("not implemented")
}
func (r *memSkillsRepo) ExportVersionPackage(context.Context, string, string, string) (skillsapi.SkillExportPackage, error) {
	return skillsapi.SkillExportPackage{}, errors.New("not implemented")
}

func newSkillTestRouter(t *testing.T, repo *memSkillsRepo, store BuilderChangesetStore, perms auth.PermissionResolver, userID string, oboOps []string) chi.Router {
	t.Helper()
	return newSkillTestRouterWithAudit(t, repo, store, nil, perms, userID, oboOps, false)
}

func newSkillTestRouterWithAudit(t *testing.T, repo *memSkillsRepo, store BuilderChangesetStore, auditRec *recordingBuilderAudit, perms auth.PermissionResolver, userID string, oboOps []string, runToken bool) chi.Router {
	t.Helper()
	opts := []Option{
		WithInternalSkillsRepo(repo),
		WithBuilderChangesetStore(store),
	}
	if auditRec != nil {
		opts = append(opts, WithBuilderAuditRecorder(auditRec))
	}
	h := NewHandler(nil, nil, nil, perms, opts...)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if userID != "" {
				u := auth.User{ID: userID, UserID: userID}
				if runToken || oboOps != nil {
					u.CredentialKind = auth.CredentialKindRun
				}
				if oboOps != nil {
					uid, _ := objectids.Param[objectids.UserID](userID)
					ctx = ContextWithInternalOBOClaims(ctx, InternalOBOClaims{
						Version:           1,
						Ctx:               "ctx-w7s",
						ActorUserID:       uid,
						ProjectID:         objectids.ProjectIDFromTestNumber(7),
						AllowedOperations: oboOps,
						Epoch:             1,
					})
				}
				ctx = auth.ContextWithUser(ctx, u)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	r.Post("/app/{projectID}/mcp/*", h.Endpoint)
	r.Post("/api/v2/elitea_core/builder/changesets/{projectID}/{changesetID}/confirm", h.ConfirmChangeset)
	return r
}

func TestInternalSkillFilePathAndScriptValidation(t *testing.T) {
	exact256 := "references/" + strings.Repeat("a", 256-len("references/")-3) + ".md"
	over257 := "references/" + strings.Repeat("a", 257-len("references/")-3) + ".md"
	depth16 := "references/" + strings.Repeat("d/", 14) + "file.md"
	depth17 := "references/" + strings.Repeat("d/", 15) + "file.md"

	cases := []struct {
		path         string
		wantOK       bool
		wantGuidance bool
	}{
		{"references/guide.md", true, false},
		{"assets/template.json", true, false},
		{"scripts/analyze.py", true, false},
		{"scripts/sub/helper_1-2.py", true, false},
		{"scripts/requirements.txt", true, true},
		{exact256, true, false},
		{over257, false, false},
		{depth16, true, false},
		{depth17, false, false},
		{"SKILL.md", false, false},
		{"skill.md", false, false},
		{"../escape.md", false, false},
		{"references/../escape.md", false, false},
		{"references/a\\b.md", false, false},
		{"/references/a.md", false, false},
		{"references/a%2fb.md", false, false},
		{"references/a%5cb.md", false, false},
		{"references/a%00b.md", false, false},
		{"references/a\r\nb.md", false, false},
		{"references/a\u2028b.md", false, false},
		{"references/.hidden.md", false, false},
		{"references/dir./a.md", false, false},
		{"scripts/.hidden.py", false, false},
		{"scripts/bad space.py", false, false},
		{"scripts/bad$.py", false, false},
		{"scripts/upper.PY", false, false},
		{"other/file.md", false, false},
		{"Scripts/run.py", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			norm, guidance, err := validateMCPSkillFilePath(tc.path)
			if tc.wantOK && err != nil {
				t.Fatalf("path %q unexpectedly rejected: %v", tc.path, err)
			}
			if !tc.wantOK && err == nil {
				t.Fatalf("path %q unexpectedly accepted as %q", tc.path, norm)
			}
			if tc.wantGuidance && guidance == "" {
				t.Fatalf("expected non-.py scripts/ guidance for %q", tc.path)
			}
			if !tc.wantGuidance && guidance != "" {
				t.Fatalf("unexpected guidance for %q: %q", tc.path, guidance)
			}
		})
	}
}

func TestInternalSkillFileOperationsBoundsBinarySecretsAndDraftStatus(t *testing.T) {
	repo := newMemSkillsRepo()
	repo.seedSkill(guidText(10), guidText(20), "multi-skill", "desc", "Read references/guide.md", "draft")
	repo.seedSkill(guidText(11), guidText(21), "pub-skill", "desc", "Frozen", "published")
	repo.seedSkill(guidText(12), guidText(22), "emb-skill", "desc", "Embedded", "embedded")
	repo.seedFile(guidText(20), "assets/logo.png", []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01})

	exec := newRepositoryInternalSkillExecutor(nil, repo)
	ctx := context.Background()

	// 1. 0-byte empty file (__init__.py) allowed.
	res, err := exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "scripts/__init__.py", "content": "",
	})
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("0-byte put failed: status=%d err=%v body=%s", res.status, err, res.body)
	}

	// 2. Non-.py script file succeeds with guidance.
	res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "scripts/requirements.txt", "content": "pandas==2.2.3\n",
	})
	if err != nil || res.status != http.StatusOK || !strings.Contains(string(res.body), "run_skill_script") {
		t.Fatalf("non-.py guidance missing: status=%d err=%v body=%s", res.status, err, res.body)
	}

	// 3. Vault reference and os.environ pass; raw secrets refused with 403 CREDENTIALS_VIA_FORM.
	res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "scripts/run.py", "content": "import os\nkey = os.environ['OPENAI_API_KEY']\n# Authorization: Bearer {{secret.API_TOKEN}}\n",
	})
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("safe script rejected: status=%d err=%v body=%s", res.status, err, res.body)
	}
	for _, secretContent := range []string{
		"api_key = '" + "sk-" + "live-abcdef123456'",
		"token = '" + "ghp_" + "1234567890abcdef1234'",
		"-----BEGIN PRIVATE KEY-----\nMIIE...\n-----END PRIVATE KEY-----",
	} {
		res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
			"skill_id": guidText(10), "path": "references/bad.md", "content": secretContent,
		})
		if err != nil || res.status != http.StatusForbidden || !strings.Contains(string(res.body), ErrCodeCredentialsViaForm) {
			t.Fatalf("raw secret not refused: status=%d err=%v body=%s", res.status, err, res.body)
		}
	}

	// 4. 512 KiB allowed; 512 KiB + 1 refused.
	limitContent := strings.Repeat("x", maxMCPSkillChangesetFileSize)
	res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/limit.txt", "content": limitContent,
	})
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("512 KiB file should pass: status=%d err=%v", res.status, err)
	}
	res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/over.txt", "content": limitContent + "x",
	})
	if err != nil || res.status != http.StatusBadRequest {
		t.Fatalf("512 KiB + 1 file must fail 400: status=%d err=%v body=%s", res.status, err, res.body)
	}

	// 5. Multibyte UTF-8 slice boundaries.
	utf8Text := "hello 🌍 world"
	res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/utf8.md", "content": utf8Text,
	})
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("utf8 put failed: %d %s", res.status, res.body)
	}
	res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalGetSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/utf8.md", "offset_bytes": 0, "max_bytes": 8,
	})
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("utf8 slice failed: %d %s", res.status, res.body)
	}
	var slice map[string]any
	_ = json.Unmarshal(res.body, &slice)
	gotContent := slice["content"].(string)
	if !utf8.ValidString(gotContent) || gotContent != "hello " || slice["eof"] != false || slice["truncated"] != true {
		t.Fatalf("unexpected rune-safe slice: %+v", slice)
	}
	// Mid-rune offset rejected.
	res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalGetSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/utf8.md", "offset_bytes": 7,
	})
	if res.status != http.StatusBadRequest {
		t.Fatalf("mid-rune offset must return 400, got %d: %s", res.status, res.body)
	}
	// max_bytes < 4 (0, 3) and 65537 rejected; max_bytes=4 advances cleanly over a 4-byte rune.
	for _, badMax := range []int{0, 3, maxMCPSkillReadBytes + 1} {
		res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalGetSkillFile, map[string]any{
			"skill_id": guidText(10), "path": "references/utf8.md", "max_bytes": badMax,
		})
		if res.status != http.StatusBadRequest {
			t.Fatalf("max_bytes=%d must return 400, got %d", badMax, res.status)
		}
	}
	res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/emoji.md", "content": "🌍x",
	})
	res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalGetSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/emoji.md", "offset_bytes": 0, "max_bytes": 4,
	})
	var emojiSlice map[string]any
	_ = json.Unmarshal(res.body, &emojiSlice)
	if res.status != http.StatusOK || emojiSlice["content"] != "🌍" || emojiSlice["eof"] != false {
		t.Fatalf("max_bytes=4 must advance past 4-byte rune: status=%d body=%+v", res.status, emojiSlice)
	}

	// 6. Binary file read returns 422 non_text_file with metadata.
	res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalGetSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "assets/logo.png",
	})
	if err != nil || res.status != http.StatusUnprocessableEntity {
		t.Fatalf("binary read must return 422: status=%d err=%v body=%s", res.status, err, res.body)
	}
	var binBody map[string]any
	_ = json.Unmarshal(res.body, &binBody)
	if binBody["code"] != "non_text_file" || binBody["content_type"] != "image/png" || binBody["size_bytes"] != float64(6) {
		t.Fatalf("unexpected binary refusal body: %+v", binBody)
	}

	// 7. Published & embedded versions reject put/rename/delete with 409 Conflict.
	for _, sid := range []string{guidText(11), guidText(12)} {
		for _, op := range []internalSkillOperation{internalPutSkillFile, internalRenameSkillFile, internalDeleteSkillFile} {
			args := map[string]any{"skill_id": sid, "path": "references/a.md", "new_path": "references/b.md", "content": "hi"}
			res, err = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), op, args)
			if err != nil || res.status != http.StatusConflict {
				t.Fatalf("skill %s op %s expected 409, got %d %v %s", sid, op, res.status, err, res.body)
			}
		}
	}

	// 8. Rename + case-only rename + collision + delete.
	res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalRenameSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/utf8.md", "new_path": "references/UTF8.md",
	})
	if res.status != http.StatusOK {
		t.Fatalf("case-only rename failed: %d %s", res.status, res.body)
	}
	res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalRenameSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/UTF8.md", "new_path": "references/limit.txt",
	})
	if res.status != http.StatusConflict {
		t.Fatalf("collision rename must return 409, got %d %s", res.status, res.body)
	}
	res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalDeleteSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/UTF8.md",
	})
	if res.status != http.StatusOK {
		t.Fatalf("delete file failed: %d %s", res.status, res.body)
	}

	// 8b. renameFile legacy guard: binary, >512 KiB, and secret-bearing files cannot be renamed to scripts/*.py.
	if res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalRenameSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "assets/logo.png", "new_path": "scripts/bad_bin.py",
	}); res.status != http.StatusUnprocessableEntity {
		t.Fatalf("renaming binary to scripts/*.py must return 422, got %d %s", res.status, res.body)
	}
	repo.seedFile(guidText(20), "references/huge.txt", bytes.Repeat([]byte("h"), maxMCPSkillChangesetFileSize+1))
	if res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalRenameSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/huge.txt", "new_path": "scripts/huge.py",
	}); res.status != http.StatusBadRequest {
		t.Fatalf("renaming >512 KiB file to scripts/*.py must return 400, got %d %s", res.status, res.body)
	}
	repo.seedFile(guidText(20), "references/secret_legacy.txt", []byte("TOKEN = '"+"sk-"+"legacycanary999'"))
	if res, _ = exec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalRenameSkillFile, map[string]any{
		"skill_id": guidText(10), "path": "references/secret_legacy.txt", "new_path": "scripts/secret_legacy.py",
	}); res.status != http.StatusForbidden || !strings.Contains(string(res.body), ErrCodeCredentialsViaForm) {
		t.Fatalf("renaming secret-bearing file to scripts/*.py must return 403 CREDENTIALS_VIA_FORM, got %d %s", res.status, res.body)
	}

	// 8c. renameFile/deleteFile fail loudly when post-mutation ListVersionFiles errors (no empty manifest_sha256).
	errRepo := newMemSkillsRepo()
	errRepo.seedSkill(guidText(15), guidText(25), "err-skill", "desc", "inst", "draft")
	errRepo.seedFile(guidText(25), "references/a.md", []byte("a"))
	errRepo.listErr = &apierr.APIError{Status: http.StatusServiceUnavailable, Code: "db_down", Message: "manifest read down"}
	errExec := newRepositoryInternalSkillExecutor(nil, errRepo)
	if res, _ = errExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalRenameSkillFile, map[string]any{
		"skill_id": guidText(15), "path": "references/a.md", "new_path": "references/b.md",
	}); res.status != http.StatusServiceUnavailable {
		t.Fatalf("renameFile must surface ListVersionFiles error, got %d %s", res.status, res.body)
	}
	if res, _ = errExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalDeleteSkillFile, map[string]any{
		"skill_id": guidText(15), "path": "references/b.md",
	}); res.status != http.StatusServiceUnavailable {
		t.Fatalf("deleteFile must surface ListVersionFiles error, got %d %s", res.status, res.body)
	}

	// 9. Package ceiling: 256 files allowed, 257th refused.
	limitRepo := newMemSkillsRepo()
	limitRepo.seedSkill(guidText(30), guidText(40), "cap-skill", "desc", "inst", "draft")
	for i := range maxMCPSkillPackageFiles - 1 {
		limitRepo.seedFile(guidText(40), fmt.Sprintf("references/f-%03d.md", i), []byte("ok"))
	}
	limitExec := newRepositoryInternalSkillExecutor(nil, limitRepo)
	res, _ = limitExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(30), "path": "references/f-255.md", "content": "exact 256",
	})
	if res.status != http.StatusOK {
		t.Fatalf("256th file must succeed, got %d %s", res.status, res.body)
	}
	res, _ = limitExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(30), "path": "references/f-255.md", "content": "replace 256th",
	})
	if res.status != http.StatusOK {
		t.Fatalf("replacing 256th file must succeed, got %d %s", res.status, res.body)
	}
	res, _ = limitExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(30), "path": "references/f-256.md", "content": "overflow",
	})
	if res.status != http.StatusBadRequest {
		t.Fatalf("257th file must fail 400, got %d %s", res.status, res.body)
	}

	// 10. Package ceiling: 16 MiB total allowed, 16 MiB + 1 refused.
	sizeRepo := newMemSkillsRepo()
	sizeRepo.seedSkill(guidText(31), guidText(41), "size-skill", "desc", "inst", "draft")
	sizeRepo.seedFile(guidText(41), "assets/big-1.bin", bytes.Repeat([]byte{0x42}, 8*1024*1024))
	sizeRepo.seedFile(guidText(41), "assets/big-2.bin", bytes.Repeat([]byte{0x43}, 8*1024*1024-10))
	sizeExec := newRepositoryInternalSkillExecutor(nil, sizeRepo)
	res, _ = sizeExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(31), "path": "assets/exact.txt", "content": "0123456789",
	})
	if res.status != http.StatusOK {
		t.Fatalf("exact 16 MiB must succeed, got %d %s", res.status, res.body)
	}
	res, _ = sizeExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
		"skill_id": guidText(31), "path": "assets/over.txt", "content": "1",
	})
	if res.status != http.StatusBadRequest {
		t.Fatalf("16 MiB + 1 must fail 400, got %d %s", res.status, res.body)
	}

	// 11. Concurrent write race at 255 files and near 16 MiB: exactly 1 succeeds, 1 fails with 400.
	raceCountRepo := newMemSkillsRepo()
	raceCountRepo.seedSkill(guidText(32), guidText(42), "race-count", "desc", "inst", "draft")
	for i := range maxMCPSkillPackageFiles - 1 {
		raceCountRepo.seedFile(guidText(42), fmt.Sprintf("references/r-%03d.md", i), []byte("ok"))
	}
	raceCountExec := newRepositoryInternalSkillExecutor(nil, raceCountRepo)
	var wg sync.WaitGroup
	results := make([]int, 2)
	for idx := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, _ := raceCountExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
				"skill_id": guidText(32), "path": fmt.Sprintf("references/race-%d.md", i), "content": "winner",
			})
			results[i] = r.status
		}(idx)
	}
	wg.Wait()
	sort.Ints(results)
	if results[0] != http.StatusOK || results[1] != http.StatusBadRequest {
		t.Fatalf("255-file concurrent race expected [200 400], got %v", results)
	}

	raceSizeRepo := newMemSkillsRepo()
	raceSizeRepo.seedSkill(guidText(33), guidText(43), "race-size", "desc", "inst", "draft")
	raceSizeRepo.seedFile(guidText(43), "assets/s1.bin", bytes.Repeat([]byte{0x44}, 8*1024*1024))
	raceSizeRepo.seedFile(guidText(43), "assets/s2.bin", bytes.Repeat([]byte{0x45}, 8*1024*1024-8))
	raceSizeExec := newRepositoryInternalSkillExecutor(nil, raceSizeRepo)
	sizeResults := make([]int, 2)
	for idx := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, _ := raceSizeExec.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalPutSkillFile, map[string]any{
				"skill_id": guidText(33), "path": fmt.Sprintf("assets/r-%d.txt", i), "content": "12345678",
			})
			sizeResults[i] = r.status
		}(idx)
	}
	wg.Wait()
	sort.Ints(sizeResults)
	if sizeResults[0] != http.StatusOK || sizeResults[1] != http.StatusBadRequest {
		t.Fatalf("16 MiB concurrent race expected [200 400], got %v", sizeResults)
	}
}

func TestInternalSkillFileAuthzAndOBOMatrix(t *testing.T) {
	repo := newMemSkillsRepo()
	repo.seedSkill(guidText(10), guidText(20), "auth-skill", "desc", "inst", "draft")
	repo.seedFile(guidText(20), "references/guide.md", []byte("hello"))
	store := NewMemoryBuilderChangesetStore()
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {"models.applications.skills.details", "models.applications.skills.update"},
		"00000000-0000-0000-0000-000000000042": {"models.applications.skills.details"},
	}}

	listCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_elitea_core_skill_files","arguments":{"skill_id":"00000000-0000-0000-0000-000000000010"}}}`
	readCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_elitea_core_skill_file","arguments":{"skill_id":"00000000-0000-0000-0000-000000000010","path":"references/guide.md"}}}`
	putCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"put_elitea_core_skill_file","arguments":{"skill_id":"00000000-0000-0000-0000-000000000010","path":"references/new.md","content":"abc"}}}`
	renameCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"patch_elitea_core_skill_file","arguments":{"skill_id":"00000000-0000-0000-0000-000000000010","path":"references/new.md","new_path":"references/renamed.md"}}}`
	deleteCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_elitea_core_skill_file","arguments":{"skill_id":"00000000-0000-0000-0000-000000000010","path":"references/renamed.md"}}}`
	foreignProjCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_elitea_core_skill_files","arguments":{"project_id":"00000000-0000-0000-0000-000000000008","skill_id":"00000000-0000-0000-0000-000000000010"}}}`

	// Unauthenticated refused.
	unauth := newSkillTestRouter(t, repo, store, perms, "", nil)
	if res := resultOf(t, post(t, unauth, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", listCall)); res["isError"] != true {
		t.Fatalf("unauthenticated must fail: %+v", res)
	}
	// Viewer can list/read, cannot put/patch/delete.
	viewer := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000042", nil)
	if res := resultOf(t, post(t, viewer, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", listCall)); res["isError"] == true {
		t.Fatalf("viewer list must succeed: %+v", res)
	}
	if res := resultOf(t, post(t, viewer, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", readCall)); res["isError"] == true {
		t.Fatalf("viewer read must succeed: %+v", res)
	}
	for _, mut := range []string{putCall, renameCall, deleteCall} {
		if res := resultOf(t, post(t, viewer, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", mut)); res["isError"] != true {
			t.Fatalf("viewer mutation must fail: %+v", res)
		}
	}
	// Foreign project actor refused.
	foreign := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000077", nil)
	if res := resultOf(t, post(t, foreign, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", listCall)); res["isError"] != true {
		t.Fatalf("foreign actor must fail: %+v", res)
	}
	// Foreign project_id argument refused.
	owner := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000041", nil)
	if res := resultOf(t, post(t, owner, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", foreignProjCall)); res["isError"] != true {
		t.Fatalf("mismatched project_id must fail: %+v", res)
	}
	// OBO read-only token allowed list/read, refused put/patch/delete.
	oboRead := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000041", []string{OBOOpRead})
	if res := resultOf(t, post(t, oboRead, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", listCall)); res["isError"] == true {
		t.Fatalf("OBO read list must succeed: %+v", res)
	}
	if res := resultOf(t, post(t, oboRead, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", readCall)); res["isError"] == true {
		t.Fatalf("OBO read file must succeed: %+v", res)
	}
	for _, mut := range []string{putCall, renameCall, deleteCall} {
		if res := resultOf(t, post(t, oboRead, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", mut)); res["isError"] != true {
			t.Fatalf("OBO read token must not mutate files: %+v", res)
		}
	}
	// OBO build token allowed put/patch, DENIED on delete_elitea_core_skill_file (must use builder_propose + ConfirmChangeset).
	oboBuild := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000041", []string{OBOOpBuild})
	for _, mut := range []string{putCall, renameCall} {
		if res := resultOf(t, post(t, oboBuild, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", mut)); res["isError"] == true {
			t.Fatalf("OBO build token should allow put/patch: %+v", res)
		}
	}
	if res := resultOf(t, post(t, oboBuild, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", deleteCall)); res["isError"] != true {
		t.Fatalf("OBO build token must be denied delete_elitea_core_skill_file: %+v", res)
	}
	// Non-OBO CredentialKindRun caller also DENIED on delete_elitea_core_skill_file.
	runOnly := newSkillTestRouterWithAudit(t, repo, store, nil, perms, "00000000-0000-0000-0000-000000000041", nil, true)
	if res := resultOf(t, post(t, runOnly, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", deleteCall)); res["isError"] != true {
		t.Fatalf("CredentialKindRun caller must be denied delete_elitea_core_skill_file: %+v", res)
	}
	// Direct human owner with skills.update ALLOWED on delete_elitea_core_skill_file.
	if res := resultOf(t, post(t, owner, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", deleteCall)); res["isError"] == true {
		t.Fatalf("direct human owner should be allowed delete_elitea_core_skill_file: %+v", res)
	}
	// Unknown tool fails closed under OBO.
	claims := InternalOBOClaims{Version: 1, Ctx: "c", ActorUserID: objectids.UserIDFromTestNumber(41), ProjectID: objectids.ProjectIDFromTestNumber(7), AllowedOperations: []string{OBOOpRead, OBOOpBuild}, Epoch: 1}
	if refusal := AuthorizeOBOOperation(claims, objectids.ProjectIDFromTestNumber(7), internalSkillsCategory, Tool{Name: "unknown_skill_op"}); refusal == nil {
		t.Fatal("unknown skill tool must fail closed under OBO")
	}
}

func TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure(t *testing.T) {
	repo := newMemSkillsRepo()
	repo.seedSkill(guidText(10), guidText(20), "report-skill", "Generates reports", "See references/spec.md", "draft")
	repo.seedFile(guidText(20), "references/spec.md", []byte("Spec v1"))
	repo.seedFile(guidText(20), "assets/logo.png", []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x02})
	store := NewMemoryBuilderChangesetStore()
	auditRec := &recordingBuilderAudit{}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.skills.list",
			"models.applications.skills.details",
			"models.applications.skills.create",
			"models.applications.skills.update",
		},
		"00000000-0000-0000-0000-000000000042": {
			"models.applications.skills.details",
		},
	}}
	r := newSkillTestRouterWithAudit(t, repo, store, auditRec, perms, "00000000-0000-0000-0000-000000000041", nil, false)

	// 1. builder_read extracts version_details fields, manifest_sha256, files, and optional file_path.
	isErr, readBody := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"skill","entity_id":"00000000-0000-0000-0000-000000000010"}}}`)))
	if isErr {
		t.Fatalf("builder_read skill failed: %+v", readBody)
	}
	state := readBody["state"].(map[string]any)
	rev1 := readBody["revision"].(string)
	if state["instructions"] != "See references/spec.md" || state["meta"] == nil || state["run_settings"] == nil || state["manifest_sha256"] == "" {
		t.Fatalf("builder_read missed version_details fields: %+v", state)
	}
	files := state["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("expected 2 files in manifest, got %+v", files)
	}

	isErr, readWithFile := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"skill","entity_id":"00000000-0000-0000-0000-000000000010","file_path":"references/spec.md"}}}`)))
	if isErr || readWithFile["revision"] != rev1 {
		t.Fatalf("file_path must not alter revision: isErr=%v body=%+v", isErr, readWithFile)
	}
	if fileObj := readWithFile["file"].(map[string]any); fileObj["content"] != "Spec v1" {
		t.Fatalf("unexpected file payload: %+v", fileObj)
	}
	// Binary file_path refusal.
	isErr, binRead := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"skill","entity_id":"00000000-0000-0000-0000-000000000010","file_path":"assets/logo.png"}}}`)))
	if !isErr || binRead["code"] != "non_text_file" {
		t.Fatalf("expected binary refusal, got isErr=%v %+v", isErr, binRead)
	}
	// file_path on non-skill rejected.
	if res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"agent","entity_id":"00000000-0000-0000-0000-000000000001","file_path":"references/spec.md"}}}`)); res["isError"] != true {
		t.Fatalf("file_path on agent must be rejected: %+v", res)
	}

	// 2. builder_propose + builder_apply multi-file create (and diff omits raw body).
	createCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"data-analyst","description":"Analyze CSVs","instructions":"Run scripts/analyze.py and read references/guide.md","files":[{"path":"references/guide.md","content":"Guide body"},{"path":"assets/schema.json","content":"{}"},{"path":"scripts/analyze.py","content":"print('ok')\n"}]}}}}`
	isErr, cProp := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", createCall)))
	if isErr || cProp["status"] != "ready" {
		t.Fatalf("multi-file create propose failed: isErr=%v %+v", isErr, cProp)
	}
	diffBytes, _ := json.Marshal(cProp["diff"])
	if strings.Contains(string(diffBytes), "Guide body") {
		t.Fatalf("diff must summarize file_upserts instead of echoing full content: %s", diffBytes)
	}
	sum := sha256.Sum256([]byte("Guide body"))
	if !strings.Contains(string(diffBytes), hex.EncodeToString(sum[:])) {
		t.Fatalf("diff summary missing file sha256: %s", diffBytes)
	}
	isErr, cApply := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+cProp["changeset_id"].(string)+`"}}}`,
	)))
	if isErr || cApply["link"] != "/app/skills/all/"+guidText(101) {
		t.Fatalf("multi-file create apply failed: isErr=%v %+v", isErr, cApply)
	}
	if gotFiles, _ := repo.ListVersionFiles(context.Background(), guidText(7), guidText(101), guidText(201)); len(gotFiles) != 3 {
		t.Fatalf("expected 3 created files, got %d", len(gotFiles))
	}

	// 3. builder_propose validation bounds: 32 files ok, 33 rejected; rename/delete on create rejected; secret rejected.
	makeFilesJSON := func(n int) string {
		parts := make([]string, 0, n)
		for i := range n {
			parts = append(parts, fmt.Sprintf(`{"path":"references/p-%02d.md","content":"x"}`, i))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	if isErr, body := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"exact-32","description":"d","instructions":"i","files":`+makeFilesJSON(32)+`}}}}`))); isErr {
		t.Fatalf("32 files must pass: %+v", body)
	}
	if isErr, _ := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"over-33","description":"d","instructions":"i","files":`+makeFilesJSON(33)+`}}}}`))); !isErr {
		t.Fatal("33 files must be rejected")
	}
	// > 2 MiB total changeset bytes rejected at validator boundary (and HTTP transport enforces 1 MiB mcpwire.MaxRequestBytes).
	chunk := strings.Repeat("a", maxMCPSkillChangesetFileSize)
	exact2MiBChanges := map[string]any{
		"files": []any{
			map[string]any{"path": "references/c-0.txt", "content": chunk},
			map[string]any{"path": "references/c-1.txt", "content": chunk},
			map[string]any{"path": "references/c-2.txt", "content": chunk},
			map[string]any{"path": "references/c-3.txt", "content": chunk},
		},
	}
	if _, status, _, msg := parseBuilderSkillFileOps("create", exact2MiBChanges, "files"); status != 0 {
		t.Fatalf("exact 2 MiB changeset must pass parseBuilderSkillFileOps, got status=%d msg=%s", status, msg)
	}
	over2MiBChanges := map[string]any{
		"files": append(exact2MiBChanges["files"].([]any), map[string]any{"path": "references/c-4.txt", "content": "x"}),
	}
	if _, status, _, _ := parseBuilderSkillFileOps("create", over2MiBChanges, "files"); status != http.StatusBadRequest {
		t.Fatalf("2 MiB + 1 changeset must fail 400 in parseBuilderSkillFileOps, got status=%d", status)
	}
	fiveChunks := make([]string, 0, 5)
	for i := range 5 {
		fiveChunks = append(fiveChunks, fmt.Sprintf(`{"path":"references/c-%d.txt","content":"%s"}`, i, chunk))
	}
	var overHTTP map[string]any
	recOver := post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"over-2mib","description":"d","instructions":"i","files":[`+strings.Join(fiveChunks, ",")+`]}}}}`)
	if err := json.Unmarshal(recOver.Body.Bytes(), &overHTTP); err != nil {
		t.Fatalf("decode oversized HTTP response: %v", err)
	}
	if errObj, _ := overHTTP["error"].(map[string]any); errObj == nil || errObj["message"] != "request body too large" {
		t.Fatalf("expected mcpwire 1 MiB body-limit refusal over HTTP, got %+v", overHTTP)
	}
	// Raw secret in files[] refused with CREDENTIALS_VIA_FORM.
	if isErr, body := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"sec-skill","description":"d","instructions":"i","files":[{"path":"scripts/s.py","content":"TOKEN = '`+"sk-"+`live-secret999'"}]}}}}`))); !isErr || body["code"] != ErrCodeCredentialsViaForm {
		t.Fatalf("secret in skill file must return CREDENTIALS_VIA_FORM: isErr=%v %+v", isErr, body)
	}
	// rename_files/delete_files/file_upserts/unknown keys refused on create.
	for _, badCreate := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"ren-create","description":"d","instructions":"i","delete_files":["references/a.md"]}}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"fu-create","description":"d","instructions":"i","file_upserts":[{"path":"references/a.md","content":"x"}]}}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"unk-create","description":"d","instructions":"i","extra_unknown":"x"}}}}`,
	} {
		if isErr, _ := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", badCreate))); !isErr {
			t.Fatalf("expected invalid create payload to fail: %s", badCreate)
		}
	}

	// 4. Files-only update succeeds without calling repo.Update, and concurrent file edit triggers optimistic conflict.
	updateCallsBefore := repo.updateCalls
	isErr, uProp := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","base_revision":"`+rev1+`","changes":{"rename_files":[{"from":"references/spec.md","to":"references/spec-v2.md"}],"files":[{"path":"references/extra.md","content":"extra"}]}}}}`)))
	if isErr || uProp["status"] != "ready" {
		t.Fatalf("files-only update propose failed: %+v", uProp)
	}
	// Simulate concurrent file edit -> manifest_sha256 drifts -> builder_apply returns 409 conflict!
	repo.seedFile(guidText(20), "references/concurrent.md", []byte("race"))
	isErr, driftApply := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+uProp["changeset_id"].(string)+`"}}}`,
	)))
	if !isErr || driftApply["status"] != "conflict" {
		t.Fatalf("manifest drift must trigger conflict on apply: isErr=%v %+v", isErr, driftApply)
	}
	// Re-read, re-propose, and apply cleanly.
	_, read2 := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"skill","entity_id":"00000000-0000-0000-0000-000000000010"}}}`)))
	rev2 := read2["revision"].(string)
	if rev2 == rev1 {
		t.Fatal("expected revision to change after concurrent file edit")
	}
	_, uProp2 := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","base_revision":"`+rev2+`","changes":{"rename_files":[{"from":"references/spec.md","to":"references/spec-v2.md"}],"files":[{"path":"references/extra.md","content":"extra"}]}}}}`)))
	isErr, uApply2 := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+uProp2["changeset_id"].(string)+`"}}}`,
	)))
	if isErr || repo.updateCalls != updateCallsBefore {
		t.Fatalf("files-only update must succeed without repo.Update: isErr=%v calls=%d/%d body=%+v", isErr, repo.updateCalls, updateCallsBefore, uApply2)
	}

	// 5. delete_files marks destructive=true and requires confirmation before apply.
	isErr, dProp := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":{"delete_files":["references/extra.md"]}}}}`)))
	if isErr || dProp["destructive"] != true || dProp["status"] != "needs_confirmation" {
		t.Fatalf("delete_files must mark destructive/needs_confirmation: %+v", dProp)
	}
	delCSID := dProp["changeset_id"].(string)
	if res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+delCSID+`"}}}`,
	)); res["isError"] != true {
		t.Fatalf("unconfirmed delete_files apply must fail: %+v", res)
	}
	if rec := post(t, r, "/api/v2/elitea_core/builder/changesets/"+guidText(7)+"/"+delCSID+"/confirm", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("confirm failed: %d %s", rec.Code, rec.Body.String())
	}
	if isErr, dApply := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+delCSID+`"}}}`,
	))); isErr {
		t.Fatalf("confirmed delete_files apply failed: %+v", dApply)
	}

	// 6. Partial failure on create preserves succeeded_files + failed_file and fences replay.
	repo.mu.Lock()
	repo.putFailOn = "scripts/fail.py"
	createBefore := repo.createCalls
	repo.mu.Unlock()
	_, pProp := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"partial-skill","description":"d","instructions":"i","files":[{"path":"references/ok.md","content":"ok"},{"path":"scripts/fail.py","content":"print(1)\n"}]}}}}`)))
	pCSID := pProp["changeset_id"].(string)
	isErr, pApply := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+pCSID+`"}}}`,
	)))
	if !isErr || pApply["status"] != "partial_failure" || pApply["failed_file"] != "scripts/fail.py" || pApply["created"] != true {
		t.Fatalf("expected typed partial_failure body, got isErr=%v %+v", isErr, pApply)
	}
	if strings.Contains(fmt.Sprint(pApply["error"]), "injected blob store failure") {
		t.Fatalf("raw 5xx backend error must not leak in partial_failure: %+v", pApply)
	}
	// Replay must fail as already applied (no duplicate skill creation!).
	if res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+pCSID+`"}}}`,
	)); res["isError"] != true || repo.createCalls != createBefore+1 {
		t.Fatalf("replayed partial_failure changeset must not create a second skill: calls=%d/%d res=%+v", repo.createCalls, createBefore+1, res)
	}
	// Audit event recorded for partial failure with IsError=true and safe ReasonCode.
	auditRec.mu.Lock()
	sawCreatePartialAudit := false
	for _, ev := range auditRec.events {
		if ev.Action == "builder_apply:skill:create:partial_failure" && ev.IsError && ev.ReasonCode == "skill_files_partial_failure" {
			sawCreatePartialAudit = true
		}
	}
	auditRec.mu.Unlock()
	if !sawCreatePartialAudit {
		t.Fatalf("expected partial_failure audit event on create, got %+v", auditRec.events)
	}

	// 6b. Update partial failure: delete succeeds, subsequent put fails -> mutated=true, CompleteApply, audit emitted, typed 422.
	repo.seedFile(guidText(20), "references/del-before-fail.md", []byte("to delete"))
	repo.mu.Lock()
	repo.putFailOn = "scripts/update-fail.py"
	repo.mu.Unlock()
	_, upProp := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":{"delete_files":["references/del-before-fail.md"],"files":[{"path":"scripts/update-fail.py","content":"print(2)\n"}]}}}}`)))
	upCSID := upProp["changeset_id"].(string)
	if rec := post(t, r, "/api/v2/elitea_core/builder/changesets/"+guidText(7)+"/"+upCSID+"/confirm", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("confirm update partial changeset failed: %d %s", rec.Code, rec.Body.String())
	}
	isErr, upApply := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+upCSID+`"}}}`,
	)))
	if !isErr || upApply["status"] != "partial_failure" || upApply["failed_op"] != "put" || upApply["failed_file"] != "scripts/update-fail.py" || strings.Contains(fmt.Sprint(upApply["error"]), "injected blob store failure") {
		t.Fatalf("unexpected update partial_failure response: isErr=%v %+v", isErr, upApply)
	}
	if doneCS, _ := store.Get(context.Background(), objectids.ProjectIDFromTestNumber(7), upCSID); doneCS == nil || !doneCS.Applied {
		t.Fatalf("expected mutated partial_failure update changeset to be marked Applied, got %+v", doneCS)
	}
	auditRec.mu.Lock()
	sawUpdatePartialAudit := false
	for _, ev := range auditRec.events {
		if ev.Action == "builder_apply:skill:update:partial_failure" && ev.IsError && ev.ReasonCode == "skill_files_partial_failure" {
			sawUpdatePartialAudit = true
		}
	}
	auditRec.mu.Unlock()
	if !sawUpdatePartialAudit {
		t.Fatalf("expected partial_failure audit event on update, got %+v", auditRec.events)
	}
	repo.mu.Lock()
	repo.putFailOn = ""
	repo.mu.Unlock()

	// 6c. Builder file authz matrix (viewer, foreign actor, OBO read vs build, RBAC revocation between propose and apply).
	viewerR := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000042", nil)
	if isErr, vRead := decodeBuilderResultText(t, resultOf(t, post(t, viewerR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"skill","entity_id":"00000000-0000-0000-0000-000000000010","file_path":"references/spec-v2.md"}}}`))); isErr || vRead["file"] == nil {
		t.Fatalf("viewer with skills.details should read skill file via builder_read: isErr=%v %+v", isErr, vRead)
	}
	if res := resultOf(t, post(t, viewerR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":{"files":[{"path":"references/no.md","content":"x"}]}}}}`)); res["isError"] != true {
		t.Fatalf("viewer must not propose skill file changes: %+v", res)
	}
	foreignR := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000077", nil)
	if res := resultOf(t, post(t, foreignR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"skill","entity_id":"00000000-0000-0000-0000-000000000010","file_path":"references/spec-v2.md"}}}`)); res["isError"] != true {
		t.Fatalf("foreign actor must not builder_read skill file: %+v", res)
	}
	oboReadR := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000041", []string{OBOOpRead})
	if res := resultOf(t, post(t, oboReadR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":{"files":[{"path":"references/no.md","content":"x"}]}}}}`)); res["isError"] != true {
		t.Fatalf("OBO read token must not builder_propose skill files: %+v", res)
	}
	oboBuildR := newSkillTestRouter(t, repo, store, perms, "00000000-0000-0000-0000-000000000041", []string{OBOOpBuild})
	if isErr, obProp := decodeBuilderResultText(t, resultOf(t, post(t, oboBuildR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":{"files":[{"path":"references/obo.md","content":"from obo"}]}}}}`))); isErr {
		t.Fatalf("OBO build token should propose skill file upsert: %+v", obProp)
	} else {
		// Revoke update permission before builder_apply -> must refuse with 403.
		revokedPerms := &rolePermissionResolver{permsByUser: map[string][]string{
			"00000000-0000-0000-0000-000000000041": {"models.applications.skills.list", "models.applications.skills.details"},
		}}
		revokedR := newSkillTestRouter(t, repo, store, revokedPerms, "00000000-0000-0000-0000-000000000041", []string{OBOOpBuild})
		if res := resultOf(t, post(t, revokedR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+obProp["changeset_id"].(string)+`"}}}`,
		)); res["isError"] != true {
			t.Fatalf("RBAC revocation before builder_apply must refuse: %+v", res)
		}
	}

	// 6d. Fail fast with 503 when file storage is unavailable (no silent fallback to stale verMap files).
	noFilesHandler := NewHandler(nil, nil, nil, perms, WithBuilderChangesetStore(store))
	noFilesHandler.internalSkills = &repositoryInternalSkillExecutor{repo: repo, files: nil}
	noFilesR := chi.NewRouter()
	noFilesR.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})))
		})
	})
	noFilesR.Post("/app/{projectID}/mcp/*", noFilesHandler.Endpoint)
	if res := resultOf(t, post(t, noFilesR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"skill","entity_id":"00000000-0000-0000-0000-000000000010"}}}`)); res["isError"] != true {
		t.Fatalf("builder_read must fail when internalListSkillFiles returns 503: %+v", res)
	}
	if res := resultOf(t, post(t, noFilesR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"nofiles","description":"d","instructions":"i","files":[{"path":"references/a.md","content":"x"}]}}}}`)); res["isError"] != true {
		t.Fatalf("builder_propose with files must fail fast with 503 when file storage unavailable: %+v", res)
	}
	if isErr, nfProp := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"create","changes":{"name":"nofiles-apply","description":"d","instructions":"i","files":[{"path":"references/a.md","content":"x"}]}}}}`))); isErr {
		t.Fatalf("setup propose for noFiles apply failed: %+v", nfProp)
	} else {
		callsBefore := repo.createCalls
		if res := resultOf(t, post(t, noFilesR, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+nfProp["changeset_id"].(string)+`"}}}`,
		)); res["isError"] != true || repo.createCalls != callsBefore {
			t.Fatalf("builder_apply with files must fail fast before create when file storage unavailable: res=%+v calls=%d/%d", res, repo.createCalls, callsBefore)
		}
	}

	// 7. Published version refuses file mutations upfront in builder_propose.
	repo.seedSkill(guidText(11), guidText(21), "frozen", "d", "i", "published")
	if isErr, fProp := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000011","changes":{"files":[{"path":"references/a.md","content":"x"}]}}}}`))); !isErr || fProp["status"] != "conflict" {
		t.Fatalf("published version file update must return conflict: isErr=%v %+v", isErr, fProp)
	}
}

func TestBuilderSkillRefDocumentsRuntimeConventions(t *testing.T) {
	doc, _, ok := lookupBuilderRef("skill")
	if !ok {
		t.Fatal("missing skill builderRefDoc")
	}
	for _, needle := range []string{
		"references/", "assets/", "scripts/",
		"read_skill_file", "run_skill_script",
		"ELITEA_SKILL_DIR", "ELITEA_INPUT_DIR", "ELITEA_OUTPUT_DIR",
		"delete_files", "destructive",
	} {
		if !strings.Contains(doc.Body, needle) {
			t.Errorf("builderRefDocs[skill] missing %q", needle)
		}
	}
}

func TestWithInternalSkillsRepoWiresPackageFileRepository(t *testing.T) {
	repo := newMemSkillsRepo()
	h := NewHandler(nil, nil, nil, nil, WithInternalSkillsRepo(repo))
	exec, ok := h.internalSkills.(*repositoryInternalSkillExecutor)
	if !ok || exec.repo != repo || exec.files != repo {
		t.Fatalf("WithInternalSkillsRepo did not wire repo and files: %#v", h.internalSkills)
	}
}
