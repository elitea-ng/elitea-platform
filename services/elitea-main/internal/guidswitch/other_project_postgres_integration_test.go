package guidswitch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// otherProjectRows has the same numbers in both projects, so that a number that
// is read in the wrong project names another object, and not none. Project 1
// has the agents 1 and 2, project 2 has the agents 1 and 2 too, and the
// toolkits and skills likewise; the versions 1 and 2 exist in both.
const otherProjectRows = `
INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1), ('a2', 1);
INSERT INTO p_2.applications (name, owner_id) VALUES ('b1', 1), ('b2', 1);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1), (2, 'v2', 1);
INSERT INTO p_2.application_versions (application_id, name, author_id) VALUES (1, 'w1', 1), (2, 'w2', 1);
INSERT INTO p_1.skills (name, description, owner_id, author_id) VALUES ('s1', 'd', 1, 1), ('s2', 'd', 1, 1);
INSERT INTO p_2.skills (name, description, owner_id, author_id) VALUES ('r1', 'd', 1, 1), ('r2', 'd', 1, 1);
INSERT INTO p_1.chat_conversations (name, author_id) VALUES ('c1', 1);

-- Participants of agents of this project, of another project, and of a project that is gone.
INSERT INTO p_1.chat_participants (entity_name, entity_meta) VALUES
  ('application', '{"id": 1, "project_id": 1}'),
  ('application', '{"id": 1, "project_id": 2}'),
  ('application', '{"id": 2}'),
  ('application', '{"id": 7, "project_id": 2}'),
  ('application', '{"id": 1, "project_id": 99}'),
  ('user', '{"id": 2}');
-- The version in the settings of a mapping is in the project of its participant.
INSERT INTO p_1.chat_participant_mapping (conversation_id, participant_id, entity_settings) VALUES
  (1, 1, '{"version_id": 2}'), (1, 2, '{"version_id": 2}'), (1, 3, '{"version_id": 2}'), (1, 5, '{"version_id": 2}');
UPDATE p_1.chat_conversations SET meta = '{
  "single_participant": {"entity_name": "application", "entity_meta": {"id": 1, "project_id": 2}, "entity_settings": {"version_id": "2"}},
  "editor_test": {"application_id": 2, "application_version_id": 2, "project_id": 2}}' WHERE id = 1;

-- Forks and publications name their origin and the project of it.
UPDATE p_1.applications SET meta = '{"parent_entity_id": 2, "parent_project_id": 2}' WHERE id = 1;
UPDATE p_1.applications SET meta = '{"parent_entity_id": 2}' WHERE id = 2;
UPDATE p_1.application_versions SET meta = '{"source_application_id": 2, "source_version_id": "2", "source_project_id": 2, "parent_entity_id": 1, "parent_project_id": 2}' WHERE id = 1;
UPDATE p_1.skills SET meta = '{"parent_entity_id": 2, "parent_project_id": 2}' WHERE id = 1;

INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id, settings, meta) VALUES
  ('app', 'application', 1, 1, '{"application_id": 1, "application_version_id": 2, "project_id": 2}', '{"parent_entity_id": 2, "parent_project_id": 2}'),
  ('own', 'application', 1, 1, '{"application_id": 1, "version_id": 1}', '{}'),
  ('jira-number', 'jira', 1, 1, '{"project_id": 4711}', '{}'),
  ('jira-text', 'jira', 1, 1, '{"project_id": "ABC"}', '{}');
INSERT INTO p_2.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, 1), ('t2', 'x', 1, 1);
-- A hidden child chat of a local run names its agent and version; a provider chat
-- question names its toolkit; a finished-run notification names the chat.
INSERT INTO p_1.chat_conversations (name, author_id, meta) VALUES ('child', 1, '{"child_application_id": 2, "child_version_id": 2}');
INSERT INTO p_1.chat_message_group (uuid, author_participant_id, conversation_id, meta) VALUES (gen_random_uuid(), 1, 1, '{"toolkit_id": 2, "source": "provider"}');
INSERT INTO centry.notifications (project_id, user_id, event_type, meta) VALUES
  (1, 1, 'run_finished', '{"thread_id": "1"}'),
  (1, 1, 'run_finished', '{"thread_id": "77"}'),
  (1, 1, 'run_finished', '{"thread_id": "11111111-1111-4111-8111-111111111111"}');
INSERT INTO p_1.skill_versions (skill_id, name, author_id, instructions) VALUES (1, 'sv', 1, 'i');
INSERT INTO p_2.skill_versions (skill_id, name, author_id, instructions) VALUES (1, 'rv', 1, 'i'), (2, 'rw', 1, 'i');
UPDATE p_1.skill_versions SET meta = '{"parent_entity_id": 2, "parent_version_id": 2, "parent_project_id": 2, "source_skill_id": 1, "source_version_id": 1, "source_project_id": 0}';
`

