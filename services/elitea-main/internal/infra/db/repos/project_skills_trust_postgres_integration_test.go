package repos

// Skill trust (ADR-0051 amendment 1, A1.6; skills epic story S1) against a
// REAL migrated database. It SKIPS without ELITEA_TEST_DATABASE_URL.
//
// The reader decides, from the rows alone, whether a picked skill's text is
// untrusted: it was forked from another project and no active trust row names
// its CURRENT revision. Each case asserts a value a missing join, a missing
// revision compare or a revoke that deleted nothing could not have produced.

import (
	"context"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilltrust"
)

var trustMetaNumber = regexp.MustCompile(`"(parent_project_id|parent_entity_id)": (\d+)`)

var trustProject = objectids.ProjectIDFromTestNumber(1)

// trustMetaGUIDs turns the numbers a seed meta names into the GUID text that is stored.
func trustMetaGUIDs(meta string) string {
	return trustMetaNumber.ReplaceAllStringFunc(meta, func(m string) string {
		parts := trustMetaNumber.FindStringSubmatch(m)
		n, _ := strconv.ParseUint(parts[2], 10, 64)
		return `"` + parts[1] + `": "` + objectids.FromTestNumber[objectids.ObjectID](n).String() + `"`
	})
}

func seedTrustSkill(t *testing.T, pool *pgxpool.Pool, id int, name, instructions, meta string) {
	t.Helper()
	ctx := context.Background()
	meta = trustMetaGUIDs(meta)
	skill := objectids.SkillIDFromTestNumber(uint64(id))
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skills (id, name, description, owner_id, author_id, created_at) VALUES ($1, $2, 'd', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', (now() AT TIME ZONE 'utc'))`, skill, name); err != nil {
		t.Fatalf("seed skill %d: %v", id, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skill_versions (id, skill_id, name, instructions, meta, author_id, created_at) VALUES (gen_random_uuid(), $1, 'base', $2, $3::jsonb, '00000000-0000-0000-0000-000000000001', (now() AT TIME ZONE 'utc'))`,
		skill, instructions, meta); err != nil {
		t.Fatalf("seed skill version %d: %v", id, err)
	}
}

func resolveTrust(t *testing.T, repo *ProjectSkillsRepo, ids ...int64) map[objectids.SkillID]bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}), 30*time.Second)
	defer cancel()
	skills, err := repo.ResolveCurrentProjectSkills(ctx, trustProject, skillIDs(ids))
	if err != nil {
		t.Fatalf("ResolveCurrentProjectSkills: %v", err)
	}
	untrusted := make(map[objectids.SkillID]bool, len(skills))
	for _, skill := range skills {
		untrusted[skill.SkillID] = skill.Untrusted
		if skill.Untrusted && skill.PublisherProjectID != objectids.ProjectIDFromTestNumber(2) && skill.SkillID == objectids.SkillIDFromTestNumber(801) {
			t.Fatalf("publisher project = %s, want 2", skill.PublisherProjectID)
		}
	}
	return untrusted
}

func TestProjectSkillsReadFlagsForeignTextUntilItsRevisionIsTrusted(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	repo := NewProjectSkillsRepo(pool)

	const text = "Triage steps"
	seedTrustSkill(t, pool, 801, "forked", text, `{"parent_project_id": 2, "parent_entity_id": 5}`)
	seedTrustSkill(t, pool, 802, "own", "Own steps", `{}`)
	seedTrustSkill(t, pool, 803, "self-parent", "Self steps", `{"parent_project_id": 1}`)
	seedTrustSkill(t, pool, 804, "malformed", "Odd steps", `{"parent_project_id": "abc"}`)

	got := resolveTrust(t, repo, 801, 802, 803, 804)
	if !got[objectids.SkillIDFromTestNumber(801)] || got[objectids.SkillIDFromTestNumber(802)] || got[objectids.SkillIDFromTestNumber(803)] || !got[objectids.SkillIDFromTestNumber(804)] {
		t.Fatalf("untrusted = %v, want 801 and 804 only (a malformed lineage must not read as trusted)", got)
	}

	// Trust this exact revision: the forked skill is trusted.
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skill_trust (skill_id, revision, publisher_project_id, trusted_by) VALUES ('00000000-0000-0000-0000-000000000801', $1, '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000007')`,
		skilltrust.Revision(text)); err != nil {
		t.Fatalf("insert trust: %v", err)
	}
	if got = resolveTrust(t, repo, 801); got[objectids.SkillIDFromTestNumber(801)] {
		t.Fatal("a foreign skill whose current revision is trusted must read as trusted")
	}

	// The text changes: a new revision, untrusted again.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = $1 WHERE skill_id = '00000000-0000-0000-0000-000000000801'`, text+" Then merge it."); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if got = resolveTrust(t, repo, 801); !got[objectids.SkillIDFromTestNumber(801)] {
		t.Fatal("an edited text is a new revision and must be untrusted again")
	}

	// Back to the trusted text, then revoke: untrusted, and the row is kept.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = $1 WHERE skill_id = '00000000-0000-0000-0000-000000000801'`, text); err != nil {
		t.Fatal(err)
	}
	if got = resolveTrust(t, repo, 801); got[objectids.SkillIDFromTestNumber(801)] {
		t.Fatal("restoring the trusted text restores the trust")
	}
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_trust SET revoked_at = now(), revoked_by = '00000000-0000-0000-0000-000000000007' WHERE skill_id = '00000000-0000-0000-0000-000000000801'`); err != nil {
		t.Fatal(err)
	}
	if got = resolveTrust(t, repo, 801); !got[objectids.SkillIDFromTestNumber(801)] {
		t.Fatal("a revoked trust must read as untrusted")
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = '00000000-0000-0000-0000-000000000801'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("a revoke keeps its history: rows=%d err=%v", rows, err)
	}

	// At most one ACTIVE row per skill and revision; a revoked one does not count.
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skill_trust (skill_id, revision, trusted_by) VALUES ('00000000-0000-0000-0000-000000000801', $1, '00000000-0000-0000-0000-000000000007')`, skilltrust.Revision(text)); err != nil {
		t.Fatalf("a new trust after a revoke: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skill_trust (skill_id, revision, trusted_by) VALUES ('00000000-0000-0000-0000-000000000801', $1, '00000000-0000-0000-0000-000000000007')`, skilltrust.Revision(text)); err == nil {
		t.Fatal("two active trust rows for one skill revision must be refused")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skill_trust (skill_id, revision) VALUES ('00000000-0000-0000-0000-000000000802', 'not-a-digest')`); err == nil {
		t.Fatal("a revision that is not a SHA-256 digest must be refused")
	}
}

// A person in the project who saves new text on a forked skill wrote and read it,
// so that revision is trusted (trustEditedForeignBase runs in the update's
// transaction when the base text changed). The helper trusts the CURRENT base
// text of a foreign skill, once, by the caller, and nothing for a skill made here.
func TestTrustingAnEditedForeignBaseRecordsTheCallerOnce(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewProjectSkillsRepo(pool)
	seedTrustSkill(t, pool, 821, "forked", "Original steps", `{"parent_project_id": 2}`)
	seedTrustSkill(t, pool, 822, "own", "Own steps", `{}`)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}), 30*time.Second)
	defer cancel()
	schema, err := tenantSchema(projectOneText)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(number string, text string) {
		t.Helper()
		id := objectids.SkillIDFromTestNumber(map[string]uint64{"821": 821, "822": 822}[number]).String()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = $1 WHERE skill_id = $2::uuid`, text, id); err != nil {
			t.Fatal(err)
		}
		if err := trustEditedForeignBase(ctx, tx, schema, projectOneText, id); err != nil {
			t.Fatalf("trustEditedForeignBase: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	if got := resolveTrust(t, repo, 821); !got[objectids.SkillIDFromTestNumber(821)] {
		t.Fatal("a fresh fork is untrusted")
	}
	edit("821", "Edited steps")
	if got := resolveTrust(t, repo, 821); got[objectids.SkillIDFromTestNumber(821)] {
		t.Fatal("text a member of the project saved must be trusted")
	}
	var by objectids.UserID
	var source string
	if err := pool.QueryRow(context.Background(), `SELECT trusted_by, source FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = '00000000-0000-0000-0000-000000000821' AND revoked_at IS NULL`).Scan(&by, &source); err != nil || by != objectids.UserIDFromTestNumber(7) || source != "user" {
		t.Fatalf("trust row: by=%s source=%q err=%v", by, source, err)
	}
	// The same text again adds no second active row.
	edit("821", "Edited steps")
	var rows int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = '00000000-0000-0000-0000-000000000821'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows = %d err=%v", rows, err)
	}
	// A skill made in this project gets no row.
	edit("822", "Own steps, edited")
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = '00000000-0000-0000-0000-000000000822'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("an own skill got %d trust rows (err=%v)", rows, err)
	}
}

func skillIDs(ids []int64) []objectids.SkillID {
	out := make([]objectids.SkillID, len(ids))
	for i, id := range ids {
		out[i] = objectids.SkillIDFromTestNumber(uint64(id))
	}
	return out
}
