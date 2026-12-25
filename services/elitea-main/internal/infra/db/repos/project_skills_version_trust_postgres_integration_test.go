package repos

// The trust of an attached skill version (#3966) against a REAL migrated
// database. It SKIPS without ELITEA_TEST_DATABASE_URL.
//
// An agent attaches a skill at a version that is often not `base`. The freeze
// states that version's trust, so the answer must come from the version's own
// lineage: a version made in the project, under any name, is the project's
// own text; one forked from another project is untrusted until this project
// trusts its revision or its publisher.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilltrust"
)

func TestProjectSkillVersionTrustReadsTheAttachedVersion(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo := NewProjectSkillsRepo(pool)

	seedTrustSkill(t, pool, 821, "ledger-close", "Ledger steps", `{}`)
	seedTrustSkill(t, pool, 822, "forked", "Forked steps", `{"parent_project_id": 2}`)
	version := func(skillID int, name, instructions, meta string) objectids.SkillVersionID {
		t.Helper()
		var id objectids.SkillVersionID
		if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.skill_versions (id, skill_id, name, instructions, meta, author_id, created_at)
VALUES (gen_random_uuid(), $1, $2, $3, $4::jsonb, '00000000-0000-0000-0000-000000000001', (now() AT TIME ZONE 'utc')) RETURNING id`, objectids.SkillIDFromTestNumber(uint64(skillID)), name, instructions, trustMetaGUIDs(meta)).Scan(&id); err != nil {
			t.Fatalf("seed version %s of skill %d: %v", name, skillID, err)
		}
		return id
	}
	ownV2 := version(821, "v2", "Ledger steps, version 2", `{}`)
	forkedV2 := version(822, "v2", "Forked steps, version 2", `{"parent_project_id": 2}`)

	// No caller in ctx: a nested child is frozen with none.
	got, err := repo.ResolveSkillVersionTrust(ctx, trustProject, []objectids.SkillVersionID{ownV2, forkedV2, objectids.SkillVersionIDFromTestNumber(999999)})
	if err != nil {
		t.Fatalf("ResolveSkillVersionTrust: %v", err)
	}
	if fact, ok := got[ownV2]; !ok || fact.Foreign || !fact.PublisherProjectID.IsZero() {
		t.Fatalf("own v2 = %+v (found %v), want the project's own text", fact, ok)
	}
	if fact := got[forkedV2]; !fact.Foreign || fact.PublisherProjectID != objectids.ProjectIDFromTestNumber(2) || fact.PublisherTrusted || len(fact.TrustedRevisions) != 0 {
		t.Fatalf("forked v2 = %+v, want a fork of project 2 with nothing trusted", fact)
	}
	if _, ok := got[objectids.SkillVersionIDFromTestNumber(999999)]; ok {
		t.Fatal("a version that is not in the project must be left out")
	}

	// A trusted revision of the skill is answered, for the freeze to compare
	// with the text it froze; a revoked one is not.
	revision := skilltrust.Revision("Forked steps, version 2")
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skill_trust (skill_id, revision, publisher_project_id, trusted_by) VALUES ('00000000-0000-0000-0000-000000000822', $1, '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000007')`,
		revision); err != nil {
		t.Fatalf("insert trust: %v", err)
	}
	got, err = repo.ResolveSkillVersionTrust(ctx, trustProject, []objectids.SkillVersionID{forkedV2})
	if err != nil {
		t.Fatalf("ResolveSkillVersionTrust: %v", err)
	}
	if revisions := got[forkedV2].TrustedRevisions; len(revisions) != 1 || revisions[0] != revision {
		t.Fatalf("trusted revisions = %v, want [%s]", revisions, revision)
	}
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_trust SET revoked_at = now(), revoked_by = '00000000-0000-0000-0000-000000000007' WHERE skill_id = '00000000-0000-0000-0000-000000000822'`); err != nil {
		t.Fatal(err)
	}
	got, err = repo.ResolveSkillVersionTrust(ctx, trustProject, []objectids.SkillVersionID{forkedV2})
	if err != nil {
		t.Fatalf("ResolveSkillVersionTrust: %v", err)
	}
	if len(got[forkedV2].TrustedRevisions) != 0 {
		t.Fatal("a revoked trust must not be answered")
	}
}
