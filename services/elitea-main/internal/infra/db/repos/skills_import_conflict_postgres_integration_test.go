package repos

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The PostgreSQL acceptance suite of the import conflict choice (client
// contract 1.151): the name check, ask, duplicate and replace, and the restore
// that undoes a replace. Each test asserts what a fresh read finds.

type importFixture struct {
	t    *testing.T
	pool *pgxpool.Pool
	repo *SkillsRepo
	ctx  context.Context
}

func newImportFixture(t *testing.T) *importFixture {
	t.Helper()
	pool := newSkillsTestPool(t)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001"}), 90*time.Second)
	t.Cleanup(cancel)
	return &importFixture{t: t, pool: pool, repo: NewSkillsRepo(pool).WithObjectStore(newMemSkillObjectStore()), ctx: ctx}
}

func (f *importFixture) create(name, instructions string, tags ...string) skills.Skill {
	f.t.Helper()
	sk, err := f.repo.Create(f.ctx, skillsProject, skills.Skill{AuthorID: objectids.UserIDFromTestNumber(1), Name: name, Description: "old description", Instructions: instructions, Tags: tags})
	if err != nil {
		f.t.Fatalf("create %q: %v", name, err)
	}
	return sk
}

func (f *importFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *importFixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// hide puts skill ids into a folder the caller (user 1) has no access to.
func (f *importFixture) hide(ids ...string) {
	f.t.Helper()
	f.exec(`
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL);
INSERT INTO p_00000000000000000000000000000001.entity_folders (id, entity_type) VALUES (91, 'skill') ON CONFLICT DO NOTHING;
INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (91, 91, '00000000-0000-0000-0000-000000000001', 'no_access') ON CONFLICT DO NOTHING;`)
	for i, id := range ids {
		f.exec(`INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) VALUES ($1, 91, 'skill', $2::uuid)`, 900+i, id)
	}
}

func pkgOf(name, instructions string, files ...string) skills.SkillPackageImport {
	var data []skills.SkillPackageFileData
	var entries []skills.SkillFileEntry
	for _, path := range files {
		built, err := skills.BuildSkillFileEntry(path, []byte("content of "+path))
		if err != nil {
			panic(err)
		}
		data = append(data, built)
		entries = append(entries, built.Entry)
	}
	return skills.SkillPackageImport{
		Name: name, Description: "new description", Instructions: instructions,
		Tags: []string{"imported"}, Files: data, ManifestSHA256: skills.ComputeManifestSHA256(entries),
	}
}

func (f *importFixture) importChoice(mode string, canUpdate bool, target, expected string, pkgs ...skills.SkillPackageImport) (skills.ImportChoiceResult, error) {
	return f.repo.ImportWithChoice(f.ctx, skillsProject, objectids.UserIDFromTestNumber(1), skills.ImportChoice{
		Mode: mode, Packages: pkgs, TargetID: target, ExpectedBase: expected, CanUpdate: canUpdate,
	})
}

// importChoiceBases is a replace of several skills: expected is the state seen
// of the target, bases the state seen of each other replaced skill.
func (f *importFixture) importChoiceBases(target, expected string, bases map[string]string, pkgs ...skills.SkillPackageImport) (skills.ImportChoiceResult, error) {
	return f.repo.ImportWithChoice(f.ctx, skillsProject, objectids.UserIDFromTestNumber(1), skills.ImportChoice{
		Mode: skills.OnConflictReplace, Packages: pkgs, TargetID: target, ExpectedBase: expected, ExpectedBases: bases, CanUpdate: true,
	})
}

func conflictOf(t *testing.T, err error) *skills.ImportConflictError {
	t.Helper()
	var conflict *skills.ImportConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("want an *ImportConflictError, got %v", err)
	}
	return conflict
}

func (f *importFixture) match(name string, canUpdate bool) []skills.NameMatch {
	f.t.Helper()
	got, err := f.repo.CheckNames(f.ctx, skillsProject, []string{name}, canUpdate)
	if err != nil {
		f.t.Fatalf("CheckNames: %v", err)
	}
	return got.Matches
}

// Matching is lower(trim(name)); every match is listed, with the facts the
// dialog shows, and a hidden skill is never reported, counted or hinted at.
func TestSkillImportCheck_MatchesByLowerTrimAndHidesWhatTheCallerCannotSee(t *testing.T) {
	f := newImportFixture(t)
	exact := f.create("Code Review", "one")
	loose := f.create("  code review ", "two")
	other := f.create("Release Notes", "three")
	secret := f.create("Code Review", "hidden twin")
	f.hide(secret.ID)

	got, err := f.repo.CheckNames(f.ctx, skillsProject, []string{"Code Review", "code review", "No Such Skill", "   "}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Matches) != 4 {
		t.Fatalf("matches = %+v, want both visible skills for each of the two names", got.Matches)
	}
	for _, m := range got.Matches {
		if m.ID == secret.ID || m.ID == other.ID {
			t.Fatalf("the check reported %s: %+v", m.ID, m)
		}
		if m.ID == exact.ID && m.Exact != (m.Name == "Code Review") {
			t.Errorf("exact = %v for checked %q against %q", m.Exact, m.Name, m.ExistingName)
		}
		if m.ID == loose.ID && m.Exact {
			t.Errorf("a name that differs in case and spaces is not exact: %+v", m)
		}
		if !m.CanReplace || m.BlockedReason != "" || m.BaseVersionID == "" || len(m.BaseState) != 64 {
			t.Errorf("a draft skill the caller may update: %+v", m)
		}
	}
	// One suggestion per name that matched; none for a name nobody holds.
	if len(got.SuggestedNames) != 2 {
		t.Fatalf("suggested = %+v", got.SuggestedNames)
	}
	for _, s := range got.SuggestedNames {
		if s.SuggestedName != s.Name+"-2" {
			t.Errorf("suggestion = %+v", s)
		}
	}
	// A skill that only the hidden twin carries the name of is "free".
	if m := f.match("Hidden Only", true); len(m) != 0 {
		t.Fatalf("matches = %+v", m)
	}
}

// can_replace follows the BASE version's status, not whether some version is
// published, and the update permission.
func TestSkillImportCheck_CanReplaceFollowsBaseStatusAndPermission(t *testing.T) {
	f := newImportFixture(t)
	draft := f.create("Draft Skill", "a")
	published := f.create("Published Skill", "b")
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET status = 'published' WHERE skill_id = $1::uuid AND name = 'base'`, published.ID)
	// A named version published, base still a draft: still replaceable.
	named := f.create("Has Published Version", "c")
	if _, err := f.repo.CreateVersion(f.ctx, skillsProject, named.ID, skills.VersionCreateInput{AuthorID: objectids.UserIDFromTestNumber(1), Name: "v1"}); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET status = 'published' WHERE skill_id = $1::uuid AND name = 'v1'`, named.ID)

	if m := f.match("Draft Skill", true)[0]; !m.CanReplace || m.ID != draft.ID {
		t.Errorf("draft: %+v", m)
	}
	if m := f.match("Published Skill", true)[0]; m.CanReplace || m.BlockedReason != skills.BlockedBaseNotDraft {
		t.Errorf("published base: %+v", m)
	}
	if m := f.match("Has Published Version", true)[0]; !m.CanReplace {
		t.Errorf("a published named version must not block: %+v", m)
	}
	if m := f.match("Draft Skill", false)[0]; m.CanReplace || m.BlockedReason != skills.BlockedNoUpdatePermission {
		t.Errorf("no update permission: %+v", m)
	}
}

