package repos

// ADR-0058 E1.18a (#2566): the project-skill read returns the base version's
// author, which decides author_is_actor on an untrusted snapshot. It SKIPS
// without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func TestProjectSkillsReadReturnsTheBaseVersionsAuthor(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}), 30*time.Second)
	defer cancel()

	seedTrustSkill(t, pool, 811, "mine", "Mine steps", `{"parent_project_id": 2}`)
	seedTrustSkill(t, pool, 812, "theirs", "Other steps", `{"parent_project_id": 2}`)
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_versions SET author_id = CASE skill_id WHEN '00000000-0000-0000-0000-000000000811' THEN '00000000-0000-0000-0000-000000000007'::uuid ELSE '00000000-0000-0000-0000-000000000009'::uuid END WHERE skill_id IN ('00000000-0000-0000-0000-000000000811', '00000000-0000-0000-0000-000000000812')`); err != nil {
		t.Fatal(err)
	}
	skills, err := NewProjectSkillsRepo(pool).ResolveCurrentProjectSkills(ctx, trustProject, []objectids.SkillID{objectids.SkillIDFromTestNumber(811), objectids.SkillIDFromTestNumber(812)})
	if err != nil || len(skills) != 2 {
		t.Fatalf("skills=%+v err=%v", skills, err)
	}
	authors := map[objectids.SkillID]objectids.UserID{}
	for _, skill := range skills {
		authors[skill.SkillID] = skill.AuthorID
	}
	if authors[objectids.SkillIDFromTestNumber(811)] != objectids.UserIDFromTestNumber(7) || authors[objectids.SkillIDFromTestNumber(812)] != objectids.UserIDFromTestNumber(9) {
		t.Fatalf("authors = %v, want 811 by user 7 and 812 by user 9", authors)
	}
}
