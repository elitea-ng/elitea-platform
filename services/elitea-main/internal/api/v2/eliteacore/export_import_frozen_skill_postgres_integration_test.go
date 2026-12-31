package eliteacore_test

// Real-PostgreSQL coverage for the import and the fork of a PUBLISHED agent
// version whose skills a publish froze (#3714).
//
// A published version pins a hidden frozen copy of each skill version
// (internal/infra/db/repos/skill_freeze.go), named `frozen-<uuid>`. The export
// ships the version the attachment names, so the document carries that copy.
// An import and a fork write every agent version as a draft, and a draft
// follows the live skill: the copy must never become a visible, editable
// version of the imported skill, and the imported attachment resolves to the
// skill's live `base`.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

const (
	frozenRoundTripSkillName  = "frozen round trip skill"
	frozenRoundTripLiveBody   = "the live body of the skill"
	frozenRoundTripFrozenBody = "the body the publish froze"
)

func TestImportAndForkLandAFrozenSkillCopyOnTheLiveVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		via  string
		// withDraft adds a draft version pinned to the skill's base, so the
		// document carries the live text beside the frozen copy.
		withDraft bool
		// want is the text the imported attachments send.
		want string
	}{
		// The live base travels: every imported version uses it.
		{name: "import with the draft", via: "import", withDraft: true, want: frozenRoundTripLiveBody},
		{name: "fork with the draft", via: "fork", withDraft: true, want: frozenRoundTripLiveBody},
		// Only the frozen copy travels: it is the only text the file has, so it
		// becomes the imported skill's base.
		{name: "import of the published version alone", via: "import", want: frozenRoundTripFrozenBody},
		{name: "fork of the published version alone", via: "fork", want: frozenRoundTripFrozenBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := newImportLinkPool(t)
			handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true))
			applicationID, sourceSkillID, sourceVersionIDs := seedFrozenRoundTripAgent(t, pool, tc.withDraft)

			document := exportRoundTrip(t, handler, applicationID, http.StatusOK)
			assertExportMarksTheFrozenCopy(t, document)

			var code int
			var body string
			switch tc.via {
			case "import":
				recorder := importLinkDo(t, importLinkRouter(handler), skillRoundTripImportBody(t, document))
				code, body = recorder.Code, recorder.Body.String()
			default:
				recorder := forkSkillDo(t, handler, map[string]any{
					"applications": document["applications"],
					"skills":       document["skills"],
				})
				code, body = recorder.Code, recorder.Body.String()
			}
			if code != http.StatusCreated {
				t.Fatalf("%s status = %d, want %d, body = %s", tc.via, code, http.StatusCreated, body)
			}

			// No frozen copy, and no version named after one, in the target.
			if count := importLinkCount(t, pool, fmt.Sprintf(`
SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions
WHERE skill_id <> '%s' AND (name LIKE 'frozen-%%' OR status = 'embedded')`, sourceSkillID)); count != 0 {
				t.Fatalf("the %s wrote %d frozen skill versions into the target", tc.via, count)
			}

			attached := readAttachedSkillsExcept(t, pool, sourceVersionIDs...)
			wantRows := 1
			if tc.withDraft {
				wantRows = 2
			}
			if len(attached) != wantRows {
				t.Fatalf("the %s attached %d skills, want %d: %+v", tc.via, len(attached), wantRows, attached)
			}
			for _, row := range attached {
				if row.versionName != "base" || row.instructions != tc.want {
					t.Errorf("imported attachment resolves to version %q with %q, want base with %q",
						row.versionName, row.instructions, tc.want)
				}
			}
		})
	}
}