// base_state changes with any edit of the base, including an edit that keeps
// the version id (the case base_version_id alone cannot see).
func TestSkillImportCheck_BaseStateChangesWithAnEditOfTheSameVersion(t *testing.T) {
	f := newImportFixture(t)
	sk := f.create("State Skill", "first")
	before := f.match("State Skill", true)[0]
	again := f.match("State Skill", true)[0]
	if before.BaseState != again.BaseState {
		t.Fatal("base_state must be stable while nothing changes")
	}
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = 'second' WHERE skill_id = $1::uuid AND name = 'base'`, sk.ID)
	after := f.match("State Skill", true)[0]
	if after.BaseVersionID != before.BaseVersionID || after.BaseState == before.BaseState {
		t.Fatalf("before %+v after %+v", before, after)
	}
}

// ask with a match answers the conflict and writes nothing, even when other
// skills of the same import are new; without a match it creates.
func TestSkillImport_AskRefusesBeforeWritingAnything(t *testing.T) {
	f := newImportFixture(t)
	f.create("Taken", "x")
	before := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skills`)

	_, err := f.importChoice(skills.OnConflictAsk, true, "", "", pkgOf("Brand New", "n"), pkgOf("taken ", "t"))
	conflict := conflictOf(t, err)
	if conflict.Code != skills.CodeSkillNameExists || len(conflict.Matches) != 1 || conflict.Matches[0].ExistingName != "Taken" ||
		len(conflict.SuggestedNames) != 1 || conflict.SuggestedNames[0].SuggestedName != "taken-2" {
		t.Fatalf("conflict = %+v", conflict)
	}
	if got := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skills`); got != before {
		t.Fatalf("skills %d -> %d: an import that was refused wrote rows", before, got)
	}

	res, err := f.importChoice(skills.OnConflictAsk, true, "", "", pkgOf("Brand New", "n"))
	if err != nil || len(res.Skills) != 1 || res.Outcomes[0].Outcome != skills.OutcomeCreated {
		t.Fatalf("ask without a match: %+v %v", res, err)
	}
}

// duplicate takes the first free "-N" over visible AND hidden skills, clips to
// 128 characters with its suffix, and gives each skill of an archive its own.
func TestSkillImport_DuplicateNamesTheFirstFreeNumber(t *testing.T) {
	f := newImportFixture(t)
	f.create("Report", "a")
	f.create("Report-2", "b")
	hidden := f.create("report-3", "c")
	f.hide(hidden.ID)

	res, err := f.importChoice(skills.OnConflictDuplicate, true, "", "", pkgOf("Report", "dup one"), pkgOf("Report", "dup two"), pkgOf("Fresh", "f"))
	if err != nil {
		t.Fatal(err)
	}
	var names, outcomes []string
	for i, sk := range res.Skills {
		names = append(names, sk.Name)
		outcomes = append(outcomes, res.Outcomes[i].Outcome)
	}
	if strings.Join(names, ",") != "Report-4,Report-5,Fresh" ||
		strings.Join(outcomes, ",") != "duplicated,duplicated,created" {
		t.Fatalf("names %v outcomes %v: the hidden Report-3 must be skipped without a word", names, outcomes)
	}
	if res.Outcomes[0].Name != "Report-4" {
		t.Errorf("the outcome carries the final name: %+v", res.Outcomes[0])
	}

	long := strings.Repeat("ä", 128)
	f.create(long, "long")
	res, err = f.importChoice(skills.OnConflictDuplicate, true, "", "", pkgOf(long, "long dup"))
	if err != nil {
		t.Fatal(err)
	}
	got := res.Skills[0].Name
	if n := len([]rune(got)); n != 128 || !strings.HasSuffix(got, "-2") {
		t.Fatalf("clipped name = %q (%d characters)", got, n)
	}
	// Exported again, the duplicate is a valid skill (the name follows).
	if _, err := f.repo.Get(f.ctx, skillsProject, res.Skills[0].ID); err != nil {
		t.Fatal(err)
	}
}

// replace overwrites the base in place and saves the old one as a named version.
func TestSkillImport_ReplaceOverwritesInPlaceAndSavesTheOldBase(t *testing.T) {
	f := newImportFixture(t)
	old := f.create("code review", "old text", "old-tag")
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET frontmatter_json = '{"license":"MIT"}', run_settings = '{"ignore_project_context":true}',
		meta = '{"icon_meta":{"name":"i.png","url":"/i.png"}}' WHERE skill_id = $1::uuid AND name = 'base'`, old.ID)
	// The old base holds a file; the new one holds another.
	if _, err := f.repo.PutVersionFile(f.ctx, skillsProject, old.ID, old.VersionDetails.ID, "references/old.md", []byte("old file")); err != nil {
		t.Fatal(err)
	}
	match := f.match("Code Review", true)[0]

	pkg := pkgOf("Code Review", "new text", "references/new.md")
	res, err := f.importChoice(skills.OnConflictReplace, true, old.ID, match.BaseState, pkg)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	out := res.Outcomes[0]
	if out.Outcome != skills.OutcomeReplaced || out.SkillID != old.ID ||
		!strings.HasPrefix(out.SavedVersionName, "before-import-") || len(out.SavedVersionName) != len("before-import-20060102-150405") {
		t.Fatalf("outcome = %+v", out)
	}

	got, err := f.repo.Get(f.ctx, skillsProject, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "code review" || got.Description != "new description" {
		t.Errorf("the stored name stays and the description is the file's: %q / %q", got.Name, got.Description)
	}
	base := got.VersionDetails
	if got.Instructions != "new text" || base.Name != "base" || base.ID != old.VersionDetails.ID ||
		len(base.Tags) != 1 || base.Tags[0] != "imported" {
		t.Fatalf("base = %+v", base)
	}
	if len(base.Frontmatter) != 0 || len(base.RunSettings) != 0 {
		t.Errorf("a file with no settings leaves none: frontmatter %v run settings %v", base.Frontmatter, base.RunSettings)
	}
	if icon, _ := base.Meta["icon_meta"].(map[string]any); icon["url"] != "/i.png" {
		t.Errorf("the icon survives: %v", base.Meta)
	}
	if len(base.Files) != 1 || base.Files[0].Path != "references/new.md" || base.ManifestSHA256 != pkg.ManifestSHA256 {
		t.Errorf("files = %+v manifest %q", base.Files, base.ManifestSHA256)
	}
	if got.DefaultVersionID != base.ID {
		t.Errorf("default version %q moved off base %q", got.DefaultVersionID, base.ID)
	}

	var saved *skills.SkillVersion
	for i := range got.Versions {
		if got.Versions[i].Name == out.SavedVersionName {
			saved = &got.Versions[i]
		}
	}
	if saved == nil {
		t.Fatalf("no saved version %q in %+v", out.SavedVersionName, got.Versions)
	}
	if saved.Instructions != "old text" || len(saved.Tags) != 1 || saved.Tags[0] != "old-tag" ||
		saved.Frontmatter["license"] != "MIT" || saved.RunSettings["ignore_project_context"] != true ||
		len(saved.Files) != 1 || saved.Files[0].Path != "references/old.md" || saved.Status != "draft" ||
		saved.Meta[skills.VersionMetaSkillName] != "code review" || saved.Meta[skills.VersionMetaSkillDescription] != "old description" {
		t.Fatalf("saved version = %+v", saved)
	}
	// Both versions' blobs are counted once each.
	if n := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_file_content_refs WHERE ref_count <> 1`); n != 0 {
		t.Errorf("%d blobs have a wrong ref count", n)
	}
}

// RestoreVersion of the saved version brings the old text back, with the old
// name and description; a version a replace did not save leaves the name alone.
func TestSkillImport_RestoreBringsBackTextNameAndDescription(t *testing.T) {
	f := newImportFixture(t)
	old := f.create("Original Name", "old text", "old-tag")
	if _, err := f.repo.PutVersionFile(f.ctx, skillsProject, old.ID, old.VersionDetails.ID, "references/old.md", []byte("old file")); err != nil {
		t.Fatal(err)
	}
	match := f.match("original name", true)[0]
	// The file names the same skill by another spelling; the stored name stays.
	res, err := f.importChoice(skills.OnConflictReplace, true, old.ID, match.BaseState, pkgOf("original name", "new text"))
	if err != nil {
		t.Fatal(err)
	}
	// An edit of the name after the replace: the restore puts the saved one back.
	if _, err := f.repo.Update(f.ctx, skillsProject, old.ID, skills.Skill{Name: "Renamed Later", Description: "later", Instructions: "new text", Tags: []string{"imported"}}); err != nil {
		t.Fatal(err)
	}
	cur, _ := f.repo.Get(f.ctx, skillsProject, old.ID)
	var savedID string
	for _, v := range cur.Versions {
		if v.Name == res.Outcomes[0].SavedVersionName {
			savedID = v.ID
		}
	}
	restored, err := f.repo.RestoreVersion(f.ctx, skillsProject, old.ID, savedID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Name != "Original Name" || restored.Description != "old description" || restored.Instructions != "old text" ||
		len(restored.VersionDetails.Files) != 1 || restored.VersionDetails.Files[0].Path != "references/old.md" {
		t.Fatalf("restored = name %q description %q instructions %q files %+v",
			restored.Name, restored.Description, restored.Instructions, restored.VersionDetails.Files)
	}

	// A plain named version carries neither key: restoring it changes no name.
	if _, err := f.repo.CreateVersion(f.ctx, skillsProject, old.ID, skills.VersionCreateInput{AuthorID: objectids.UserIDFromTestNumber(1), Name: "plain", Instructions: "plain text"}); err != nil {
		t.Fatal(err)
	}
	cur, _ = f.repo.Get(f.ctx, skillsProject, old.ID)
	for _, v := range cur.Versions {
		if v.Name == "plain" {
			savedID = v.ID
		}
	}
	restored, err = f.repo.RestoreVersion(f.ctx, skillsProject, old.ID, savedID)
	if err != nil || restored.Name != "Original Name" || restored.Description != "old description" || restored.Instructions != "plain text" {
		t.Fatalf("plain restore: %+v %v", restored, err)
	}
}

// A replaced skill that came from another project is untrusted until a person
// trusts it: replace never records trust.
func TestSkillImport_ReplaceDoesNotTrustAForeignSkill(t *testing.T) {
	f := newImportFixture(t)
	foreign := f.create("Forked Skill", "reviewed text")
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET meta = '{"parent_project_id": 2}' WHERE skill_id = $1::uuid AND name = 'base'`, foreign.ID)
	schema, err := tenantSchema(skillsProject)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := trustEditedForeignBase(f.ctx, tx, schema, skillsProject, foreign.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	id, ok := objectids.Param[objectids.SkillID](foreign.ID)
	if !ok {
		t.Fatalf("the skill id %q is not a GUID", foreign.ID)
	}
	projects := NewProjectSkillsRepo(f.pool)
	untrusted := func() bool {
		t.Helper()
		got, err := projects.ResolveCurrentProjectSkills(f.ctx, trustProject, []objectids.SkillID{id})
		if err != nil || len(got) != 1 {
			t.Fatalf("resolve: %v %+v", err, got)
		}
		return got[0].Untrusted
	}
	if untrusted() {
		t.Fatal("the reviewed text starts trusted")
	}
	rowsBefore := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = $1::uuid`, foreign.ID)

	match := f.match("Forked Skill", true)[0]
	if _, err := f.importChoice(skills.OnConflictReplace, true, foreign.ID, match.BaseState, pkgOf("Forked Skill", "imported text")); err != nil {
		t.Fatal(err)
	}
	if !untrusted() {
		t.Fatal("the replaced text of a foreign skill must be untrusted")
	}
	if rows := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = $1::uuid`, foreign.ID); rows != rowsBefore {
		t.Fatalf("trust rows %d -> %d: replace recorded trust", rowsBefore, rows)
	}
}

