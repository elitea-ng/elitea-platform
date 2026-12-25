package skills_test

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

func buildRawZIP(t *testing.T, entries []struct {
	name          string
	body          []byte
	mode          os.FileMode
	externalAttrs uint32
	flags         uint16
	method        uint16
	dir           bool
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: e.method,
			Flags:  e.flags,
		}
		if hdr.Method == 0 && !e.dir {
			hdr.Method = zip.Deflate
		}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		if e.externalAttrs != 0 {
			hdr.ExternalAttrs = e.externalAttrs
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("CreateHeader(%q): %v", e.name, err)
		}
		if !e.dir && len(e.body) > 0 {
			if _, err := w.Write(e.body); err != nil {
				t.Fatalf("Write(%q): %v", e.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("Close zip: %v", err)
	}
	return buf.Bytes()
}

func TestNormalizeSkillFilePath_SecurityAndSpecRules(t *testing.T) {
	allowed := []string{
		"references/guide.md",
		"./scripts/run.py",
		"assets/diagrams/arch.svg",
		"references/a/b/c/note.txt",
	}
	for _, raw := range allowed {
		got, err := handler.NormalizeSkillFilePath(raw)
		if err != nil {
			t.Fatalf("expected %q to be valid, got err: %v", raw, err)
		}
		if strings.HasPrefix(got, "./") {
			t.Fatalf("expected leading ./ stripped, got %q", got)
		}
	}

	rejected := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"root SKILL.md", "SKILL.md"},
		{"lowercase skill.md", "skill.md"},
		{"unknown root", "docs/readme.md"},
		{"root file", "guide.md"},
		{"leading slash", "/references/guide.md"},
		{"backslash", `references\guide.md`},
		{"null byte", "references/a\x00b.md"},
		{"parent traversal", "references/../secrets.txt"},
		{"dot segment", "references/./guide.md"},
		{"drive prefix", "C:references/guide.md"},
		{"crlf", "references/a\r\nb.md"},
		{"unicode line separator", "references/a\u2028b.md"},
		{"unicode paragraph separator", "references/a\u2029b.md"},
		{"nel separator", "references/a\u0085b.md"},
		{"too deep", "references/" + strings.Repeat("a/", handler.MaxPathDepth) + "f.md"},
		{"too long", "references/" + strings.Repeat("a", handler.MaxPathLength)},
		{"dir only", "references/"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := handler.NormalizeSkillFilePath(tc.raw); err == nil {
				t.Fatalf("expected error for %q, got %q", tc.raw, got)
			}
		})
	}
}

func TestValidateRawFilePathParam_RejectsEncodedEscapes(t *testing.T) {
	bad := []string{
		"/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references%2F..%2Fsecret",
		"/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references%5Cfoo",
		"/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/a%00b",
		"/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/../etc/passwd",
		"/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/a\r\nb",
		"/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/a\u2028b",
	}
	for _, uri := range bad {
		if err := handler.ValidateRawFilePathParam(uri); err == nil {
			t.Fatalf("expected raw URI %q to be rejected", uri)
		}
	}
	if err := handler.ValidateRawFilePathParam("/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md"); err != nil {
		t.Fatalf("valid raw URI rejected: %v", err)
	}
}

