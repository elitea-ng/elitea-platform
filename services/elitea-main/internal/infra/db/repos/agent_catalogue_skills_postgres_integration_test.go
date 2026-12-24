package repos

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
	if _, err := pool.Exec(t.Context(), `
-- The catalogue application is the twin of the publisher's application 231.
INSERT INTO p_2.applications (id, name, shared_owner_id, shared_id) VALUES (131, 'twin', 3, 231);
INSERT INTO p_3.applications (id, name) VALUES (231, 'agent'), (232, 'other agent');
INSERT INTO p_2.applications (id, name, shared_owner_id, shared_id) VALUES (132, 'gone', 99, 231);
UPDATE p_2.application_versions SET shared_owner_id = 3, shared_id = 241 WHERE id = 141;

INSERT INTO p_3.application_versions (id, application_id, name, status, author_id, uuid, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES
  (242, 231, 'draft', 'draft', 11, '80000000-0000-4000-8000-000000000342', '{}'::jsonb, 'draft', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
  (243, 232, 'other', 'published', 11, '80000000-0000-4000-8000-000000000343', '{}'::jsonb, 'other agent', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC');
INSERT INTO p_3.skills (id, name, description) VALUES
  (1, 'house-rule', 'the frozen one'), (2, 'draft-only', 'only on the draft'), (3, 'other-agent', 'of another agent'), (4, 'a-pipeline-skill', 'not an agent attachment');
INSERT INTO p_3.skill_versions (id, skill_id, name, instructions) VALUES
  (11, 1, 'base', 'LIVE EDITED TEXT, after the publish'),
  (12, 1, 'frozen-copy', 'FROZEN TOKEN-A'),
  (21, 2, 'base', 'DRAFT TOKEN-B'),
  (31, 3, 'base', 'OTHER AGENT TOKEN-C'),
  (41, 4, 'base', 'PIPELINE TOKEN-D');
INSERT INTO p_3.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id) VALUES
  (241, 'agent', 1, 12), (242, 'agent', 2, 21), (243, 'agent', 3, 31), (241, 'pipeline', 4, 41);
-- What the publisher's project holds that the version does not: a toolkit with a secret and a package file.
INSERT INTO p_3.elitea_tools (id, type, name, description, settings, author_id, meta, created_at)
  VALUES (351, 'github', 'repo', 'repo', '{"token":"SECRET-VALUE"}'::jsonb, 11, '{}'::jsonb, now() AT TIME ZONE 'UTC');
CREATE TABLE p_3.skill_version_files (id SERIAL PRIMARY KEY, skill_version_id INTEGER NOT NULL, path TEXT NOT NULL, content TEXT NOT NULL);
INSERT INTO p_3.skill_version_files (skill_version_id, path, content) VALUES (12, 'scripts/run.sh', 'PACKAGE-FILE-BODY');

INSERT INTO p_2.application_versions (id, application_id, name, status, author_id, uuid, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, shared_owner_id, shared_id, created_at) VALUES
  (149, 132, 'publisher-project-gone', 'published', 11, '80000000-0000-4000-8000-000000000249', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, 99, 241, now() AT TIME ZONE 'UTC');
-- The catalogue twins: the origin is what the publish wrote in shared_owner_id / shared_id.
INSERT INTO p_2.application_versions (id, application_id, name, status, author_id, uuid, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, shared_owner_id, shared_id, created_at) VALUES
  (144, 131, 'tampered-meta', 'published', 11, '80000000-0000-4000-8000-000000000244', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{"source_project_id":3,"source_version_id":"243"}'::jsonb, '{}'::jsonb, 3, 241, now() AT TIME ZONE 'UTC'),
  (145, 131, 'unpublished-clone', 'published', 11, '80000000-0000-4000-8000-000000000245', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, 3, 242, now() AT TIME ZONE 'UTC'),
  (146, 131, 'gone-clone', 'published', 11, '80000000-0000-4000-8000-000000000246', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, 3, 999, now() AT TIME ZONE 'UTC'),
  (147, 131, 'no-origin', 'published', 11, '80000000-0000-4000-8000-000000000247', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{"source_project_id":3,"source_version_id":"241"}'::jsonb, '{}'::jsonb, NULL, NULL, now() AT TIME ZONE 'UTC'),
  (148, 131, 'other-agents-clone', 'published', 11, '80000000-0000-4000-8000-000000000248', '{}'::jsonb, 'twin',
    '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, 3, 243, now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatal(err)
	}
}

type catalogueSkill map[string]any

func catalogueRunSkills(t *testing.T, pool *pgxpool.Pool, versionID int32) (runtime []catalogueSkill, source []catalogueSkill, raw string) {
	t.Helper()
	repository, err := NewCurrentAgentStartRepository(pool, objectids.ProjectIDFromTestNumber(uint64(catalogueTurnCatalogueProject)))
	if err != nil {
		t.Fatal(err)
	}
	runtimeDetails, sourceDetails, err := repository.resolveCatalogueApplicationSourceAndRuntime(
		context.Background(), currentCatalogueApplicationReference{applicationID: objectids.ApplicationIDFromTestNumber(uint64(int64(catalogueApplicationOf(versionID)))), versionID: objectids.ApplicationVersionIDFromTestNumber(uint64(int64(versionID)))})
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
	for versionID, why := range map[int32]string{145: "an unpublished clone", 146: "a clone that does not exist", 147: "a twin with no origin"} {
		if runtime, _, _ := catalogueRunSkills(t, pool, versionID); len(runtime) != 0 {
			t.Fatalf("%s gave skills %v", why, skillNames(runtime))
		}
	}
	// 149: the publisher's project (99) is gone. The run goes on without skills; it does not fail.
	if runtime, _, _ := catalogueRunSkills(t, pool, 149); len(runtime) != 0 {
		t.Fatalf("a deleted publisher project gave skills %v", skillNames(runtime))
	}
	// Unpublishing the clone of 141 takes its skills away at once.
	if _, err := pool.Exec(t.Context(), `UPDATE p_3.application_versions SET status = 'draft' WHERE id = 241`); err != nil {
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

	repository, err := NewCurrentAgentStartRepository(pool, objectids.ProjectIDFromTestNumber(uint64(catalogueTurnCatalogueProject)))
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
func catalogueApplicationOf(versionID int32) int32 {
	if versionID == 149 {
		return 132
	}
	return 131
}