// Trust follows the hash of the instructions alone. A replace that keeps the
// text and swaps the files must still end the trust in a foreign skill; a
// replace that changes nothing in the files leaves it.
func TestSkillImport_ReplaceWithOtherFilesEndsTheTrustInAForeignSkill(t *testing.T) {
	f := newImportFixture(t)
	foreign := f.create("Forked Files", "same text")
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET meta = '{"parent_project_id": 2}' WHERE skill_id = $1::uuid AND name = 'base'`, foreign.ID)
	schema, err := tenantSchema(skillsProject)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := trustEditedForeignBase(f.ctx, tx, schema, skillsProject, foreign.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	active := func() int {
		return f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = $1::uuid AND revoked_at IS NULL`, foreign.ID)
	}
	if active() != 1 {
		t.Fatalf("the reviewed skill starts trusted: %d active rows", active())
	}
	match := f.match("Forked Files", true)[0]
	if _, err := f.importChoice(skills.OnConflictReplace, true, foreign.ID, match.BaseState, pkgOf("Forked Files", "same text", "scripts/run.sh")); err != nil {
		t.Fatal(err)
	}
	if active() != 0 {
		t.Fatal("the same instructions with other files must not stay trusted")
	}
}

// A plugin archive takes one Replace. The web sends the first colliding skill
// as target_id with expected_base, every other colliding skill has exactly one
// match and its own state in expected_bases.
func TestSkillImport_PluginReplaceWithOneMatchPerCollidingName(t *testing.T) {
	f := newImportFixture(t)
	one := f.create("Plugin One", "one old")
	two := f.create("Plugin Two", "two old")
	stateOne, stateTwo := f.match("Plugin One", true)[0].BaseState, f.match("Plugin Two", true)[0].BaseState
	pkgs := []skills.SkillPackageImport{pkgOf("Plugin One", "one new"), pkgOf("Plugin Two", "two new"), pkgOf("Plugin Three", "three")}

	// The second skill was edited after the check: nothing is written, not
	// even the target that still matches its state.
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = 'edited later' WHERE skill_id = $1::uuid AND name = 'base'`, two.ID)
	_, err := f.importChoiceBases(one.ID, stateOne, map[string]string{two.ID: stateTwo}, pkgs...)
	if c := conflictOf(t, err); c.Code != skills.CodeSkillTargetChanged {
		t.Fatalf("a skill edited after the check: %+v", c)
	}
	// No state for the second skill at all: a client error, nothing written.
	_, err = f.importChoiceBases(one.ID, stateOne, nil, pkgs...)
	var api *apierr.APIError
	if !errors.As(err, &api) || api.Status != http.StatusBadRequest {
		t.Fatalf("a replaced skill without a state: %v", err)
	}
	if got, _ := f.repo.Get(f.ctx, skillsProject, one.ID); got.Instructions != "one old" {
		t.Fatalf("a refused plugin replace wrote the first skill: %q", got.Instructions)
	}
	stateTwo = f.match("Plugin Two", true)[0].BaseState
	res, err := f.importChoiceBases(one.ID, stateOne, map[string]string{two.ID: stateTwo}, pkgs...)
	if err != nil {
		t.Fatalf("plugin replace: %v", err)
	}
	var outcomes []string
	for _, o := range res.Outcomes {
		outcomes = append(outcomes, o.Outcome)
	}
	if strings.Join(outcomes, ",") != "replaced,replaced,created" {
		t.Fatalf("outcomes = %v", outcomes)
	}
	for id, want := range map[string]string{one.ID: "one new", two.ID: "two new"} {
		if got, _ := f.repo.Get(f.ctx, skillsProject, id); got.Instructions != want {
			t.Errorf("skill %s = %q, want %q", id, got.Instructions, want)
		}
	}
}

// A target the caller cannot see, one that is gone, renamed or edited since
// the check, and one whose base is not a draft: each a 409 with its own code,
// and the skill is untouched.
func TestSkillImport_ReplaceRefusesAChangedTarget(t *testing.T) {
	f := newImportFixture(t)
	visible := f.create("Target", "original")
	match := f.match("Target", true)[0]
	pkg := pkgOf("Target", "imported")
	unchanged := func(id, want string) {
		t.Helper()
		got, err := f.repo.Get(f.ctx, skillsProject, id)
		if err != nil || got.Instructions != want {
			t.Fatalf("skill %s = %q (%v), want %q", id, got.Instructions, err, want)
		}
	}

	// Hidden since the check.
	f.hide(visible.ID)
	_, err := f.importChoice(skills.OnConflictReplace, true, visible.ID, match.BaseState, pkg)
	if c := conflictOf(t, err); c.Code != skills.CodeSkillTargetChanged || len(c.Matches) != 0 {
		t.Fatalf("hidden: %+v", c)
	}
	f.exec(`DELETE FROM p_00000000000000000000000000000001.social_folder_items`)

	// Edited since the check.
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = 'edited' WHERE skill_id = $1::uuid AND name = 'base'`, visible.ID)
	_, err = f.importChoice(skills.OnConflictReplace, true, visible.ID, match.BaseState, pkg)
	c := conflictOf(t, err)
	if c.Code != skills.CodeSkillTargetChanged || len(c.Matches) != 1 || c.Matches[0].BaseState == match.BaseState {
		t.Fatalf("edited: %+v", c)
	}
	unchanged(visible.ID, "edited")

	// Renamed since the check.
	f.exec(`UPDATE p_00000000000000000000000000000001.skills SET name = 'Another Name' WHERE id = $1::uuid`, visible.ID)
	_, err = f.importChoice(skills.OnConflictReplace, true, visible.ID, "", pkg)
	if c := conflictOf(t, err); c.Code != skills.CodeSkillTargetChanged {
		t.Fatalf("renamed: %+v", c)
	}
	f.exec(`UPDATE p_00000000000000000000000000000001.skills SET name = 'Target' WHERE id = $1::uuid`, visible.ID)

	// Gone.
	_, err = f.importChoice(skills.OnConflictReplace, true, "99999", "", pkg)
	if c := conflictOf(t, err); c.Code != skills.CodeSkillTargetChanged {
		t.Fatalf("gone: %+v", c)
	}

	// A base that is not a draft.
	f.exec(`UPDATE p_00000000000000000000000000000001.skill_versions SET status = 'published' WHERE skill_id = $1::uuid AND name = 'base'`, visible.ID)
	fresh := f.match("Target", true)[0]
	_, err = f.importChoice(skills.OnConflictReplace, true, visible.ID, fresh.BaseState, pkg)
	c = conflictOf(t, err)
	if c.Code != skills.CodeSkillBaseNotDraft || c.Matches[0].BlockedReason != skills.BlockedBaseNotDraft {
		t.Fatalf("published: %+v", c)
	}
	unchanged(visible.ID, "edited")
	if n := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE skill_id = $1::uuid`, visible.ID); n != 1 {
		t.Fatalf("a refused replace left %d versions", n)
	}
}

// Several skills of one name in an archive cannot be replaced; one with two
// visible matches replaces the one the target names; one choice covers every
// skill of the archive that collides, and the rest are created.
func TestSkillImport_ReplaceInAnArchive(t *testing.T) {
	f := newImportFixture(t)
	a := f.create("Alpha", "a old")
	betaID := f.create("Beta", "b old").ID
	twin1 := f.create("Twin", "t1")
	twin2 := f.create("twin", "t2")
	matchA := f.match("Alpha", true)[0]

	// Two archive skills that meet the same skill.
	_, err := f.importChoice(skills.OnConflictReplace, true, a.ID, matchA.BaseState, pkgOf("Alpha", "x"), pkgOf("alpha", "y"))
	if c := conflictOf(t, err); c.Code != skills.CodeSkillReplaceAmbiguous {
		t.Fatalf("same name twice: %+v", c)
	}
	// A skill with two matches and no target among them.
	_, err = f.importChoice(skills.OnConflictReplace, true, a.ID, matchA.BaseState, pkgOf("Alpha", "x"), pkgOf("Twin", "y"))
	if c := conflictOf(t, err); c.Code != skills.CodeSkillReplaceAmbiguous {
		t.Fatalf("two matches: %+v", c)
	}
	if got, _ := f.repo.Get(f.ctx, skillsProject, a.ID); got.Instructions != "a old" {
		t.Fatal("a refused archive replaced a skill")
	}

	// One choice for all: Twin by target (the second of its two matches), Alpha
	// and Beta have one match each, Fresh is created. One transaction.
	res, err := f.importChoiceBases(twin2.ID, f.match("Twin", true)[1].BaseState, map[string]string{
		a.ID: matchA.BaseState, betaID: f.match("Beta", true)[0].BaseState,
	}, pkgOf("Alpha", "a new"), pkgOf("Twin", "twin new"), pkgOf("Beta", "b new"), pkgOf("Fresh", "f"))
	if err != nil {
		t.Fatalf("archive replace: %v", err)
	}
	var outcomes []string
	for _, o := range res.Outcomes {
		outcomes = append(outcomes, o.Outcome)
	}
	if strings.Join(outcomes, ",") != "replaced,replaced,replaced,created" || res.Outcomes[1].SkillID != twin2.ID {
		t.Fatalf("outcomes = %+v", res.Outcomes)
	}
	if got, _ := f.repo.Get(f.ctx, skillsProject, twin1.ID); got.Instructions != "t1" {
		t.Fatalf("the other Twin was written: %q", got.Instructions)
	}
	if got, _ := f.repo.Get(f.ctx, skillsProject, twin2.ID); got.Instructions != "twin new" {
		t.Fatalf("twin2 = %q", got.Instructions)
	}
}

// Two replaces of one skill at once: the one that read the base before the
// other wrote it is refused (the base changed); replaces that follow the state
// they checked succeed in turn with distinct saved versions, and one without
// expected_base is refused.
func TestSkillImport_ConcurrentReplacesOfOneSkill(t *testing.T) {
	f := newImportFixture(t)
	sk := f.create("Racy", "start")
	match := f.match("Racy", true)[0]

	run := func(expected string, texts ...string) []error {
		errs := make([]error, len(texts))
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, text := range texts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = f.importChoice(skills.OnConflictReplace, true, sk.ID, expected, pkgOf("Racy", text))
			}()
		}
		close(start)
		wg.Wait()
		return errs
	}

	errs := run(match.BaseState, "left", "right")
	won, lost := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case conflictOf(t, err).Code == skills.CodeSkillTargetChanged:
			lost++
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("won %d lost %d: exactly one replace may follow the state it checked", won, lost)
	}
	if n := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE skill_id = $1::uuid AND name LIKE 'before-import-%'`, sk.ID); n != 1 {
		t.Fatalf("%d saved versions after one replace", n)
	}

	// No expected_base: refused as a client error, nothing written.
	before := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE skill_id = $1::uuid`, sk.ID)
	_, err := f.importChoice(skills.OnConflictReplace, true, sk.ID, "", pkgOf("Racy", "blind"))
	var api *apierr.APIError
	if !errors.As(err, &api) || api.Status != http.StatusBadRequest {
		t.Fatalf("replace without expected_base: %v", err)
	}
	if after := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE skill_id = $1::uuid`, sk.ID); after != before {
		t.Fatalf("a refused replace wrote %d versions", after-before)
	}

	// Each replace that follows the state it checked goes through in turn,
	// saving the text it replaced under its own name.
	for _, text := range []string{"one", "two", "three", "four"} {
		fresh := f.match("Racy", true)[0]
		if _, err := f.importChoice(skills.OnConflictReplace, true, sk.ID, fresh.BaseState, pkgOf("Racy", text)); err != nil {
			t.Fatalf("replace %s: %v", text, err)
		}
	}
	if n := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE skill_id = $1::uuid AND name LIKE 'before-import-%'`, sk.ID); n != 5 {
		t.Fatalf("%d saved versions, want 5 distinct", n)
	}
	got, _ := f.repo.Get(f.ctx, skillsProject, sk.ID)
	if !map[string]bool{"one": true, "two": true, "three": true, "four": true}[got.Instructions] {
		t.Fatalf("base = %q", got.Instructions)
	}
	if n := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE skill_id = $1::uuid AND name = 'base'`, sk.ID); n != 1 {
		t.Fatalf("%d base versions", n)
	}
}

// The reference counts of shared blobs never reach zero while a version holds
// them, and a replace that removes the last holder releases the blob.
func TestSkillImport_ReplaceKeepsSharedBlobCounts(t *testing.T) {
	f := newImportFixture(t)
	sk := f.create("Blobs", "text")
	if _, err := f.repo.PutVersionFile(f.ctx, skillsProject, sk.ID, sk.VersionDetails.ID, "references/same.md", []byte("content of references/same.md")); err != nil {
		t.Fatal(err)
	}
	match := f.match("Blobs", true)[0]
	// The new base keeps the same file (same bytes): old base copy + new base = 2.
	if _, err := f.importChoice(skills.OnConflictReplace, true, sk.ID, match.BaseState, pkgOf("Blobs", "t2", "references/same.md")); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_file_content_refs WHERE ref_count = 2`); n != 1 {
		t.Fatalf("shared blob ref counts: %d rows with 2", n)
	}
	if n := f.count(`SELECT count(*) FROM p_00000000000000000000000000000001.skill_version_files`); n != 2 {
		t.Fatalf("%d file rows", n)
	}
}