func TestValidatePackageEntries_LimitBoundaries(t *testing.T) {
	// Case-insensitive duplicates fail.
	e1, err := handler.BuildSkillFileEntry("references/Guide.md", []byte("one"))
	if err != nil {
		t.Fatalf("BuildSkillFileEntry: %v", err)
	}
	e2, err := handler.BuildSkillFileEntry("references/guide.md", []byte("two"))
	if err != nil {
		t.Fatalf("BuildSkillFileEntry: %v", err)
	}
	if err := handler.ValidatePackageEntries([]handler.SkillPackageFileData{e1, e2}); err == nil {
		t.Fatal("expected case-insensitive duplicate path to fail")
	}

	// Single file limit: 10 MiB passes, 10 MiB + 1 fails.
	exactFile := bytes.Repeat([]byte("a"), int(handler.MaxFileSizeBytes))
	if _, err := handler.BuildSkillFileEntry("assets/exact.bin", exactFile); err != nil {
		t.Fatalf("exact MaxFileSizeBytes should pass: %v", err)
	}
	overFile := bytes.Repeat([]byte("a"), int(handler.MaxFileSizeBytes)+1)
	if _, err := handler.BuildSkillFileEntry("assets/over.bin", overFile); err == nil {
		t.Fatal("expected MaxFileSizeBytes+1 to fail")
	}

	// File count limit: 500 passes, 501 fails.
	exactly500 := make([]handler.SkillPackageFileData, handler.MaxPackageFiles)
	for i := 0; i < handler.MaxPackageFiles; i++ {
		entry, err := handler.BuildSkillFileEntry(fmt.Sprintf("references/f-%03d.txt", i), []byte("ok"))
		if err != nil {
			t.Fatalf("file %d: %v", i, err)
		}
		exactly500[i] = entry
	}
	if err := handler.ValidatePackageEntries(exactly500); err != nil {
		t.Fatalf("500 files should pass: %v", err)
	}
	extra, _ := handler.BuildSkillFileEntry("references/f-501.txt", []byte("ok"))
	if err := handler.ValidatePackageEntries(append(exactly500, extra)); err == nil {
		t.Fatal("501 files should fail")
	}

	// Total package size limit: 30 MiB passes, 30 MiB + 1 fails.
	chunk := bytes.Repeat([]byte("z"), 10*1024*1024)
	c1, _ := handler.BuildSkillFileEntry("assets/c1.bin", chunk)
	c2, _ := handler.BuildSkillFileEntry("assets/c2.bin", chunk)
	c3, _ := handler.BuildSkillFileEntry("assets/c3.bin", chunk)
	if err := handler.ValidatePackageEntries([]handler.SkillPackageFileData{c1, c2, c3}); err != nil {
		t.Fatalf("exact 30 MiB package should pass: %v", err)
	}
	c4, _ := handler.BuildSkillFileEntry("assets/c4.bin", []byte("1"))
	if err := handler.ValidatePackageEntries([]handler.SkillPackageFileData{c1, c2, c3, c4}); err == nil {
		t.Fatal("30 MiB + 1 package should fail")
	}

	// Custom tighter caps (used atomically by MCP BoundedPackageFileWriter).
	if err := handler.ValidatePackageLimitsWithCaps([]handler.SkillFileEntry{c1.Entry, c2.Entry}, "assets/exact.bin", 1, 3, 20*1024*1024+1); err != nil {
		t.Fatalf("within custom caps should pass: %v", err)
	}
	if err := handler.ValidatePackageLimitsWithCaps([]handler.SkillFileEntry{c1.Entry, c2.Entry}, "assets/over.bin", 1, 2, 30*1024*1024); err == nil {
		t.Fatal("custom maxFiles+1 should fail")
	}
	if err := handler.ValidatePackageLimitsWithCaps([]handler.SkillFileEntry{c1.Entry, c2.Entry}, "assets/over.bin", 1, 256, 20*1024*1024); err == nil {
		t.Fatal("custom maxPackageBytes+1 should fail")
	}
}

func TestZIPSecurityAndPackaging(t *testing.T) {
	validSkillMD := []byte("---\nname: package-skill\ndescription: Helps test zips\n---\n# Instructions\nDo work.\n")

	t.Run("rejects symlink via ExternalAttrs Unix S_IFLNK", func(t *testing.T) {
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "references/link.md", body: []byte("/etc/passwd"), externalAttrs: (0o120777 << 16)},
		})
		if _, _, err := handler.ReadSkillZIP(raw); err == nil {
			t.Fatal("expected symlink ZIP entry to be rejected")
		}
	})

	t.Run("rejects encrypted entry", func(t *testing.T) {
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "SKILL.md", body: validSkillMD, mode: 0o644, flags: 0x1},
		})
		if _, _, err := handler.ReadSkillZIP(raw); err == nil {
			t.Fatal("expected encrypted ZIP entry to be rejected")
		}
	})

	t.Run("rejects zip slip traversal", func(t *testing.T) {
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "../evil.txt", body: []byte("oops"), mode: 0o644},
		})
		if _, _, err := handler.ReadSkillZIP(raw); err == nil {
			t.Fatal("expected traversal ZIP entry to be rejected")
		}
	})

	t.Run("rejects compression bomb", func(t *testing.T) {
		zeros := bytes.Repeat([]byte{0}, 2*1024*1024) // >1 MiB and highly compressible (>500x)
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "assets/bomb.bin", body: zeros, mode: 0o644},
		})
		if _, _, err := handler.ReadSkillZIP(raw); err == nil {
			t.Fatal("expected compression bomb to be rejected")
		}
	})

	t.Run("strips macOS litter and supports 1-folder-deep archive + deterministic export roundtrip", func(t *testing.T) {
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "__MACOSX/._SKILL.md", body: []byte("junk"), mode: 0o644},
			{name: "package-skill/.DS_Store", body: []byte("junk"), mode: 0o644},
			{name: "package-skill/SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "package-skill/scripts/run.py", body: []byte("print('hi')\n"), mode: 0o644},
		})
		mdText, files, err := handler.ReadSkillZIP(raw)
		if err != nil {
			t.Fatalf("ReadSkillZIP failed: %v", err)
		}
		if !strings.Contains(mdText, "# Instructions") || len(files) != 1 || files[0].Entry.Path != "scripts/run.py" {
			t.Fatalf("unexpected ReadSkillZIP result: md=%q files=%+v", mdText, files)
		}
		z1, err := handler.BuildSkillZIP("package-skill", mdText, files)
		if err != nil {
			t.Fatalf("BuildSkillZIP 1: %v", err)
		}
		z2, err := handler.BuildSkillZIP("package-skill", mdText, files)
		if err != nil {
			t.Fatalf("BuildSkillZIP 2: %v", err)
		}
		if !bytes.Equal(z1, z2) {
			t.Fatal("BuildSkillZIP is not byte-for-byte deterministic")
		}
	})

	t.Run("parses claude plugin archive with skills and commands", func(t *testing.T) {
		cmdMD := []byte("---\ndescription: Run audit\nargument-hint: \"<target>\"\n---\nAudit everything.\n")
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "my-plugin/.claude-plugin/plugin.json", body: []byte(`{"name":"my-plugin"}`), mode: 0o644},
			{name: "my-plugin/skills/helper/SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "my-plugin/skills/helper/references/spec.md", body: []byte("# Spec"), mode: 0o644},
			{name: "my-plugin/commands/audit-now.md", body: cmdMD, mode: 0o644},
		})
		pkgs, isPlugin, err := handler.ReadPluginZIP(raw)
		if err != nil || !isPlugin || len(pkgs) != 2 {
			t.Fatalf("ReadPluginZIP got pkgs=%d isPlugin=%v err=%v", len(pkgs), isPlugin, err)
		}
		if pkgs[0].Document.Name != "package-skill" || len(pkgs[0].Files) != 1 {
			t.Fatalf("unexpected first plugin skill: %+v", pkgs[0])
		}
		if pkgs[1].Document.Name != "audit-now" || pkgs[1].Document.Frontmatter["argument-hint"] != "<target>" {
			t.Fatalf("unexpected command-derived skill: %+v", pkgs[1].Document)
		}
	})
}