func TestIDsOfAnotherProjectAreReadInThatProject(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, otherProjectRows)

	guid := func(sql string) string { return scalar[string](t, pool, sql) }
	project1, project2 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`), guid(`SELECT uuid::text FROM centry.project WHERE id = 2`)
	app1p1, app2p1 := guid(`SELECT uuid::text FROM p_1.applications WHERE id = 1`), guid(`SELECT uuid::text FROM p_1.applications WHERE id = 2`)
	app1p2, app2p2 := guid(`SELECT uuid::text FROM p_2.applications WHERE id = 1`), guid(`SELECT uuid::text FROM p_2.applications WHERE id = 2`)
	ver1p1, ver2p1 := guid(`SELECT uuid::text FROM p_1.application_versions WHERE id = 1`), guid(`SELECT uuid::text FROM p_1.application_versions WHERE id = 2`)
	ver2p2 := guid(`SELECT uuid::text FROM p_2.application_versions WHERE id = 2`)
	skill1p1, skill2p2 := guid(`SELECT uuid::text FROM p_1.skills WHERE id = 1`), guid(`SELECT uuid::text FROM p_2.skills WHERE id = 2`)
	sver1p1, sver2p2 := guid(`SELECT uuid::text FROM p_1.skill_versions WHERE id = 1`), guid(`SELECT uuid::text FROM p_2.skill_versions WHERE id = 2`)
	tool2p1 := guid(`SELECT uuid::text FROM p_1.elitea_tools WHERE id = 2`)
	tool2p2 := guid(`SELECT uuid::text FROM p_2.elitea_tools WHERE id = 2`)
	require.NotEqual(t, app1p1, app1p2, "the same number is two objects")
	require.NotEqual(t, ver2p1, ver2p2)

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		MappingFile: filepath.Join(t.TempDir(), "guid-mapping.csv"), After: []guidswitch.Step{claimStep{keys: keys}}}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))

	p1, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	q := func(sql string) string { return strings.ReplaceAll(sql, "$S", pgx.Identifier{p1}.Sanitize()) }
	doc := func(sql string) string { return scalar[string](t, pool, q(sql)) }

	// A participant is the agent of the project it names: 1 of project 1, 1 of
	// project 2, 2 of its own project when it names none. Agent 7 of project 2
	// does not exist, and project 99 is gone, so the id is emptied.
	participants := column(t, pool, q(`SELECT entity_meta::text FROM $S.chat_participants ORDER BY entity_name, entity_meta::text`))
	require.Len(t, participants, 6)
	want := []string{
		fmt.Sprintf(`{"id": %q, "project_id": %q}`, app1p1, project1),
		fmt.Sprintf(`{"id": %q, "project_id": %q}`, app1p2, project2),
		fmt.Sprintf(`{"id": %q}`, app2p1),
		fmt.Sprintf(`{"id": null, "project_id": %q}`, project2),
		`{"id": null, "project_id": null}`,
		fmt.Sprintf(`{"id": %q}`, guid(`SELECT uuid::text FROM public.auth_core__user WHERE id = 2`)),
	}
	for _, w := range want {
		found := false
		for _, have := range participants {
			var a, b map[string]any
			require.NoError(t, json.Unmarshal([]byte(w), &a))
			require.NoError(t, json.Unmarshal([]byte(have), &b))
			found = found || reflect.DeepEqual(a, b)
		}
		require.Truef(t, found, "no participant %s in %v", w, participants)
	}
	// The version of a mapping is in the project of its participant.
	versions := column(t, pool, q(`SELECT COALESCE(m.entity_settings->>'version_id', 'null') FROM $S.chat_participant_mapping m JOIN $S.chat_participants p ON p.id = m.participant_id ORDER BY (p.entity_meta->>'project_id') NULLS FIRST, p.entity_meta->>'id'`))
	require.ElementsMatch(t, []string{ver2p1, ver2p1, ver2p2, "null"}, versions)

	chat := func(path string) string {
		return doc(`SELECT COALESCE(meta #>> '{` + path + `}', 'null') FROM $S.chat_conversations WHERE name = 'c1'`)
	}
	require.Equal(t, app1p2, chat("single_participant,entity_meta,id"))
	require.Equal(t, project2, chat("single_participant,entity_meta,project_id"))
	require.Equal(t, ver2p2, chat("single_participant,entity_settings,version_id"))
	require.Equal(t, app2p2, chat("editor_test,application_id"))
	require.Equal(t, ver2p2, chat("editor_test,application_version_id"))

	chat1 := guid(q(`SELECT id::text FROM $S.chat_conversations WHERE name = 'c1'`))
	child := column(t, pool, q(`SELECT meta->>'child_application_id' || ' ' || (meta->>'child_version_id') FROM $S.chat_conversations WHERE name = 'child'`))
	require.Equal(t, []string{app2p1 + " " + ver2p1}, child)
	require.Equal(t, tool2p1, guid(q(`SELECT meta->>'toolkit_id' FROM $S.chat_message_group`)))
	require.Equal(t, "provider", guid(q(`SELECT meta->>'source' FROM $S.chat_message_group`)))
	// The thread of a finished run is the chat; a chat that is gone leaves it empty;
	// a GUID that a newer row wrote stays.
	require.ElementsMatch(t, []string{chat1, "null", "11111111-1111-4111-8111-111111111111"},
		column(t, pool, `SELECT COALESCE(meta->>'thread_id', 'null') FROM centry.notifications WHERE event_type = 'run_finished'`))

	field := func(table, column, key, name string) string {
		return doc(fmt.Sprintf(`SELECT COALESCE(%s #>> '{%s}', 'null') FROM $S.%s WHERE name = '%s'`, column, key, table, name))
	}
	require.Equal(t, app2p2, field("applications", "meta", "parent_entity_id", "a1"), "the origin is in the project that the fork names")
	require.Equal(t, project2, field("applications", "meta", "parent_project_id", "a1"))
	require.Equal(t, app2p1, field("applications", "meta", "parent_entity_id", "a2"), "no project is named: the project of the row")
	require.Equal(t, app2p2, field("application_versions", "meta", "source_application_id", "v1"))
	require.Equal(t, ver2p2, field("application_versions", "meta", "source_version_id", "v1"))
	require.Equal(t, app1p2, field("application_versions", "meta", "parent_entity_id", "v1"))
	require.Equal(t, skill2p2, field("skills", "meta", "parent_entity_id", "s1"))
	require.Equal(t, skill2p2, field("skill_versions", "meta", "parent_entity_id", "sv"))
	require.Equal(t, sver2p2, field("skill_versions", "meta", "parent_version_id", "sv"))
	require.Equal(t, skill1p1, field("skill_versions", "meta", "source_skill_id", "sv"), "project 0 is no project: the project of the row")
	require.Equal(t, sver1p1, field("skill_versions", "meta", "source_version_id", "sv"))

	// A toolkit of an agent names the project of the agent. A toolkit of an
	// external service keeps the number or the text of its own project_id.
	require.Equal(t, app1p2, field("elitea_tools", "settings", "application_id", "app"))
	require.Equal(t, ver2p2, field("elitea_tools", "settings", "application_version_id", "app"))
	require.Equal(t, project2, field("elitea_tools", "settings", "project_id", "app"))
	require.Equal(t, tool2p2, field("elitea_tools", "meta", "parent_entity_id", "app"))
	require.Equal(t, app1p1, field("elitea_tools", "settings", "application_id", "own"))
	require.Equal(t, ver1p1, field("elitea_tools", "settings", "version_id", "own"))
	require.Equal(t, "number", doc(`SELECT jsonb_typeof(settings -> 'project_id') FROM $S.elitea_tools WHERE name = 'jira-number'`))
	require.Equal(t, "4711", field("elitea_tools", "settings", "project_id", "jira-number"))
	require.Equal(t, "ABC", field("elitea_tools", "settings", "project_id", "jira-text"))
}
