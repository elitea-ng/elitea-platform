package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// #3757: a run from the Marketplace reads the skills the publisher froze into
// the published version, from the PUBLISHER's schema. These cases pin what that
// read may and may not reach. The catalogue project is p_2 and the publisher
// is p_3 (the fixture's "stranger", which already holds a published version).

// seedCataloguePublisherSkills gives the publisher: a published agent version
// (241) with one frozen skill, a draft version of the same agent (242) with a
// skill of its own, another agent's published version (243) with another
// skill, and things the read must never reach. The catalogue twins differ only
// in the origin the publish wrote on them.
func seedCataloguePublisherSkills(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	db := dbtest.On(pool)
	p2, p3 := db.Schema(catalogueTurnCatalogueProject), db.Schema(catalogueTurnStrangerProject)
	// The catalogue application is the twin of the publisher's application 231.
	db.Exec(t, fmt.Sprintf(`
UPDATE %[1]s.applications SET name = 'twin', shared_owner_id = %[3]s, shared_id = %[4]s WHERE id = %[5]s;
INSERT INTO %[1]s.applications (id, name, owner_id, shared_owner_id, shared_id, created_at, updated_at) VALUES (%[6]s, 'gone', %[7]s, %[8]s, %[4]s, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC');
UPDATE %[1]s.application_versions SET shared_owner_id = %[3]s, shared_id = %[9]s WHERE id = %[10]s;
INSERT INTO %[2]s.applications (id, name, owner_id, created_at, updated_at) VALUES (%[11]s, 'other agent', %[3]s, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC');

INSERT INTO %[2]s.application_versions (id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES
  (%[12]s, %[4]s, 'draft', 'draft', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'draft', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
  (%[13]s, %[11]s, 'other', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'other agent', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
  -- A second published version of the same agent, with the same frozen skill: one origin names one twin, so the
  -- twin whose meta lies needs an origin of its own.
  (%[31]s, %[4]s, 'published-again', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'again', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC');
INSERT INTO %[2]s.skills (id, name, description, owner_id, author_id, created_at) VALUES
  (%[14]s, 'house-rule', 'the frozen one', %[3]s, '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC'), (%[15]s, 'draft-only', 'only on the draft', %[3]s, '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC'),
  (%[16]s, 'other-agent', 'of another agent', %[3]s, '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC'), (%[17]s, 'a-pipeline-skill', 'not an agent attachment', %[3]s, '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC');
INSERT INTO %[2]s.skill_versions (id, skill_id, name, instructions, author_id, created_at) VALUES
  (%[18]s, %[14]s, 'base', 'LIVE EDITED TEXT, after the publish', '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC'),
  (%[19]s, %[14]s, 'frozen-copy', 'FROZEN TOKEN-A', '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC'),
  (%[20]s, %[15]s, 'base', 'DRAFT TOKEN-B', '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC'),
  (%[21]s, %[16]s, 'base', 'OTHER AGENT TOKEN-C', '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC'),
  (%[22]s, %[17]s, 'base', 'PIPELINE TOKEN-D', '00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC');
INSERT INTO %[2]s.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at) VALUES
  (%[9]s, 'agent', %[14]s, %[19]s, now() AT TIME ZONE 'UTC'), (%[31]s, 'agent', %[14]s, %[19]s, now() AT TIME ZONE 'UTC'), (%[12]s, 'agent', %[15]s, %[20]s, now() AT TIME ZONE 'UTC'), (%[13]s, 'agent', %[16]s, %[21]s, now() AT TIME ZONE 'UTC'), (%[9]s, 'pipeline', %[17]s, %[22]s, now() AT TIME ZONE 'UTC');
-- What the publisher's project holds that the version does not: a toolkit with a secret and a package file.
INSERT INTO %[2]s.elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at) VALUES (%[23]s, 'github', 'repo', 'repo', '{"token":"SECRET-VALUE"}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, now() AT TIME ZONE 'UTC');
-- The package file rows are metadata (the bodies live in the object store); the marker rides in a column
-- a leak would copy, so the check below still sees a copied row.
INSERT INTO %[2]s.skill_version_files (skill_version_id, path, path_lower, size_bytes, sha256, content_type, is_text, created_at)
VALUES (%[19]s, 'scripts/run.sh', 'scripts/run.sh', 17, repeat('a', 64), 'text/plain; marker=PACKAGE-FILE-BODY', true, now());

-- The catalogue twins: the origin is what the publish wrote in shared_owner_id / shared_id.
INSERT INTO %[1]s.application_versions (id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, shared_owner_id, shared_id, created_at) VALUES
  (%[24]s, %[6]s, 'publisher-project-gone', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, %[8]s, %[9]s, now() AT TIME ZONE 'UTC'),
  (%[25]s, %[5]s, 'tampered-meta', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', jsonb_build_object('source_project_id', %[3]s::text, 'source_version_id', %[13]s::text), '{}'::jsonb, %[3]s, %[31]s, now() AT TIME ZONE 'UTC'),
  (%[26]s, %[5]s, 'unpublished-clone', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, %[3]s, %[12]s, now() AT TIME ZONE 'UTC'),
  (%[27]s, %[5]s, 'gone-clone', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, %[3]s, %[28]s, now() AT TIME ZONE 'UTC'),
  (%[29]s, %[5]s, 'no-origin', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', jsonb_build_object('source_project_id', %[3]s::text, 'source_version_id', %[9]s::text), '{}'::jsonb, NULL, NULL, now() AT TIME ZONE 'UTC'),
  (%[30]s, %[5]s, 'other-agents-clone', 'published', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, %[3]s, %[13]s, now() AT TIME ZONE 'UTC');`,
		p2, p3, "'00000000-0000-0000-0000-000000000003'", "'00000000-0000-0000-0000-000000000231'", "'00000000-0000-0000-0000-000000000131'", "'00000000-0000-0000-0000-000000000132'", "'00000000-0000-0000-0000-000000000003'", "'00000000-0000-0000-0000-000000000099'", "'00000000-0000-0000-0000-000000000241'", "'00000000-0000-0000-0000-000000000141'", "'00000000-0000-0000-0000-000000000232'", "'00000000-0000-0000-0000-000000000242'", "'00000000-0000-0000-0000-000000000243'", "'00000000-0000-0000-0000-000000000001'", "'00000000-0000-0000-0000-000000000002'", "'00000000-0000-0000-0000-000000000003'", "'00000000-0000-0000-0000-000000000004'", "'00000000-0000-0000-0000-000000000011'", "'00000000-0000-0000-0000-000000000012'", "'00000000-0000-0000-0000-000000000021'", "'00000000-0000-0000-0000-000000000031'", "'00000000-0000-0000-0000-000000000041'", "'00000000-0000-0000-0000-000000000351'", "'00000000-0000-0000-0000-000000000149'", "'00000000-0000-0000-0000-000000000144'", "'00000000-0000-0000-0000-000000000145'", "'00000000-0000-0000-0000-000000000146'", "'00000000-0000-0000-0000-000000000999'", "'00000000-0000-0000-0000-000000000147'", "'00000000-0000-0000-0000-000000000148'", "'00000000-0000-0000-0000-000000000244'"))
}

