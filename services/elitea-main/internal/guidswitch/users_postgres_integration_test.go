package guidswitch_test

// The users of the upgrade (epic #4672, story #4674). A database of the real
// migrations is seeded with rows that name people, the switch runs with the
// steps of the identity kinds, and each "done when" of the story is read back.

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const usersRows = `
-- Two personal projects and a user that has none.
UPDATE centry.project SET name = 'project_user_1' WHERE id = 1;
UPDATE centry.project SET name = 'project_user_2' WHERE id = 2;
INSERT INTO public.auth_core__user (id, email, name) VALUES (3, 'three@example.test', 'three');
-- Old names were free text: a second and a third project with the name of person 1,
-- one for a person that is gone, and two typed names that are the same.
INSERT INTO centry.project (id, name, owner_id, create_success) VALUES
  (71, 'project_user_1', 2, true), (72, 'project_user_1', 3, true), (73, 'project_user_99', 2, true),
  (74, 'project_user_test', 2, true), (75, 'project_user_test', 3, true);

-- The text forms: "user:<n>", a bare number, a number of a user that is gone, and a name.
INSERT INTO centry.platform_config (section, key, value, updated_by) VALUES
  ('users_test', 'prefixed', '1', 'user:1'),
  ('users_test', 'bare', '1', '2'),
  ('users_test', 'gone', '1', 'user:99'),
  ('users_test', 'system', '1', 'system');

-- The rules of the gateway for people: a list that names a deleted user and a flat one.
INSERT INTO gateway.governance_config (type, name, data) VALUES
  ('rate_limit', 'users-scope', '{"scope": {"user_ids": [1, 2, 99], "project_ids": [1]}}'),
  ('rate_limit', 'users-flat', '{"user_ids": [2]}');

-- The users a message names, a chat of one user, and the participants of users.
INSERT INTO p_1.chat_message_group (conversation_id, meta) VALUES (1, '{"mentioned_user_ids": [1, 99, 2]}');
INSERT INTO p_1.chat_conversations (name, author_id, meta) VALUES
  ('with a user', 1, '{"single_participant": {"entity_name": "user", "entity_meta": {"id": 2}}}');
INSERT INTO p_1.chat_participants (entity_name, entity_meta) VALUES ('user', '{"id": 99}'), ('user', '{"id": 1}');

-- The keys of the evidence of a personal token: the number of the token.
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds) VALUES ('s1', 1, 'form', now() + interval '1 day', 3600);
INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at) VALUES (repeat('a', 64), '{"user_id": 1}', now() + interval '1 day');

-- A user hold, and the old audit rows of the same person.
INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', 2, 'case of a person', 1);
INSERT INTO centry.audit_events (event_type, action, user_id, user_email, duration_ms, is_error) VALUES ('api', 'POST /old', 2, 'two@example.test', 1, false);
`

// usersRun runs the switch with the steps of the identity kinds and of the audit evidence.
func usersRun(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	runTheSwitch(t, pool, []guidswitch.Step{guidswitch.SessionsStep{}}, []guidswitch.Step{guidswitch.PersonalProjectsStep{}})
}

// runTheSwitch runs the switch with the steps of the test before and after the
// conversion. A column that waits for a step that the test does not run is claimed.
func runTheSwitch(t *testing.T, pool *pgxpool.Pool, before, after []guidswitch.Step) {
	t.Helper()
	ctx := context.Background()
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)
	claimed := map[string]bool{}
	for _, step := range append(append(guidswitch.AuditEvidenceSteps(), before...), after...) {
		if converter, ok := step.(guidswitch.Converter); ok {
			for _, key := range converter.Converts() {
				claimed[key] = true
			}
		}
	}
	var keys []string
	for _, d := range report.Deferred {
		if !claimed[d.Column] {
			keys = append(keys, d.Column)
		}
	}
	o := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		MappingFile: filepath.Join(t.TempDir(), "guid-mapping.csv"), MappingTable: true, RunID: "users",
		Before: before,
		After:  append(append([]guidswitch.Step{claimStep{keys: keys}}, after...), guidswitch.AuditEvidenceSteps()...)}
	summary, err := guidswitch.RunWithSummary(ctx, pool, platformmigrations.IDColumns, o)
	require.NoError(t, err)
	require.True(t, summary.Finished)
}

