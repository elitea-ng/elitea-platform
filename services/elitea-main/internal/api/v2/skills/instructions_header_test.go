package skills_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
)

// pastedSkillMD is the SKILL.md of issues #3698-#3700, pasted whole into Instructions.
const pastedSkillMD = "---\n" +
	"name: pasted-skill-example\n" +
	"description: Skill pasted from a full SKILL.md file\n" +
	"license: MIT\n" +
	"version: 1.0.0\n" +
	"---\n\n" +
	"# Pasted body\n- one\n- two"

func serveJSON(t *testing.T, repo *mockSkillRepo, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	setupSkillsRouter(repo).ServeHTTP(rec, req)
	return rec
}

// #3698: a create whose instructions start with a header stores only the body;
// the header fills the empty description, the typed name wins, and the extra
// keys land in the version frontmatter.
func TestSkillCreate_LiftsInstructionsHeader(t *testing.T) {
	repo := &mockSkillRepo{}
	rec := serveJSON(t, repo, http.MethodPost, "/api/v2/projects/proj-1/skills/", map[string]any{
		"name":        "typed-name",
		"description": "",
		"versions":    []map[string]any{{"name": "base", "instructions": pastedSkillMD, "tags": []string{}}},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	got := repo.skills[0]
	if got.Instructions != "# Pasted body\n- one\n- two" {
		t.Errorf("instructions = %q, want the body only", got.Instructions)
	}
	if got.Name != "typed-name" {
		t.Errorf("name = %q, want the request's own name to win", got.Name)
	}
	if got.Description != "Skill pasted from a full SKILL.md file" {
		t.Errorf("description = %q, want the header to fill the empty description", got.Description)
	}
	if got.VersionDetails == nil {
		t.Fatalf("version details = nil, want the header's license and version as frontmatter")
	}
	if fm := got.VersionDetails.Frontmatter; fm["license"] != "MIT" || fm["version"] != "1.0.0" {
		t.Errorf("frontmatter = %v, want license MIT and version 1.0.0", fm)
	}
	if _, leaked := got.VersionDetails.Frontmatter["name"]; leaked {
		t.Errorf("frontmatter = %v, name is a skill column, not frontmatter", got.VersionDetails.Frontmatter)
	}
}

// #3698: an update keeps the request's frontmatter values over the header's.
func TestSkillUpdate_LiftsInstructionsHeaderRequestWins(t *testing.T) {
	repo := &mockSkillRepo{}
	rec := serveJSON(t, repo, http.MethodPut, "/api/v2/projects/proj-1/skills/s-1", map[string]any{
		"name":             "",
		"description":      "Typed description",
		"instructions":     pastedSkillMD,
		"tags":             []string{"kept"},
		"frontmatter_json": map[string]any{"license": "Apache-2.0"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	var got handler.Skill
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Name != "pasted-skill-example" || got.Description != "Typed description" {
		t.Errorf("name/description = %q/%q, want header name and typed description", got.Name, got.Description)
	}
	if strings.Contains(got.Instructions, "---") {
		t.Errorf("instructions = %q, want the header lifted out", got.Instructions)
	}
	if len(got.Tags) != 1 || got.Tags[0] != "kept" {
		t.Errorf("tags = %v, want the request's tags", got.Tags)
	}
	if fm := got.VersionDetails.Frontmatter; fm["license"] != "Apache-2.0" || fm["version"] != "1.0.0" {
		t.Errorf("frontmatter = %v, want the request's license and the header's version", fm)
	}
}

// #3698: an update that sends no frontmatter_json keeps every stored key; the
// header only adds keys the stored version lacks (stored values win).
func TestSkillUpdate_HeaderWithoutFrontmatterKeepsStoredKeys(t *testing.T) {
	for _, tc := range []struct {
		name, path, versionName string
	}{
		{"base", "/api/v2/projects/proj-1/skills/s-1", "base"},
		{"named version", "/api/v2/projects/proj-1/skills/s-1/v-2", "v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := map[string]any{"license": "Apache-2.0", "allowed-tools": "Read"}
			repo := &mockSkillRepo{skills: []handler.Skill{{
				ID: "s-1", Name: "reviewer", Description: "d",
				Versions: []handler.SkillVersion{
					{ID: "v-base", Name: "base", Frontmatter: stored},
					{ID: "v-2", Name: "v2", Frontmatter: stored},
				},
			}}}
			rec := serveJSON(t, repo, http.MethodPut, tc.path, map[string]any{
				"name": "reviewer", "description": "d", "instructions": pastedSkillMD, "tags": []string{},
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
			}
			var got handler.Skill
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got.VersionDetails == nil {
				t.Fatalf("version details = nil, want the merged frontmatter written")
			}
			fm := got.VersionDetails.Frontmatter
			if fm["license"] != "Apache-2.0" || fm["allowed-tools"] != "Read" || fm["version"] != "1.0.0" {
				t.Errorf("frontmatter = %v, want stored license and allowed-tools kept and the header's version added", fm)
			}
		})
	}
}

// #3698: Markdown that opens with a rule, and a header that is not YAML, stay
// in the instructions untouched.
func TestSkillCreate_LeavesNonHeaderBlocksInInstructions(t *testing.T) {
	for _, instructions := range []string{
		"---\nIntro paragraph\n---\nBody",
		"---\nname: [unclosed\n---\nBody",
		"---\nno closing rule",
	} {
		repo := &mockSkillRepo{}
		rec := serveJSON(t, repo, http.MethodPost, "/api/v2/projects/proj-1/skills/", map[string]any{
			"name": "a-skill", "description": "d", "instructions": instructions,
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("%q: status = %d, body: %s", instructions, rec.Code, rec.Body.String())
		}
		if repo.skills[0].Instructions != instructions {
			t.Errorf("instructions = %q, want %q unchanged", repo.skills[0].Instructions, instructions)
		}
	}
}

// A header with an invalid spec field is refused as SKILL.md import refuses it.
func TestSkillCreate_RejectsInvalidInstructionsHeader(t *testing.T) {
	repo := &mockSkillRepo{}
	rec := serveJSON(t, repo, http.MethodPost, "/api/v2/projects/proj-1/skills/", map[string]any{
		"name": "a-skill", "description": "d", "instructions": "---\nname: x\nlicense: 5\n---\nBody",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

// #3698: a new version lifts the header too; its name never renames the skill.
func TestSkillCreateVersion_LiftsInstructionsHeader(t *testing.T) {
	repo := &mockSkillRepo{skills: []handler.Skill{{ID: "s-1", Name: "reviewer"}}}
	rec := serveJSON(t, repo, http.MethodPost, "/api/v2/projects/proj-1/skills/s-1/versions", map[string]any{
		"name": "v2", "instructions": "---\nname: other\ntags: [a]\n---\nnew content",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	v := repo.skills[0].Versions[0]
	if v.Instructions != "new content" || len(v.Tags) != 1 || v.Tags[0] != "a" {
		t.Errorf("version = %+v, want body only and the header's tags", v)
	}
	if repo.skills[0].Name != "reviewer" {
		t.Errorf("skill name = %q, want it unchanged", repo.skills[0].Name)
	}
}

// #3700: a skill stored with a header in its instructions exports ONE header;
// the stored name and description win and the header's other keys are merged.
func TestSkillExport_StoredInstructionsHeaderIsMergedNotDuplicated(t *testing.T) {
	repo := &mockSkillRepo{skills: []handler.Skill{{
		ID: "s-1", Name: "qa5-fm-ng-1150", Description: "Pasted SKILL.md probe 1150",
		Instructions: pastedSkillMD,
		VersionDetails: &handler.SkillVersion{
			Name:        "base",
			Frontmatter: map[string]any{"license": "Apache-2.0"},
		},
	}}}
	req := httptest.NewRequest(http.MethodGet, "/api/v2/projects/proj-1/skills/export/s-1", nil)
	rec := httptest.NewRecorder()
	setupSkillsRouter(repo).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	rules := 0
	for _, line := range strings.Split(out, "\n") {
		if line == "---" {
			rules++
		}
	}
	if rules != 2 {
		t.Errorf("export has %d '---' lines, want one header (2):\n%s", rules, out)
	}
	for _, want := range []string{"name: qa5-fm-ng-1150", "description: Pasted SKILL.md probe 1150", "license: Apache-2.0", "version: 1.0.0", "# Pasted body"} {
		if !strings.Contains(out, want) {
			t.Errorf("export lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pasted-skill-example") || strings.Contains(out, "license: MIT") {
		t.Errorf("export carries the stored header's values over the skill's own:\n%s", out)
	}

	// The export reads back through import as the same skill.
	doc, err := handler.ParseAndValidateSkillMarkdown(out)
	if err != nil {
		t.Fatalf("re-import: %v", err)
	}
	if doc.Name != "qa5-fm-ng-1150" || doc.Body != "# Pasted body\n- one\n- two" {
		t.Errorf("re-import = %+v", doc)
	}
}

// Review of #3727: a new version whose instructions are only a header is
// refused; empty instructions would otherwise clone base.
func TestSkillCreateVersion_RefusesHeaderOnlyInstructions(t *testing.T) {
	repo := &mockSkillRepo{skills: []handler.Skill{{ID: "s-1", Name: "reviewer"}}}
	rec := serveJSON(t, repo, http.MethodPost, "/api/v2/projects/proj-1/skills/s-1/versions", map[string]any{
		"name": "v2", "instructions": "---\nname: x\nlicense: MIT\n---",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
	if repo.createVersionCalls != 0 {
		t.Errorf("CreateVersion reached the repository %d times, want 0", repo.createVersionCalls)
	}
}

// A header name taken into an empty Name must pass the SKILL.md name rule.
func TestSkillCreate_RefusesInvalidHeaderName(t *testing.T) {
	repo := &mockSkillRepo{}
	rec := serveJSON(t, repo, http.MethodPost, "/api/v2/projects/proj-1/skills/", map[string]any{
		"name": "", "description": "d", "instructions": "---\nname: Anthropic Helper\n---\nbody",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

// An explicit tags: [] clears tags; a header's tags only fill tags not sent.
func TestSkillUpdate_ExplicitEmptyTagsAreNotRefilledFromHeader(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
		want int
	}{
		{"explicit empty", map[string]any{"name": "a-skill", "description": "d", "tags": []string{}, "frontmatter_json": map[string]any{}}, 0},
		{"omitted", map[string]any{"name": "a-skill", "description": "d", "frontmatter_json": map[string]any{}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &mockSkillRepo{}
			tc.body["instructions"] = "---\nname: a-skill\ntags: [x]\n---\nBody"
			rec := serveJSON(t, repo, http.MethodPut, "/api/v2/projects/proj-1/skills/s-1", tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
			}
			var got handler.Skill
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if len(got.Tags) != tc.want {
				t.Errorf("tags = %v, want %d", got.Tags, tc.want)
			}
		})
	}
}

// A version-scoped update never takes the skill's name from a header.
func TestSkillUpdate_VersionScopedHeaderDoesNotRenameSkill(t *testing.T) {
	repo := &mockSkillRepo{skills: []handler.Skill{{
		ID: "s-1", Name: "reviewer", Description: "d",
		Versions: []handler.SkillVersion{{ID: "v-2", Name: "v2"}},
	}}}
	rec := serveJSON(t, repo, http.MethodPut, "/api/v2/projects/proj-1/skills/s-1/v-2", map[string]any{
		"name": "", "description": "d", "instructions": "---\nname: renamed\n---\nBody", "frontmatter_json": map[string]any{},
	})
	if repo.skills[0].Name == "renamed" {
		t.Fatalf("skill renamed from a version-scoped header (status %d)", rec.Code)
	}
}

// Export keeps header-only stored instructions as the body: an empty body
// would make a file import refuses.
func TestSkillExport_HeaderOnlyInstructionsStayTheBody(t *testing.T) {
	repo := &mockSkillRepo{skills: []handler.Skill{{
		ID: "s-1", Name: "a-skill", Description: "d", Instructions: "---\nname: old\n---",
	}}}
	req := httptest.NewRequest(http.MethodGet, "/api/v2/projects/proj-1/skills/export/s-1", nil)
	rec := httptest.NewRecorder()
	setupSkillsRouter(repo).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if _, err := handler.ParseAndValidateSkillMarkdown(rec.Body.String()); err != nil {
		t.Fatalf("export does not re-import: %v\n%s", err, rec.Body.String())
	}
}