type catalogueSkill map[string]any

func catalogueRunSkills(t *testing.T, pool *pgxpool.Pool, versionID uint64) (runtime []catalogueSkill, source []catalogueSkill, raw string) {
	t.Helper()
	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}
	runtimeDetails, sourceDetails, err := repository.resolveCatalogueApplicationSourceAndRuntime(
		context.Background(), currentCatalogueApplicationReference{applicationID: objectids.ApplicationIDFromTestNumber(catalogueApplicationOf(versionID)), versionID: objectids.ApplicationVersionIDFromTestNumber(versionID)})
	if err != nil {
		t.Fatalf("version %d: %v", versionID, err)
	}
	decode := func(details json.RawMessage) []catalogueSkill {
		var version struct {
			Skills []catalogueSkill `json:"skills"`
		}
		if err := json.Unmarshal(details, &version); err != nil {
			t.Fatal(err)
		}
		return version.Skills
	}
	return decode(runtimeDetails), decode(sourceDetails), string(runtimeDetails)
}

func skillNames(skills []catalogueSkill) []string {
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, skill["name"].(string))
	}
	sort.Strings(names)
	return names
}

func TestPostgresCatalogueRunReadsOnlyTheSkillsFrozenInThatPublishedVersion(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	seedCataloguePublisherSkills(t, pool)

	runtime, source, _ := catalogueRunSkills(t, pool, 141)
	if got := skillNames(runtime); len(got) != 1 || got[0] != "house-rule" {
		t.Fatalf("skills of the published version = %v, want only house-rule (not the draft's, another agent's or a pipeline's)", got)
	}
	// The text the publish froze, not the skill's live version edited afterwards.
	if text := runtime[0]["instructions"]; text != "FROZEN TOKEN-A" {
		t.Fatalf("instructions = %v, want the frozen copy", text)
	}
	if got := skillNames(source); len(got) != 1 {
		t.Fatalf("the captured source carries %v", got)
	}

	// A twin whose origin names another agent's published clone (243, application 232) is not
	// the application the twin belongs to (231): it gives nothing, and never that agent's skill.
	if other, _, _ := catalogueRunSkills(t, pool, 148); len(other) != 0 {
		t.Fatalf("a clone of another application gave skills %v", skillNames(other))
	}
}