func TestFrontmatter_SpecValidationAmplificationAndRoundTrip(t *testing.T) {
	t.Run("name validation rules", func(t *testing.T) {
		badNames := []string{
			"BadName",
			"has space",
			"bad--hyphen",
			"-leading",
			"trailing-",
			strings.Repeat("a", 65),
			"my-claude-skill",
			"anthropic-helper",
		}
		for _, name := range badNames {
			md := fmt.Sprintf("---\nname: %s\ndescription: desc\n---\nBody\n", name)
			if _, err := handler.ParseAndValidateSkillMarkdown(md); err == nil {
				t.Fatalf("expected invalid spec name %q to fail", name)
			}
		}
	})

	t.Run("yaml alias bomb and deep nesting rejected", func(t *testing.T) {
		aliasBomb := "---\nname: safe-skill\ndescription: ok\nmetadata:\n  a: &a [\"x\", \"x\"]\n  b: *a\n---\nBody\n"
		if _, err := handler.ParseAndValidateSkillMarkdown(aliasBomb); err == nil {
			t.Fatal("expected YAML alias bomb to fail")
		}
		deep := "---\nname: safe-skill\ndescription: ok\nmetadata:\n"
		for i := 0; i < 20; i++ {
			deep += strings.Repeat("  ", i+1) + fmt.Sprintf("k%d:\n", i)
		}
		deep += strings.Repeat("  ", 21) + "v: 1\n---\nBody\n"
		if _, err := handler.ParseAndValidateSkillMarkdown(deep); err == nil {
			t.Fatal("expected deep YAML nesting to fail")
		}
	})

	t.Run("field bounds and type checks", func(t *testing.T) {
		longDesc := strings.Repeat("x", handler.MaxSpecDescriptionLength+1)
		if _, err := handler.ParseAndValidateSkillMarkdown(fmt.Sprintf("---\nname: ok-skill\ndescription: %s\n---\nBody\n", longDesc)); err == nil {
			t.Fatal("expected oversized description to fail")
		}
		longCompat := strings.Repeat("x", handler.MaxSpecCompatibilityLength+1)
		if _, err := handler.ParseAndValidateSkillMarkdown(fmt.Sprintf("---\nname: ok-skill\ndescription: ok\ncompatibility: %s\n---\nBody\n", longCompat)); err == nil {
			t.Fatal("expected oversized compatibility to fail")
		}
		badBool := "---\nname: ok-skill\ndescription: ok\ndisable-model-invocation: \"yes\"\n---\nBody\n"
		if _, err := handler.ParseAndValidateSkillMarkdown(badBool); err == nil {
			t.Fatal("expected non-boolean disable-model-invocation to fail")
		}
	})

	t.Run("roundtrip elitea metadata spec keys and manifest hash determinism", func(t *testing.T) {
		inputMD := `---
name: spec-skill
description: Spec roundtrip skill
license: Apache-2.0
compatibility: Claude Code 1.0+
allowed-tools: Bash(git:*) Read
disable-model-invocation: true
user-invocable: false
argument-hint: "<branch>"
custom-ext: kept
metadata:
  elitea-tags:
    - review
    - go
  elitea-model: gpt-4o
  elitea-temperature: 0.2
  elitea-max-tokens: 2048
  elitea-reasoning-effort: medium
  elitea-ignore-project-context: true
  author: acme
---
# Step 1
Inspect the diff.
`
		doc, err := handler.ParseAndValidateSkillMarkdown(inputMD)
		if err != nil {
			t.Fatalf("ParseAndValidateSkillMarkdown: %v", err)
		}
		if doc.Frontmatter["disable-model-invocation"] != true || doc.Frontmatter["user-invocable"] != false || doc.Frontmatter["argument-hint"] != "<branch>" {
			t.Fatalf("missing spec toggles in Frontmatter: %+v", doc.Frontmatter)
		}
		llm, _ := doc.RunSettings["llm_settings"].(map[string]any)
		if llm["model_name"] != "gpt-4o" || doc.RunSettings["ignore_project_context"] != true {
			t.Fatalf("missing run_settings: %+v", doc.RunSettings)
		}
		if len(doc.Tags) != 2 || doc.Tags[0] != "review" {
			t.Fatalf("unexpected tags: %+v", doc.Tags)
		}
		wantUnused := []string{"allowed-tools", "compatibility", "custom-ext", "metadata"}
		if strings.Join(doc.UnusedKeys, ",") != strings.Join(wantUnused, ",") {
			t.Fatalf("expected unused keys %v, got %v", wantUnused, doc.UnusedKeys)
		}
		sk := handler.Skill{
			Name:        doc.Name,
			Description: doc.Description,
			VersionDetails: &handler.SkillVersion{
				Name:         "base",
				Instructions: doc.Body,
				Tags:         doc.Tags,
				Frontmatter:  doc.Frontmatter,
				RunSettings:  doc.RunSettings,
			},
		}
		exported, err := handler.ComposeExportSkillMD(sk)
		if err != nil {
			t.Fatalf("ComposeExportSkillMD: %v", err)
		}
		reparsed, err := handler.ParseAndValidateSkillMarkdown(exported)
		if err != nil {
			t.Fatalf("reparse exported MD: %v\nMD:\n%s", err, exported)
		}
		reparsedLLM, _ := reparsed.RunSettings["llm_settings"].(map[string]any)
		if reparsed.Frontmatter["license"] != "Apache-2.0" || reparsed.Frontmatter["disable-model-invocation"] != true || reparsedLLM["model_name"] != "gpt-4o" {
			t.Fatalf("roundtrip mismatch: %+v / %+v", reparsed.Frontmatter, reparsed.RunSettings)
		}

		eA, _ := handler.BuildSkillFileEntry("references/a.md", []byte("alpha"))
		eB, _ := handler.BuildSkillFileEntry("scripts/b.py", []byte("beta"))
		h1 := handler.ComputeManifestSHA256([]handler.SkillFileEntry{eB.Entry, eA.Entry})
		h2 := handler.ComputeManifestSHA256([]handler.SkillFileEntry{eA.Entry, eB.Entry})
		if h1 == "" || h1 != h2 {
			t.Fatalf("ComputeManifestSHA256 not order-independent: %q vs %q", h1, h2)
		}
	})
}

