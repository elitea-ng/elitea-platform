package repos

// An administrator can trust a publisher project (ADR-0051 amendment 1, A1.6,
// the option the amendment left for later; skills epic 2169 follow-up 2184):
// every reader of the trust state must agree, against a REAL migrated database.
// It SKIPS without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilltrust"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestATrustedPublisherMakesItsSkillsTrustedEverywhere(t *testing.T) {
	pool := newSkillsTestPool(t)
	applySkillTrustMigration(t, pool)
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}), 60*time.Second)
	defer cancel()
	seedListedSkill(t, pool, 1200, "From the library", "Library steps", `{"parent_project_id": 2}`)
	seedListedSkill(t, pool, 1201, "From a stranger", "Stranger steps", `{"parent_project_id": 3}`)
	seedListedSkill(t, pool, 1202, "Unknown lineage", "Odd steps", `{"parent_project_id": "abc"}`)

	untrusted := func() map[objectids.SkillID]bool {
		skillsRead, err := NewProjectSkillsRepo(pool).ResolveCurrentProjectSkills(ctx, objectids.ProjectIDFromTestNumber(1), []objectids.SkillID{objectids.SkillIDFromTestNumber(1200), objectids.SkillIDFromTestNumber(1201), objectids.SkillIDFromTestNumber(1202)})
		if err != nil {
			t.Fatalf("ResolveCurrentProjectSkills: %v", err)
		}
		out := map[objectids.SkillID]bool{}
		for _, skill := range skillsRead {
			out[skill.SkillID] = skill.Untrusted
		}
		return out
	}
	state := func(id int64) (listState string, routeState string, publisherTrusted bool) {
		list, err := NewSkillsRepo(pool).List(ctx, projectOneText, skills.ListParams{Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		for _, item := range list.Items {
			if item.Trust != nil && item.ID == objectids.SkillIDFromTestNumber(uint64(id)).String() {
				listState = item.Trust.State
			}
		}
		status, err := NewSkillTrustRepo(pool).Get(ctx, projectOneText, objectids.SkillIDFromTestNumber(uint64(id)))
		if err != nil {
			t.Fatalf("trust route Get: %v", err)
		}
		return listState, status.State, status.PublisherTrusted
	}

	// Nobody is trusted yet: every foreign skill is untrusted, in every reader.
	if got := untrusted(); !got[objectids.SkillIDFromTestNumber(1200)] || !got[objectids.SkillIDFromTestNumber(1201)] || !got[objectids.SkillIDFromTestNumber(1202)] {
		t.Fatalf("before the setting: untrusted = %v, want all untrusted", got)
	}

	// An administrator trusts project 2.
	if _, err := pool.Exec(context.Background(), `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ($1, $2, '["00000000-0000-0000-0000-000000000002"]'::jsonb, now() AT TIME ZONE 'utc')`,
		platformconfig.SectionSkillPublishing, platformconfig.KeyTrustedSkillPublisherProjectIDs); err != nil {
		t.Fatalf("write the setting: %v", err)
	}
	if got := untrusted(); got[objectids.SkillIDFromTestNumber(1200)] || !got[objectids.SkillIDFromTestNumber(1201)] || !got[objectids.SkillIDFromTestNumber(1202)] {
		t.Fatalf("with project 2 trusted: untrusted = %v, want only 1201 and 1202", got)
	}
	if list, route, byPublisher := state(1200); list != "trusted" || route != "trusted" || !byPublisher {
		t.Fatalf("a trusted publisher's skill: list=%q route=%q publisher_trusted=%v", list, route, byPublisher)
	}
	if list, route, byPublisher := state(1201); list != "untrusted" || route != "untrusted" || byPublisher {
		t.Fatalf("another publisher's skill: list=%q route=%q publisher_trusted=%v", list, route, byPublisher)
	}
	// A lineage that names no publisher is never trusted through one.
	if list, route, _ := state(1202); list != "untrusted" || route != "untrusted" {
		t.Fatalf("an unknown lineage: list=%q route=%q, want untrusted", list, route)
	}

	// A skill the project also trusted by revision names the same provenance in the route and in the list.
	if _, err := pool.Exec(context.Background(), `INSERT INTO p_00000000000000000000000000000001.skill_trust (skill_id, revision, publisher_project_id, trusted_by, source) VALUES ('00000000-0000-0000-0000-000000001200', $1, '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000007', 'user')`,
		skilltrust.Revision("Library steps")); err != nil {
		t.Fatal(err)
	}
	if list, route, byPublisher := state(1200); list != "trusted" || route != "trusted" || !byPublisher {
		t.Fatalf("trusted both ways: list=%q route=%q publisher_trusted=%v, want trusted through the publisher in both", list, route, byPublisher)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.skill_trust WHERE skill_id = '00000000-0000-0000-0000-000000001200'`); err != nil {
		t.Fatal(err)
	}

	// Removing the publisher puts the skill back to quoted data.
	if _, err := pool.Exec(context.Background(), `UPDATE centry.platform_config SET value = '[]'::jsonb, updated_at = now() AT TIME ZONE 'utc' WHERE section = $1 AND key = $2`,
		platformconfig.SectionSkillPublishing, platformconfig.KeyTrustedSkillPublisherProjectIDs); err != nil {
		t.Fatal(err)
	}
	if got := untrusted(); !got[objectids.SkillIDFromTestNumber(1200)] {
		t.Fatalf("after removing the publisher: untrusted = %v, want 1200 untrusted again", got)
	}
}