// seedFrozenRoundTripAgent seeds an agent whose published version pins a
// frozen copy of a skill, as a publish leaves it, and optionally a draft
// version that pins the skill's base. It answers the application, the source
// skill and the source agent versions.
func seedFrozenRoundTripAgent(t *testing.T, pool *pgxpool.Pool, withDraft bool) (objectids.ApplicationID, objectids.SkillID, []objectids.ApplicationVersionID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var applicationID objectids.ApplicationID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.applications (name, description, owner_id, created_at, updated_at)
VALUES ('frozen round trip agent', 'seeded', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`).Scan(&applicationID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	skillID := seedRoundTripSkill(t, ctx, pool, frozenRoundTripSkillName, map[string]string{"base": frozenRoundTripLiveBody}, objectids.ObjectID{})

	var frozenID objectids.SkillVersionID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.skill_versions (skill_id, name, instructions, author_id, status, parent_version_id, created_at)
SELECT $1, 'frozen-' || gen_random_uuid()::text, $2, author_id, 'embedded', id, now() AT TIME ZONE 'UTC'
FROM p_00000000000000000000000000000001.skill_versions WHERE skill_id = $1 AND name = 'base'
RETURNING id`, skillID, frozenRoundTripFrozenBody).Scan(&frozenID); err != nil {
		t.Fatalf("seed the frozen copy: %v", err)
	}

	var versionIDs []objectids.ApplicationVersionID
	if withDraft {
		draftID := seedSkillRoundTripVersion(t, ctx, pool, applicationID, "latest", "2 minutes")
		seedSkillRoundTripAttachment(t, ctx, pool, draftID, skillID, "base")
		versionIDs = append(versionIDs, draftID)
	}
	publishedID := seedSkillRoundTripVersion(t, ctx, pool, applicationID, "1.0.0", "1 minute")
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET status = 'published' WHERE id = $1`, publishedID); err != nil {
		t.Fatalf("mark the version published: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
VALUES ($1, 'agent', $2, $3, now() AT TIME ZONE 'UTC')`, publishedID, skillID, frozenID); err != nil {
		t.Fatalf("seed the frozen attachment: %v", err)
	}
	return applicationID, skillID, append(versionIDs, publishedID)
}

// assertExportMarksTheFrozenCopy checks the premise: the document carries the
// frozen copy, marked, so the import can tell it from a version of the skill.
func assertExportMarksTheFrozenCopy(t *testing.T, document map[string]any) {
	t.Helper()
	skills, _ := document["skills"].([]any)
	for _, raw := range skills {
		skill, _ := raw.(map[string]any)
		versions, _ := skill["versions"].([]any)
		for _, rawVersion := range versions {
			version, _ := rawVersion.(map[string]any)
			if frozen, _ := version["frozen"].(bool); frozen {
				return
			}
		}
	}
	t.Fatalf("the export carries no frozen skill version: %v", skills)
}

// TestReimportOfAFrozenCopyKeepsTheEditedBase: the frozen text becomes the
// imported skill's base only when the skill has none. Importing the same
// published export again, after the base was edited, must not put the old
// published text back over the edit.
func TestReimportOfAFrozenCopyKeepsTheEditedBase(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true))
	applicationID, sourceSkillID, _ := seedFrozenRoundTripAgent(t, pool, false)
	document := exportRoundTrip(t, handler, applicationID, http.StatusOK)

	if recorder := importLinkDo(t, importLinkRouter(handler), skillRoundTripImportBody(t, document)); recorder.Code != http.StatusCreated {
		t.Fatalf("first import status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const edited = "the base the user wrote after the import"
	tag, err := pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = $1
WHERE name = 'base' AND skill_id IN (SELECT id FROM p_00000000000000000000000000000001.skills WHERE name = $2 AND id <> $3)`,
		edited, frozenRoundTripSkillName, sourceSkillID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("edit the imported base: rows=%d err=%v", tag.RowsAffected(), err)
	}

	document = exportRoundTrip(t, handler, applicationID, http.StatusOK)
	if recorder := importLinkDo(t, importLinkRouter(handler), skillRoundTripImportBody(t, document)); recorder.Code != http.StatusCreated {
		t.Fatalf("second import status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var bases []string
	rows, err := pool.Query(ctx, `
SELECT version.instructions FROM p_00000000000000000000000000000001.skill_versions AS version
JOIN p_00000000000000000000000000000001.skills AS skill ON skill.id = version.skill_id
WHERE skill.name = $1 AND skill.id <> $2 AND version.name = 'base'`, frozenRoundTripSkillName, sourceSkillID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		bases = append(bases, text)
	}
	if len(bases) != 1 || bases[0] != edited {
		t.Fatalf("imported skill bases after the re-import = %q, want only the edited %q", bases, edited)
	}
}