type mockPackageFilesRepo struct {
	entries map[string]handler.SkillPackageFileData
	err     error
}

func newMockPackageFilesRepo() *mockPackageFilesRepo {
	return &mockPackageFilesRepo{entries: map[string]handler.SkillPackageFileData{}}
}

func (m *mockPackageFilesRepo) ListVersionFiles(_ context.Context, _, _, _ string) ([]handler.SkillFileEntry, error) {
	if m.err != nil {
		return nil, m.err
	}
	out := make([]handler.SkillFileEntry, 0, len(m.entries))
	for _, item := range m.entries {
		out = append(out, item.Entry)
	}
	return out, nil
}

func (m *mockPackageFilesRepo) GetVersionFile(_ context.Context, _, _, _, path string) (handler.SkillFileEntry, []byte, error) {
	if m.err != nil {
		return handler.SkillFileEntry{}, nil, m.err
	}
	item, ok := m.entries[strings.ToLower(path)]
	if !ok {
		return handler.SkillFileEntry{}, nil, apierr.NotFound("skill file not found")
	}
	return item.Entry, item.Data, nil
}

func (m *mockPackageFilesRepo) PutVersionFile(_ context.Context, _, _, _, path string, data []byte) (handler.SkillFileEntry, error) {
	if m.err != nil {
		return handler.SkillFileEntry{}, m.err
	}
	entry, err := handler.BuildSkillFileEntry(path, data)
	if err != nil {
		return handler.SkillFileEntry{}, err
	}
	m.entries[entry.Entry.PathLower] = entry
	return entry.Entry, nil
}

func (m *mockPackageFilesRepo) RenameVersionFile(_ context.Context, _, _, _, oldPath, newPath string) (handler.SkillFileEntry, error) {
	item, ok := m.entries[strings.ToLower(oldPath)]
	if !ok {
		return handler.SkillFileEntry{}, apierr.NotFound("skill file not found")
	}
	delete(m.entries, strings.ToLower(oldPath))
	item.Entry.Path = newPath
	item.Entry.PathLower = strings.ToLower(newPath)
	m.entries[item.Entry.PathLower] = item
	return item.Entry, nil
}