func TestPostgresCatalogueRunReachesNothingElseOfThePublishersProject(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	seedCataloguePublisherSkills(t, pool)

	runtime, _, raw := catalogueRunSkills(t, pool, 141)
	// Exactly the fixed projection of a skill, plus the flag: no secret, toolkit, file or other column.
	var keys []string
	for key := range runtime[0] {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	want := "description,icon_meta,instructions,name,published_with_agent,skill_id,skill_version_id,version_name"
	if strings.Join(keys, ",") != want {
		t.Fatalf("skill keys = %s, want %s", strings.Join(keys, ","), want)
	}
	for _, leaked := range []string{"SECRET-VALUE", "PACKAGE-FILE-BODY", "scripts/run.sh", "files_manifest", "OTHER AGENT", "DRAFT TOKEN", "PIPELINE TOKEN"} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("the run's version document carries %q", leaked)
		}
	}
	// The catalogue's own tools stay empty: the read adds skills only.
	var version struct {
		Tools []any `json:"tools"`
	}
	if err := json.Unmarshal([]byte(raw), &version); err != nil || len(version.Tools) != 0 {
		t.Fatalf("tools = %v (%v)", version.Tools, err)
	}
}

func TestPostgresCatalogueRunGivesNoSkillsWithoutAPublishedOrigin(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	seedCataloguePublisherSkills(t, pool)

	// 145: the clone was unpublished (a draft); 146: its id is gone; 147: the twin has no origin columns.
	for versionID, why := range map[uint64]string{145: "an unpublished clone", 146: "a clone that does not exist", 147: "a twin with no origin"} {
		if runtime, _, _ := catalogueRunSkills(t, pool, versionID); len(runtime) != 0 {
			t.Fatalf("%s gave skills %v", why, skillNames(runtime))
		}
	}
	// 149: the publisher's project (99) is gone. The run goes on without skills; it does not fail.
	if runtime, _, _ := catalogueRunSkills(t, pool, 149); len(runtime) != 0 {
		t.Fatalf("a deleted publisher project gave skills %v", skillNames(runtime))
	}
	// Unpublishing the clone of 141 takes its skills away at once.
	if _, err := pool.Exec(t.Context(), `UPDATE `+dbtest.On(pool).Schema(catalogueTurnStrangerProject)+`.application_versions SET status = 'draft' WHERE id = '00000000-0000-0000-0000-000000000241'`); err != nil {
		t.Fatal(err)
	}
	if runtime, _, _ := catalogueRunSkills(t, pool, 141); len(runtime) != 0 {
		t.Fatalf("an unpublished version still gave skills %v", skillNames(runtime))
	}
}

func TestPostgresCatalogueRunFollowsTheOriginColumnsNotTheMeta(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	seedCataloguePublisherSkills(t, pool)

	// 144's meta names another agent's published clone (243); its columns say 241.
	runtime, _, _ := catalogueRunSkills(t, pool, 144)
	if got := skillNames(runtime); len(got) != 1 || got[0] != "house-rule" {
		t.Fatalf("a changed meta moved the origin: %v", got)
	}
}

func TestPostgresCatalogueRunUsesTheSkillsOnceAcrossRepeatedReads(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	seedCataloguePublisherSkills(t, pool)

	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}
	// The first send, a regenerate and a continuation each resolve the turn again.
	for attempt := 1; attempt <= 3; attempt++ {
		target, err := repository.ResolveCurrentApplication(t.Context(), catalogueTurnRequest(catalogueTurnPublishedParticipant))
		if err != nil {
			t.Fatalf("resolve %d: %v", attempt, err)
		}
		for name, details := range map[string]json.RawMessage{"runtime": target.VersionDetails, "source": target.SourceVersionDetails} {
			var version struct {
				Skills []catalogueSkill `json:"skills"`
			}
			if err := json.Unmarshal(details, &version); err != nil || len(version.Skills) != 1 {
				t.Fatalf("resolve %d %s: skills = %v (%v), want one", attempt, name, version.Skills, err)
			}
		}
	}
}

// catalogueApplicationOf is the twin application a fixture twin version belongs to.
func catalogueApplicationOf(versionID uint64) uint64 {
	if versionID == 149 {
		return 132
	}
	return 131
}
