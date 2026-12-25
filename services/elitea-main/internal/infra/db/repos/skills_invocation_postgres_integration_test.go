package repos

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Issue 3895: the chat skill menus read user_invocable and argument_hint off
// the list rows, so the list (and the read) must derive both from the base
// version's stored frontmatter. Absent frontmatter and frontmatter of the wrong
// shape both read as invocable with no hint.
func TestSkillsRepoPostgres_ListAndGetCarryInvocation(t *testing.T) {
	pool := newSkillsTestPool(t)
	repo := NewSkillsRepo(pool)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: "00000000-0000-0000-0000-000000000001"}), 30*time.Second)
	defer cancel()

	cases := []struct {
		name        string
		frontmatter *string // nil leaves frontmatter_json NULL
		invocable   bool
		hint        string
		// listOnly: the read's version scan predates this issue and refuses
		// a non-object frontmatter outright; no write path stores one.
		listOnly bool
	}{
		{name: "hidden-with-hint", frontmatter: ptrString(`{"user-invocable": false, "argument-hint": "  [file]\n[mode] "}`), invocable: false, hint: "[file] [mode]"},
		{name: "underscore-spelling", frontmatter: ptrString(`{"user_invocable": false, "argument_hint": "[topic]"}`), invocable: false, hint: "[topic]"},
		{name: "explicitly-invocable", frontmatter: ptrString(`{"user-invocable": true, "license": "MIT"}`), invocable: true},
		{name: "no-frontmatter", invocable: true},
		{name: "wrong-types", frontmatter: ptrString(`{"user-invocable": "no", "argument-hint": 42}`), invocable: true},
		{name: "not-an-object", frontmatter: ptrString(`"just text"`), invocable: true, listOnly: true},
	}
	ids := map[string]string{}
	for _, tc := range cases {
		created, err := repo.Create(ctx, skillsProject, skills.Skill{AuthorID: objectids.UserIDFromTestNumber(1), Name: tc.name, Instructions: "Do the thing."})
		if err != nil {
			t.Fatalf("create %s: %v", tc.name, err)
		}
		ids[tc.name] = created.ID
		if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_versions SET frontmatter_json = $1::jsonb WHERE skill_id = $2::uuid AND name = 'base'`, tc.frontmatter, created.ID); err != nil {
			t.Fatalf("set frontmatter %s: %v", tc.name, err)
		}
	}

	// The create response carries what the read would (review of PR 3898).
	createdHidden, err := repo.Create(ctx, skillsProject, skills.Skill{
		AuthorID: objectids.UserIDFromTestNumber(1), Name: "created-hidden", Instructions: "Do it.",
		VersionDetails: &skills.SkillVersion{Frontmatter: map[string]any{"user-invocable": false, "argument-hint": "[x]"}},
	})
	if err != nil {
		t.Fatalf("create hidden: %v", err)
	}
	assertInvocation(t, "create response", createdHidden, false, "[x]")

	listed, err := repo.List(ctx, skillsProject, skills.ListParams{Page: 1, PageSize: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	byID := map[string]skills.Skill{}
	for _, item := range listed.Items {
		byID[item.ID] = item
	}
	for _, tc := range cases {
		row, ok := byID[ids[tc.name]]
		if !ok {
			t.Fatalf("%s: not listed", tc.name)
		}
		assertInvocation(t, "list "+tc.name, row, tc.invocable, tc.hint)
		if tc.listOnly {
			continue
		}

		got, err := repo.Get(ctx, skillsProject, ids[tc.name])
		if err != nil {
			t.Fatalf("get %s: %v", tc.name, err)
		}
		assertInvocation(t, "get "+tc.name, got, tc.invocable, tc.hint)
	}
}

func assertInvocation(t *testing.T, label string, row skills.Skill, invocable bool, hint string) {
	t.Helper()
	if row.UserInvocable == nil || *row.UserInvocable != invocable || row.ArgumentHint != hint {
		t.Errorf("%s: user_invocable=%v argument_hint=%q, want %t %q", label, row.UserInvocable, row.ArgumentHint, invocable, hint)
	}
}

func ptrString(value string) *string { return &value }