func (m *mockPackageFilesRepo) DeleteVersionFile(_ context.Context, _, _, _, path string) error {
	key := strings.ToLower(path)
	if _, ok := m.entries[key]; !ok {
		return apierr.NotFound("skill file not found")
	}
	delete(m.entries, key)
	return nil
}

func (m *mockPackageFilesRepo) ImportSkillPackage(_ context.Context, projectID string, _ objectids.UserID, pkg handler.SkillPackageImport) (handler.Skill, error) {
	for _, f := range pkg.Files {
		m.entries[f.Entry.PathLower] = f
	}
	var list []handler.SkillFileEntry
	for _, f := range pkg.Files {
		list = append(list, f.Entry)
	}
	return handler.Skill{
		ID:          "99",
		ProjectID:   projectID,
		Name:        pkg.Name,
		Description: pkg.Description,
		VersionDetails: &handler.SkillVersion{
			ID:             "199",
			Name:           "base",
			Instructions:   pkg.Instructions,
			Tags:           pkg.Tags,
			Frontmatter:    pkg.Frontmatter,
			RunSettings:    pkg.RunSettings,
			ManifestSHA256: pkg.ManifestSHA256,
			Files:          list,
		},
		UnusedFrontmatterKeys: pkg.UnusedKeys,
	}, nil
}

func (m *mockPackageFilesRepo) ImportPluginPackages(ctx context.Context, projectID string, authorID objectids.UserID, pkgs []handler.SkillPackageImport) ([]handler.Skill, error) {
	out := make([]handler.Skill, 0, len(pkgs))
	for i, p := range pkgs {
		sk, err := m.ImportSkillPackage(ctx, projectID, authorID, p)
		if err != nil {
			return nil, err
		}
		sk.ID = fmt.Sprintf("%d", 100+i)
		out = append(out, sk)
	}
	return out, nil
}

func (m *mockPackageFilesRepo) ExportVersionPackage(_ context.Context, projectID, skillID, versionID string) (handler.SkillExportPackage, error) {
	files := make([]handler.SkillPackageFileData, 0, len(m.entries))
	for _, f := range m.entries {
		files = append(files, f)
	}
	return handler.SkillExportPackage{
		Skill: handler.Skill{
			ID:        skillID,
			ProjectID: projectID,
			Name:      "zip-skill",
			VersionDetails: &handler.SkillVersion{
				ID:           versionID,
				Name:         "base",
				Instructions: "# Body\n",
			},
		},
		Files: files,
	}, nil
}

func mountPackageFileRouter(h *handler.Handler) chi.Router {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", Email: "u@example.com"})))
		})
	})
	r.Get("/elitea_core/skill_files/{mode}/{projectID}/{skillID}/{versionID}", h.ListFiles)
	r.Get("/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", h.GetFile)
	r.Put("/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", h.PutFile)
	r.Patch("/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", h.RenameFile)
	r.Delete("/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", h.DeleteFile)
	r.Post("/elitea_core/skill_import/{mode}/{projectID}", h.Import)
	r.Get("/elitea_core/skill_export/{mode}/{projectID}/{skillID}", h.Export)
	return r
}