func TestTheUsersOfASeededDatabaseAreGUIDsAfterTheUpgrade(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, usersRows)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	user1, user2 := guid(`SELECT uuid::text FROM public.auth_core__user WHERE id = 1`), guid(`SELECT uuid::text FROM public.auth_core__user WHERE id = 2`)
	project1, project2 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`), guid(`SELECT uuid::text FROM centry.project WHERE id = 2`)
	require.NotEqual(t, user1, user2)

	usersRun(t, pool)

	// Every column, JSON value and text that names a user holds the GUID.
	require.Equal(t, user1, guid(`SELECT updated_by FROM centry.platform_config WHERE key = 'prefixed'`)[len("user:"):], "user:<n> holds the GUID after the prefix")
	require.True(t, strings.HasPrefix(guid(`SELECT updated_by FROM centry.platform_config WHERE key = 'prefixed'`), "user:"))
	require.Equal(t, user2, guid(`SELECT updated_by FROM centry.platform_config WHERE key = 'bare'`))
	require.Equal(t, "system", guid(`SELECT updated_by FROM centry.platform_config WHERE key = 'system'`), "a name is not a number")
	require.Equal(t, "null", guid(`SELECT COALESCE(updated_by, 'null') FROM centry.platform_config WHERE key = 'gone'`), "a user that is gone is nothing")

	// A rule of the gateway for a user is not lost; the user that is gone is dropped from the list.
	require.JSONEq(t, fmt.Sprintf(`{"scope": {"user_ids": [%q, %q], "project_ids": [%q]}}`, user1, user2, project1),
		guid(`SELECT data::text FROM gateway.governance_config WHERE name = 'users-scope'`))
	require.JSONEq(t, fmt.Sprintf(`{"user_ids": [%q]}`, user2), guid(`SELECT data::text FROM gateway.governance_config WHERE name = 'users-flat'`))

	p1, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	// Mentions, participants of users and the chat of one user.
	require.JSONEq(t, fmt.Sprintf(`{"mentioned_user_ids": [%q, %q]}`, user1, user2),
		guid(`SELECT meta::text FROM `+p1+`.chat_message_group WHERE meta ? 'mentioned_user_ids'`))
	require.JSONEq(t, fmt.Sprintf(`{"single_participant": {"entity_name": "user", "entity_meta": {"id": %q}}}`, user2),
		guid(`SELECT meta::text FROM `+p1+`.chat_conversations WHERE name = 'with a user'`))
	require.ElementsMatch(t, []string{fmt.Sprintf(`{"id": %q}`, user1), fmt.Sprintf(`{"id": %q}`, user2), `{"id": null}`},
		column(t, pool, `SELECT entity_meta::text FROM `+p1+`.chat_participants WHERE entity_name = 'user'`))
	// The same number names a user in a column of users and a project in owner_id of an agent.
	require.NotEqual(t, user1, guid(`SELECT owner_id::text FROM `+p1+`.applications WHERE name = 'a1'`))

	// Old numbers: the sessions are gone, the user keeps its order number in seq, and the number is in the map.
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_auth.browser_sessions`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_auth.form_sessions`))
	require.EqualValues(t, 3, scalar[int64](t, pool, `SELECT seq FROM public.auth_core__user WHERE email = 'three@example.test'`), "the old number is the order number in seq")
	require.Equal(t, user2, guid(`SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'user' AND old_number = 2 AND old_project_number = 0`))

	// A personal project is found by the new name, and nobody has a second one.
	require.Equal(t, "project_user_"+user1, guid(`SELECT name FROM centry.project WHERE id = $1::uuid`, project1))
	require.Equal(t, "project_user_"+user2, guid(`SELECT name FROM centry.project WHERE id = $1::uuid`, project2))
	require.Equal(t, []string{"project_user_1", "project_user_1", "project_user_99", "project_user_test", "project_user_test"},
		column(t, pool, `SELECT name FROM centry.project WHERE name LIKE 'project\_user\_%' AND name !~ '-' ORDER BY name`),
		"a second project with the name of a person keeps its name and is an ordinary project")

	// The check of a finished database finds no number in these kinds.
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.True(t, report.Finished)
	require.Empty(t, report.Problems)
}

var userNumberInText = regexp.MustCompile(`user:[0-9]{1,19}($|[^0-9a-fA-F-])`)

// The check finds a number left inside a text like user:<n>.
func TestTheCheckFindsAUserNumberLeftInATextAfterTheUpgrade(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, usersRows)
	usersRun(t, pool)
	exec(t, pool, `UPDATE centry.platform_config SET updated_by = 'user:7' WHERE key = 'prefixed'`)
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	found := false
	for _, p := range report.Problems {
		found = found || (strings.Contains(p.Problem, `"platform_config".updated_by`) && strings.Contains(p.Problem, "a number is left"))
	}
	require.True(t, found, "a user:<n> left in a listed text is a problem: %v", report.Problems)
	require.True(t, userNumberInText.MatchString("user:7"))
}

// A legal hold still protects the same person, and the erasure finds the old rows and the new ones.
func TestALegalHoldAndTheErasureFollowThePersonToTheGUID(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, usersRows)
	user2 := scalar[string](t, pool, `SELECT uuid::text FROM public.auth_core__user WHERE id = 2`)
	usersRun(t, pool)

	// The hold keeps the number as evidence and names the person by the GUID too.
	require.Equal(t, user2, scalar[string](t, pool, `SELECT user_guid::text FROM elitea_runtime.legal_holds WHERE scope = 'user'`))
	require.EqualValues(t, 2, scalar[int64](t, pool, `SELECT user_id FROM elitea_runtime.legal_holds WHERE scope = 'user'`))
	require.True(t, scalar[bool](t, pool, `SELECT elitea_runtime.audit_events_user_held($1::uuid)`, user2))
	require.False(t, scalar[bool](t, pool, `SELECT elitea_runtime.audit_events_user_held($1::uuid)`, "00000000-0000-4000-8000-0000000000aa"))

	// A new row of the same person carries the GUID.
	exec(t, pool, `INSERT INTO centry.audit_events (event_type, action, user_guid, user_email, duration_ms, is_error) VALUES ('api', 'POST /new', $1::uuid, 'two@example.test', 1, false)`, user2)

	id, err := objectids.ParseUserID(user2)
	require.NoError(t, err)
	// The person is deleted; the hold wins, so the erasure waits.
	exec(t, pool, `DELETE FROM public.auth_core__user WHERE id = $1::uuid`, user2)
	erase := func() audit.PersonErasure {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		result, err := audit.ErasePerson(ctx, tx, id, "two@example.test")
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
		return result
	}
	require.True(t, erase().Deferred)
	require.Equal(t, 2, scalar[int](t, pool, `SELECT count(user_email) FROM centry.audit_events WHERE user_email = 'two@example.test'`), "both rows keep the address under the hold")

	exec(t, pool, `UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = (SELECT id FROM public.auth_core__user WHERE seq = 1) WHERE scope = 'user'`)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	n, err := audit.FinishErasure(ctx, tx, id)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.EqualValues(t, 2, n, "the old row (by the number of the map) and the new row (by the GUID) are one set")
	require.Zero(t, scalar[int](t, pool, `SELECT count(user_email) FROM centry.audit_events WHERE user_email = 'two@example.test'`))
}