func TestHTTP_PackageFileLifecycleHeadersAndImportExport(t *testing.T) {
	repo := &mockSkillRepo{}
	filesRepo := newMockPackageFilesRepo()
	h := handler.NewHandler(repo, handler.WithPackageFiles(filesRepo))
	r := mountPackageFileRouter(h)

	// 1. PUT JSON file
	req := httptest.NewRequest(http.MethodPut, "/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md", strings.NewReader(`{"content":"# Guide\n"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. PUT oversized file -> 413
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "big.bin")
	_, _ = fw.Write(bytes.Repeat([]byte("a"), int(handler.MaxFileSizeBytes)+1))
	_ = mw.Close()
	req = httptest.NewRequest(http.MethodPut, "/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/assets/big.bin", &mp)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for limit+1 upload, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Raw encoded traversal %2F refused
	req = httptest.NewRequest(http.MethodGet, "/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references%2Fguide.md", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for %%2F path, got %d", rec.Code)
	}

	// 4. GET file checks nosniff, sandbox CSP, ETag
	req = httptest.NewRequest(http.MethodGet, "/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status=%d", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("missing security headers: %v", rec.Header())
	}
	sum := sha256.Sum256([]byte("# Guide\n"))
	expectedETag := fmt.Sprintf(`"%s"`, hex.EncodeToString(sum[:]))
	if rec.Header().Get("ETag") != expectedETag {
		t.Fatalf("ETag=%q want %q", rec.Header().Get("ETag"), expectedETag)
	}

	// 5. LIST, PATCH rename, DELETE
	req = httptest.NewRequest(http.MethodGet, "/elitea_core/skill_files/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "references/guide.md") {
		t.Fatalf("LIST failed: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPatch, "/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md", strings.NewReader(`{"new_path":"references/renamed.md"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "references/renamed.md") {
		t.Fatalf("PATCH rename failed: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodDelete, "/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/renamed.md", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("DELETE failed: %d %s", rec.Code, rec.Body.String())
	}

	// 6. ZIP Import then ZIP Export
	sampleEntry, _ := handler.BuildSkillFileEntry("scripts/tool.sh", []byte("echo hi\n"))
	zBytes, err := handler.BuildSkillZIP("zip-skill", "---\nname: zip-skill\ndescription: zip test\n---\n# Body\n", []handler.SkillPackageFileData{sampleEntry})
	if err != nil {
		t.Fatalf("BuildSkillZIP: %v", err)
	}
	mp.Reset()
	mw = multipart.NewWriter(&mp)
	fw, _ = mw.CreateFormFile("file", "zip-skill.skill")
	_, _ = fw.Write(zBytes)
	_ = mw.Close()
	req = httptest.NewRequest(http.MethodPost, "/elitea_core/skill_import/prompt_lib/00000000-0000-0000-0000-000000000001", &mp)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("Import .skill status=%d body=%s", rec.Code, rec.Body.String())
	}
	var imported map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &imported); err != nil {
		t.Fatalf("decode import resp: %v", err)
	}

	req = httptest.NewRequest(http.MethodGet, "/elitea_core/skill_export/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000099", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("expected zip export, got status=%d content-type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

// patchEntryUncompressedSize rewrites the central-directory uncompressed-size field on the targeted
// entry so archive/zip reports an under-reported UncompressedSize64 header while the compressed
// payload still decompresses past the cumulative budget or bomb threshold.
func patchEntryUncompressedSize(t *testing.T, raw []byte, targetName string, reportedSize uint32) []byte {
	t.Helper()
	out := bytes.Clone(raw)
	eocdSig := []byte{0x50, 0x4b, 0x05, 0x06}
	eocdIdx := bytes.LastIndex(out, eocdSig)
	if eocdIdx < 0 || eocdIdx+22 > len(out) {
		t.Fatalf("missing ZIP EOCD record")
	}
	cdOffset := int(binary.LittleEndian.Uint32(out[eocdIdx+16 : eocdIdx+20]))
	pos := cdOffset
	found := false
	for pos+46 <= eocdIdx {
		if string(out[pos:pos+4]) != "PK\x01\x02" {
			t.Fatalf("unexpected central directory signature at %d", pos)
		}
		nameLen := int(binary.LittleEndian.Uint16(out[pos+28 : pos+30]))
		extraLen := int(binary.LittleEndian.Uint16(out[pos+30 : pos+32]))
		commentLen := int(binary.LittleEndian.Uint16(out[pos+32 : pos+34]))
		entryName := string(out[pos+46 : pos+46+nameLen])
		if entryName == targetName {
			binary.LittleEndian.PutUint32(out[pos+24:pos+28], reportedSize)
			found = true
		}
		pos += 46 + nameLen + extraLen + commentLen
	}
	if !found {
		t.Fatalf("target entry %q not found in ZIP", targetName)
	}
	return out
}

// makeBoundedRatioBytes generates n bytes that deflate roughly ~8x (well below the 200x bomb
// threshold while keeping raw ZIP archives well below MaxUploadZIPBytes).
func makeBoundedRatioBytes(n int, seed uint64) []byte {
	buf := make([]byte, n)
	x := seed | 1
	for off := 0; off < len(buf); off += 32768 {
		end := off + 4096
		if end > len(buf) {
			end = len(buf)
		}
		for i := off; i+8 <= end; i += 8 {
			x ^= x << 13
			x ^= x >> 7
			x ^= x << 17
			binary.LittleEndian.PutUint64(buf[i:i+8], x)
		}
	}
	return buf
}

func makeBoundedRatioASCII(n int, seed uint64) []byte {
	buf := bytes.Repeat([]byte{'a'}, n)
	x := seed | 1
	for off := 0; off < len(buf); off += 32768 {
		end := off + 4096
		if end > len(buf) {
			end = len(buf)
		}
		for i := off; i < end; i++ {
			x = x*6364136223846793005 + 1442695040888963407
			buf[i] = byte('a' + ((x >> 32) % 26))
		}
	}
	return buf
}

func TestReadSkillAndPluginZIP_CumulativeBudgetAndForgedHeaderSizes(t *testing.T) {
	validSkillMD := []byte("---\nname: budget-skill\ndescription: budget test\n---\nBody\n")
	chunkA := makeBoundedRatioBytes(8*1024*1024, 1)
	chunkB := makeBoundedRatioBytes(8*1024*1024, 2)
	chunkC := makeBoundedRatioBytes(8*1024*1024, 3)
	chunkD := makeBoundedRatioBytes(8*1024*1024, 4)

	t.Run("ReadSkillZIP enforces cumulative remainingBudget when SKILL.md + pkgFiles exceed MaxPackageSizeBytes", func(t *testing.T) {
		largeMD := append([]byte("---\nname: budget-skill\ndescription: budget test\n---\n"), makeBoundedRatioASCII(8*1024*1024, 9)...)
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "SKILL.md", body: largeMD, mode: 0o644},
			{name: "assets/a.bin", body: chunkA, mode: 0o644},
			{name: "assets/b.bin", body: chunkB, mode: 0o644},
			{name: "assets/c.bin", body: chunkC, mode: 0o644},
		})
		_, _, err := handler.ReadSkillZIP(raw)
		if err == nil {
			t.Fatal("expected cumulative remainingBudget overflow error")
		}
		var ae *apierr.APIError
		if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || !strings.Contains(err.Error(), "30.0 MB limit") {
			t.Fatalf("expected 400 BadRequest mentioning 30.0 MB limit, got %v", err)
		}
	})

	t.Run("ReadSkillZIP rejects forged under-reported header sizes", func(t *testing.T) {
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "assets/a.bin", body: chunkA, mode: 0o644},
			{name: "assets/b.bin", body: chunkB, mode: 0o644},
			{name: "assets/c.bin", body: chunkC, mode: 0o644},
			{name: "assets/d.bin", body: chunkD, mode: 0o644},
		})
		forged := patchEntryUncompressedSize(t, raw, "assets/d.bin", 64)
		_, _, err := handler.ReadSkillZIP(forged)
		if err == nil {
			t.Fatal("expected forged-header ZIP entry to fail closed")
		}
		var ae *apierr.APIError
		if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest {
			t.Fatalf("expected 400 BadRequest for forged-header entry, got %v", err)
		}
	})

	t.Run("ReadPluginZIP rejects forged under-reported command header pushing archive past budget", func(t *testing.T) {
		pluginJSON := []byte(`{"name":"big-plugin"}`)
		cmdHeader := "---\ndescription: Large command\n---\n"
		largeCmd := append([]byte(cmdHeader), makeBoundedRatioASCII(7*1024*1024, 5)...)
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: ".claude-plugin/plugin.json", body: pluginJSON, mode: 0o644},
			{name: "skills/alpha/SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "skills/alpha/assets/a.bin", body: chunkA, mode: 0o644},
			{name: "skills/alpha/assets/b.bin", body: chunkB, mode: 0o644},
			{name: "skills/alpha/assets/c.bin", body: chunkC, mode: 0o644},
			{name: "commands/huge.md", body: largeCmd, mode: 0o644},
		})
		forged := patchEntryUncompressedSize(t, raw, "commands/huge.md", 64)
		_, _, err := handler.ReadPluginZIP(forged)
		if err == nil {
			t.Fatal("expected ReadPluginZIP forged-header rejection")
		}
		var ae *apierr.APIError
		if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest {
			t.Fatalf("expected 400 BadRequest for ReadPluginZIP forged-header command, got %v", err)
		}
	})

	t.Run("ReadSkillZIP rejects high-ratio entry with forged small header size", func(t *testing.T) {
		zeros := bytes.Repeat([]byte{0}, 2*1024*1024)
		raw := buildRawZIP(t, []struct {
			name          string
			body          []byte
			mode          os.FileMode
			externalAttrs uint32
			flags         uint16
			method        uint16
			dir           bool
		}{
			{name: "SKILL.md", body: validSkillMD, mode: 0o644},
			{name: "assets/bomb.bin", body: zeros, mode: 0o644},
		})
		forged := patchEntryUncompressedSize(t, raw, "assets/bomb.bin", 16)
		_, _, err := handler.ReadSkillZIP(forged)
		var ae *apierr.APIError
		if err == nil || !errors.As(err, &ae) || ae.Status != http.StatusBadRequest {
			t.Fatalf("expected 400 BadRequest forged-header high-ratio rejection, got %v", err)
		}
	})
}

func TestValidateRunSettings_RejectsUnknownKeysAndNonFiniteFloats(t *testing.T) {
	if _, err := handler.ValidateRunSettings(map[string]any{"unknown_top": 1}); err == nil {
		t.Fatal("expected unknown top-level key to fail")
	}
	if _, err := handler.ValidateRunSettings(map[string]any{
		"llm_settings": map[string]any{"unknown_nested": true},
	}); err == nil {
		t.Fatal("expected unknown llm_settings key to fail")
	}
	if _, err := handler.ValidateRunSettings(map[string]any{
		"model_selection": map[string]any{"unknown_sel": "x"},
	}); err == nil {
		t.Fatal("expected unknown model_selection key to fail")
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := handler.ValidateRunSettings(map[string]any{
			"llm_settings": map[string]any{"temperature": bad},
		}); err == nil {
			t.Fatalf("expected non-finite temperature %v to fail", bad)
		}
	}
	if clean, err := handler.ValidateRunSettings(map[string]any{
		"llm_settings": map[string]any{"temperature": 0.5, "max_tokens": 1024},
	}); err != nil || clean == nil {
		t.Fatalf("expected valid run_settings to pass, got err=%v", err)
	}
}

func TestNULByteRejection_MarkdownCommandArchiveAndImport(t *testing.T) {
	withNulMD := "---\nname: valid-name\ndescription: valid desc\n---\nHello\x00world\n"
	if _, err := handler.ParseAndValidateSkillMarkdown(withNulMD); err == nil {
		t.Fatal("expected ParseAndValidateSkillMarkdown to reject NUL bytes")
	}
	cmdWithNul := "---\ndescription: cmd\n---\nBody\x00\n"
	if _, err := handler.CommandToSkillDocument("my-cmd", cmdWithNul); err == nil {
		t.Fatal("expected CommandToSkillDocument to reject NUL bytes")
	}

	raw := buildRawZIP(t, []struct {
		name          string
		body          []byte
		mode          os.FileMode
		externalAttrs uint32
		flags         uint16
		method        uint16
		dir           bool
	}{
		{name: "SKILL.md", body: []byte(withNulMD), mode: 0o644},
	})
	if _, _, err := handler.ReadSkillZIP(raw); err == nil {
		t.Fatal("expected ReadSkillZIP to reject SKILL.md with NUL byte")
	}

	// HTTP Import of .md with NUL byte -> 400 Bad Request
	repo := &mockSkillRepo{}
	filesRepo := newMockPackageFilesRepo()
	h := handler.NewHandler(repo, handler.WithPackageFiles(filesRepo))
	r := mountPackageFileRouter(h)
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "skill.md")
	_, _ = fw.Write([]byte(withNulMD))
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/elitea_core/skill_import/prompt_lib/00000000-0000-0000-0000-000000000001", &mp)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for .md import with NUL byte, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHTTP_CreateAndCreateVersionBodyCapAndExportRowID(t *testing.T) {
	repo := &mockSkillRepo{}
	filesRepo := newMockPackageFilesRepo()
	h := handler.NewHandler(repo, handler.WithPackageFiles(filesRepo))

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", Email: "u@example.com"})))
		})
	})
	r.Post("/elitea_core/skills/prompt_lib/{projectID}", h.Create)
	r.Post("/elitea_core/skills/prompt_lib/{projectID}/{skillID}/versions", h.CreateVersion)
	r.Get("/elitea_core/skill_export/prompt_lib/{projectID}/{skillID}", h.Export)
	r.Get("/elitea_core/skill_export/prompt_lib/{projectID}/{skillID}/{versionID}", h.Export)

	oversized := `{"name":"x","description":"y","instructions":"` + strings.Repeat("a", (1<<20)+64) + `"}`
	for _, url := range []string{"/elitea_core/skills/prompt_lib/00000000-0000-0000-0000-000000000001", "/elitea_core/skills/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/versions"} {
		req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(oversized))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s oversized JSON status=%d, want 413; body=%s", url, rec.Code, rec.Body.String())
		}
	}

	for _, badExport := range []string{
		"/elitea_core/skill_export/prompt_lib/00000000-0000-0000-0000-000000000001/not-a-guid",
		"/elitea_core/skill_export/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/not-a-guid",
	} {
		req := httptest.NewRequest(http.MethodGet, badExport, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s invalid rowID status=%d, want 404; body=%s", badExport, rec.Code, rec.Body.String())
		}
	}
}

func TestCheckExpectedManifestComparesTheFilesOfTheVersion(t *testing.T) {
	built, err := handler.BuildSkillFileEntry("references/a.md", []byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	files := []handler.SkillFileEntry{built.Entry}
	manifest := handler.ComputeManifestSHA256(files)

	ctx := handler.WithExpectedManifest(context.Background(), manifest)
	expected, guarded := handler.ExpectedManifest(ctx)
	if !guarded || expected != manifest {
		t.Fatalf("expected manifest not carried: %q %v", expected, guarded)
	}
	if err := handler.CheckExpectedManifest(expected, files); err != nil {
		t.Fatalf("same files must pass: %v", err)
	}
	if err := handler.CheckExpectedManifest(expected, nil); !errors.Is(err, handler.ErrSkillManifestChanged) {
		t.Fatalf("other files must refuse: %v", err)
	}
	if err := handler.CheckExpectedManifest("", files); !errors.Is(err, handler.ErrSkillManifestChanged) {
		t.Fatalf("an empty expectation means no files: %v", err)
	}
	if err := handler.CheckExpectedManifest("", nil); err != nil {
		t.Fatalf("no files and no expectation must pass: %v", err)
	}
	if _, guarded := handler.ExpectedManifest(context.Background()); guarded {
		t.Fatal("a plain context must not be guarded")
	}
}
