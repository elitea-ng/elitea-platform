package guidswitch_test

// These tests run the switch on a small database that has the shapes the real
// one has: object tables with a uuid column, foreign keys across schemas, a
// check, a partial index, a view and a trigger on a moving column, ids in
// arrays, in JSON and in text. The list in the test is a small one of its own,
// so a change of id_columns.json does not change what is checked here.

import (
	"bufio"
	"context"
	"fmt"
	"net/url"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

// lockedBuffer is the stderr of a child that is killed: the copy of the
// pipe may still write while the test reads what it holds, and a plain
// strings.Builder is a data race there.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

const list = `[
 {"scope":"shared","table":"centry.project","column":"id","type":"bigint","object":"project","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"elitea_chat.agent_teams","column":"id","type":"bigint","object":"agent_team","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"elitea_chat.agent_teams","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.schedules","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.schedules","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.schedules","column":"toolkit_ids","type":"bigint[]","object":"toolkit","decision":"moves","on_deleted":"remove-element"},
 {"scope":"shared","table":"public.schedules","column":"meta","path":"$.version_id","type":"jsonb","object":"agent_version","decision":"moves","on_deleted":"set-empty"},
 {"scope":"shared","table":"public.schedules","column":"meta","path":"$..source_project_id","type":"jsonb","object":"project","decision":"moves","on_deleted":"set-empty"},
 {"scope":"shared","table":"public.settings","column":"value","path":"$ (key = scope_project_ids)","type":"jsonb","object":"project","decision":"moves","on_deleted":"remove-element"},
 {"scope":"shared","table":"public.notes","column":"tenant_id","type":"text","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.notes","column":"id","type":"integer","object":"note","decision":"stays","on_deleted":"none"},
 {"scope":"shared","table":"public.strict","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.strict","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.evidence","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"keep-number"},
 {"scope":"project","table":"applications","column":"id","type":"bigint","object":"agent","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"applications","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"set-empty"},
 {"scope":"project","table":"application_versions","column":"id","type":"bigint","object":"agent_version","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"application_versions","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"},
 {"scope":"project","table":"elitea_tools","column":"id","type":"bigint","object":"toolkit","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"chat_conversations","column":"id","type":"bigint","object":"chat","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"chat_conversations","column":"agent_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"set-empty"},
 {"scope":"project","table":"pins","column":"conversation_id","type":"bigint","object":"chat","decision":"moves","on_deleted":"remove-row"}
]`

const sharedDDL = `
CREATE SCHEMA IF NOT EXISTS centry; CREATE SCHEMA IF NOT EXISTS elitea_chat;
CREATE TABLE centry.project (id bigserial PRIMARY KEY, name text, create_success boolean NOT NULL DEFAULT true, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE elitea_chat.agent_teams (id bigserial PRIMARY KEY, project_id bigint NOT NULL REFERENCES centry.project (id), uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE public.schedules (id bigserial PRIMARY KEY, project_id bigint REFERENCES centry.project (id), application_id bigint, toolkit_ids bigint[], meta jsonb);
CREATE TABLE public.strict (id serial PRIMARY KEY, project_id bigint, application_id bigint);
CREATE TABLE public.settings (key text PRIMARY KEY, value jsonb);
CREATE TABLE public.notes (id serial PRIMARY KEY, tenant_id text);
CREATE TABLE public.evidence (id serial PRIMARY KEY, project_id bigint);
CREATE FUNCTION public.noop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
`

const projectDDL = `
CREATE SCHEMA p_%[1]d;
CREATE TABLE p_%[1]d.applications (id bigserial PRIMARY KEY, name text, project_id bigint REFERENCES centry.project (id), uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE p_%[1]d.application_versions (id bigserial PRIMARY KEY, application_id bigint NOT NULL REFERENCES p_%[1]d.applications (id) ON DELETE CASCADE,
  uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE, CONSTRAINT application_versions_application_id_check CHECK (application_id > 0));
CREATE INDEX application_versions_open_idx ON p_%[1]d.application_versions (id) WHERE application_id > 0;
CREATE VIEW p_%[1]d.version_pairs AS SELECT v.id, v.application_id FROM p_%[1]d.application_versions v;
CREATE TRIGGER versions_touch BEFORE UPDATE OF application_id ON p_%[1]d.application_versions FOR EACH ROW EXECUTE FUNCTION public.noop();
CREATE TABLE p_%[1]d.elitea_tools (id bigserial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE p_%[1]d.chat_conversations (id bigserial PRIMARY KEY, agent_id bigint, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE p_%[1]d.pins (id serial PRIMARY KEY, conversation_id bigint NOT NULL REFERENCES p_%[1]d.chat_conversations (id));
`

// What the columns that the old release could not restore get instead.
var replacements = map[string]string{
	"index:application_versions:application_versions_open_idx":             `CREATE INDEX application_versions_open_idx ON {schema}.application_versions (id) WHERE application_id IS NOT NULL`,
	"check:application_versions:application_versions_application_id_check": `ALTER TABLE {schema}.application_versions ADD CONSTRAINT application_versions_application_id_check CHECK (application_id IS NOT NULL)`,
}

func adminURL(t *testing.T) string {
	t.Helper()
	dsn := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the GUID switch tests")
	}
	return dsn
}

func newDatabase(t *testing.T, seed bool) (*pgxpool.Pool, string) {
	t.Helper()
	pool, name := newEmptyDatabase(t)
	exec(t, pool, sharedDDL)
	for _, n := range []int{1, 2} {
		exec(t, pool, fmt.Sprintf(projectDDL, n))
	}
	if seed {
		seedRows(t, pool)
	}
	return pool, name
}

func newEmptyDatabase(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	return createDatabase(t, "")
}

// createDatabase makes a database for one test and drops it at the end. With a
// template it is a copy of that database.
func createDatabase(t *testing.T, template string) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := adminURL(t)
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	name := fmt.Sprintf("elitea_gswitch_%d_%d", os.Getpid(), time.Now().UnixNano())
	create := "CREATE DATABASE " + name
	if template != "" {
		create += " TEMPLATE " + template
	}
	_, err = admin.Exec(ctx, create)
	require.NoError(t, err)
	config, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	return pool, name
}

func seedRows(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	{
		exec(t, pool, `
INSERT INTO centry.project (name) VALUES ('one'), ('two');
INSERT INTO elitea_chat.agent_teams (project_id) VALUES (1), (99 - 98);
INSERT INTO p_1.applications (name, project_id) VALUES ('a1', 1), ('a2', 1);
INSERT INTO p_2.applications (name, project_id) VALUES ('b1', 2);
INSERT INTO p_1.application_versions (application_id) VALUES (1), (2);
INSERT INTO p_2.application_versions (application_id) VALUES (1);
INSERT INTO p_1.elitea_tools DEFAULT VALUES; INSERT INTO p_1.elitea_tools DEFAULT VALUES; INSERT INTO p_2.elitea_tools DEFAULT VALUES;
INSERT INTO p_1.chat_conversations (agent_id) VALUES (2), (77);
INSERT INTO p_1.pins (conversation_id) VALUES (1), (2);
INSERT INTO public.schedules (project_id, application_id, toolkit_ids, meta) VALUES
  (1, 1, '{1,2,55}', '{"version_id": 2, "source_project_id": 2, "keep": 5}'),
  (2, 1, '{1}', '{"version_id": 1, "nested": {"source_project_id": 1}}'),
  (1, 77, '{}', NULL);
INSERT INTO public.settings VALUES ('scope_project_ids', '[1, 2, 999]'), ('other', '[1, 2, 999]');
INSERT INTO public.notes (tenant_id) VALUES ('1'), ('2'), ('999'), (NULL);
INSERT INTO public.evidence (project_id) VALUES (1), (999);`)
	}
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	_, err := pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err, sql)
}

func scalar[T any](t *testing.T, pool *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var v T
	require.NoError(t, pool.QueryRow(context.Background(), sql, args...).Scan(&v), sql)
	return v
}

// claimStep is a plug-in step that says it converts some columns and does
// nothing. It stands for the steps of the other stories.
type claimStep struct{ keys []string }

func (claimStep) Name() string                                                      { return "claim" }
func (claimStep) Units(context.Context, *guidswitch.Env) ([]guidswitch.Unit, error) { return nil, nil }
func (c claimStep) Converts() []string                                              { return c.keys }

func options() guidswitch.Options {
	return guidswitch.Options{Confirm: true, Parallel: 4, Replacements: replacements, LockWait: 20 * time.Second, AllowDeferred: true, NoMappingFile: true,
		After: []guidswitch.Step{claimStep{keys: []string{"shared public.evidence.project_id"}}}}
}

// A run that leaves a column as a number keeps the only map of numbers to GUIDs
// and does not call itself finished.
func TestRunWithADeferredColumnKeepsTheHelperTables(t *testing.T) {
	pool, _ := newDatabase(t, true)
	ctx := context.Background()
	o := options()
	o.After = nil
	o.MappingFile = filepath.Join(t.TempDir(), "map.csv")
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(list), o))
	require.True(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.guid_map') IS NOT NULL`), "the map stays")
	finished, err := guidswitch.Finished(ctx, pool)
	require.NoError(t, err)
	require.False(t, finished)
	_, err = os.Stat(o.MappingFile)
	require.NoError(t, err, "the file of numbers is written anyway")

	// A plug-in that converts the column lets the run finish.
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(list), func() guidswitch.Options {
		o := options()
		o.MappingFile = filepath.Join(t.TempDir(), "map2.csv")
		return o
	}()))
	finished, err = guidswitch.Finished(ctx, pool)
	require.NoError(t, err)
	require.True(t, finished)
	require.False(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.guid_map') IS NOT NULL`))
	// A finished switch does not accept another list.
	changed := strings.Replace(list, `"column":"agent_id","type":"bigint","object":"agent","decision":"moves"`, `"column":"agent_id","type":"bigint","object":"agent","decision":"stays"`, 1)
	require.ErrorIs(t, guidswitch.Run(ctx, pool, []byte(changed), options()), guidswitch.ErrListChanged)
}

func TestRunRefusesAMappingPathThatCannotBeWritten(t *testing.T) {
	pool, _ := newDatabase(t, true)
	o := options()
	o.NoMappingFile = false
	o.MappingFile = filepath.Join(t.TempDir(), "missing", "map.csv")
	err := guidswitch.Run(context.Background(), pool, []byte(list), o)
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot be written")
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`), "nothing was started")
}

func TestRunRefusesWithoutAFileForTheOldNumbers(t *testing.T) {
	pool, _ := newDatabase(t, true)
	o := options()
	o.NoMappingFile = false
	err := guidswitch.Run(context.Background(), pool, []byte(list), o)
	require.ErrorIs(t, err, guidswitch.ErrNoMappingFile)
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`), "a refused run leaves nothing behind")
}

func TestRunRefusesWithoutTheConfirmation(t *testing.T) {
	pool, _ := newDatabase(t, true)
	err := guidswitch.Run(context.Background(), pool, []byte(list), guidswitch.Options{})
	require.ErrorIs(t, err, guidswitch.ErrNotConfirmed)
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`), "a refused run leaves nothing behind")
	require.Equal(t, "bigint", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'centry.project'::regclass AND attname = 'id'`))
}

func TestCheckChangesNothingAndCountsNumbersWithoutAnObject(t *testing.T) {
	pool, _ := newDatabase(t, true)
	before, err := guidswitch.ReadSignature(context.Background(), pool)
	require.NoError(t, err)
	rowsBefore := scalar[string](t, pool, `SELECT string_agg(application_id::text || ':' || coalesce(toolkit_ids::text, ''), ',' ORDER BY id) FROM public.schedules`)

	report, err := guidswitch.Check(context.Background(), pool, []byte(list), guidswitch.Rules{})
	require.NoError(t, err)
	require.True(t, report.OK(), "%+v", report.Problems)
	require.Equal(t, 2, report.Projects)
	counts := map[string]int64{}
	for _, o := range report.Orphans {
		counts[o.Column] = o.Count
	}
	require.EqualValues(t, 1, counts["shared public.schedules.application_id"], "the schedule of an agent that does not exist")
	require.EqualValues(t, 1, counts["shared public.schedules.toolkit_ids"])
	require.EqualValues(t, 1, counts["project chat_conversations.agent_id"])
	require.Len(t, report.Deferred, 1, "the keep-number column is left to the plug-in step")

	after, err := guidswitch.ReadSignature(context.Background(), pool)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`), "the check does not create its state tables")
	require.Equal(t, rowsBefore, scalar[string](t, pool, `SELECT string_agg(application_id::text || ':' || coalesce(toolkit_ids::text, ''), ',' ORDER BY id) FROM public.schedules`))
}

func TestRunRefusesToLeaveAColumnUnconverted(t *testing.T) {
	pool, _ := newDatabase(t, true)
	o := options()
	o.AllowDeferred = false
	o.After = nil // no plug-in step names the column
	err := guidswitch.Run(context.Background(), pool, []byte(list), o)
	require.ErrorIs(t, err, guidswitch.ErrDeferred)
	require.Contains(t, err.Error(), "public.evidence.project_id")
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`))
}

func TestCheckNamesWhatIsNotInTheDatabase(t *testing.T) {
	pool, _ := newDatabase(t, true)
	bad := strings.Replace(list, `"column":"agent_id","type":"bigint"`, `"column":"agent_id","type":"integer"`, 1)
	bad = strings.Replace(bad, `"column":"toolkit_ids"`, `"column":"toolkit_idz"`, 1)
	report, err := guidswitch.Check(context.Background(), pool, []byte(bad), guidswitch.Rules{})
	require.NoError(t, err)
	require.False(t, report.OK())
	require.Len(t, report.Problems, 2)
	err = guidswitch.Run(context.Background(), pool, []byte(bad), options())
	require.ErrorIs(t, err, guidswitch.ErrBlocked)
}

type objects struct{ app1p1, app2p1, app1p2, ver2p1, project1, project2 string }

func readObjects(t *testing.T, pool *pgxpool.Pool) objects {
	t.Helper()
	return objects{
		app1p1:   scalar[string](t, pool, `SELECT uuid::text FROM p_1.applications WHERE id = 1`),
		app2p1:   scalar[string](t, pool, `SELECT uuid::text FROM p_1.applications WHERE id = 2`),
		app1p2:   scalar[string](t, pool, `SELECT uuid::text FROM p_2.applications WHERE id = 1`),
		ver2p1:   scalar[string](t, pool, `SELECT uuid::text FROM p_1.application_versions WHERE id = 2`),
		project1: scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`),
		project2: scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 2`),
	}
}

// assertConverted checks the data of the seeded database after the switch.
func assertConverted(t *testing.T, pool *pgxpool.Pool, o objects) {
	t.Helper()
	p1, err := tenantschema.GUIDName(o.project1)
	require.NoError(t, err)
	p2, err := tenantschema.GUIDName(o.project2)
	require.NoError(t, err)
	q := func(schema, rest string) string {
		return strings.ReplaceAll(rest, "$S", pgx.Identifier{schema}.Sanitize())
	}

	// The schemas have their new names and the old ones are gone.
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('p_1') IS NOT NULL OR to_regnamespace('p_2') IS NOT NULL`))
	require.Equal(t, o.app1p1, scalar[string](t, pool, q(p1, `SELECT id::text FROM $S.applications WHERE name = 'a1'`)))
	require.Equal(t, o.app1p2, scalar[string](t, pool, q(p2, `SELECT id::text FROM $S.applications WHERE name = 'b1'`)))
	require.Equal(t, "uuid", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'centry.project'::regclass AND attname = 'id'`))
	require.False(t, scalar[bool](t, pool, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'centry.project'::regclass AND attname = 'uuid' AND NOT attisdropped)`))

	// References moved, and the same number of two projects went to two objects.
	require.Equal(t, o.project1, scalar[string](t, pool, q(p1, `SELECT project_id::text FROM $S.applications WHERE name = 'a1'`)))
	require.Equal(t, o.app1p1, scalar[string](t, pool, `SELECT application_id::text FROM public.schedules WHERE project_id = $1`, o.project1))
	require.Equal(t, o.app1p2, scalar[string](t, pool, `SELECT application_id::text FROM public.schedules WHERE project_id = $1`, o.project2))
	require.EqualValues(t, 2, scalar[int](t, pool, `SELECT count(*) FROM public.schedules`), "the schedule of the missing agent is removed")
	require.Equal(t, 2, scalar[int](t, pool, `SELECT cardinality(toolkit_ids) FROM public.schedules WHERE project_id = $1`, o.project1), "the missing toolkit leaves the array")
	require.Equal(t, 1, scalar[int](t, pool, q(p1, `SELECT count(*) FROM $S.application_versions WHERE application_id = $1`), o.app1p1))

	// A column that allows it becomes empty.
	require.Equal(t, 1, scalar[int](t, pool, q(p1, `SELECT count(*) FROM $S.chat_conversations WHERE agent_id IS NULL`)))
	require.Equal(t, o.app2p1, scalar[string](t, pool, q(p1, `SELECT agent_id::text FROM $S.chat_conversations WHERE agent_id IS NOT NULL`)))

	// JSON: the listed paths changed, the rest did not.
	require.JSONEq(t, fmt.Sprintf(`{"version_id": %q, "source_project_id": %q, "keep": 5}`, o.ver2p1, o.project2),
		scalar[string](t, pool, `SELECT meta::text FROM public.schedules WHERE project_id = $1`, o.project1))
	require.JSONEq(t, fmt.Sprintf(`[%q, %q]`, o.project1, o.project2), scalar[string](t, pool, `SELECT value::text FROM public.settings WHERE key = 'scope_project_ids'`))
	require.JSONEq(t, `[1, 2, 999]`, scalar[string](t, pool, `SELECT value::text FROM public.settings WHERE key = 'other'`))

	// Text: a number became a GUID, the number without a project removed its row.
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM public.notes`))
	require.Equal(t, o.project1, scalar[string](t, pool, `SELECT tenant_id FROM public.notes ORDER BY id LIMIT 1`))

	// A keep-number column was not touched.
	require.Equal(t, "bigint", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'public.evidence'::regclass AND attname = 'project_id'`))

	// Foreign keys, the trigger and the view are back, and the sequence is gone.
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND connamespace = $1::regnamespace`, pgx.Identifier{p1}.Sanitize()), "foreign keys of the first project")
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM pg_trigger WHERE tgname = 'versions_touch' AND tgrelid = ($1 || '.application_versions')::regclass`, pgx.Identifier{p1}.Sanitize()))
	require.Equal(t, 2, scalar[int](t, pool, q(p1, `SELECT count(*) FROM $S.version_pairs`)))
	require.False(t, scalar[bool](t, pool, `SELECT EXISTS (SELECT 1 FROM pg_class WHERE relkind = 'S' AND relname IN ('project_id_seq', 'applications_id_seq'))`))
	require.False(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.saved') IS NOT NULL`), "the helper tables are dropped at the end")
}

func TestSwitchConvertsEverythingAndIsEqualToAFreshInstall(t *testing.T) {
	pool, _ := newDatabase(t, true)
	fresh, _ := newDatabase(t, false)
	o := readObjects(t, pool)
	ctx := context.Background()

	// The first run stops before the rename: two definitions compute with
	// digits and no replacement was given. It says which.
	noReplacements := options()
	noReplacements.Replacements = nil
	err := guidswitch.Run(ctx, pool, []byte(list), noReplacements)
	require.ErrorIs(t, err, guidswitch.ErrNotRestored)
	require.Contains(t, err.Error(), "application_versions_open_idx")
	require.True(t, scalar[bool](t, pool, `SELECT to_regnamespace('p_1') IS NOT NULL`), "nothing was renamed")

	// The second run continues with the replacements.
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(list), options()))
	assertConverted(t, pool, o)

	have, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	want, err := guidswitch.ReadSignature(ctx, fresh)
	require.NoError(t, err)
	differences, err := guidswitch.Compare(have, want, []byte(list))
	require.NoError(t, err)
	require.Empty(t, differences, "the converted catalog is a fresh install after the changes that the list allows")

	// A third run has nothing to do.
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(list), options()))

	// The comparison sees a stray column.
	exec(t, pool, `ALTER TABLE public.notes ADD COLUMN stray text`)
	have, err = guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	differences, err = guidswitch.Compare(have, want, []byte(list))
	require.NoError(t, err)
	require.Equal(t, []string{`column public.notes.stray: only in the converted database`}, differences)
}

func TestSwitchRefusesAnotherListWhenItWasStarted(t *testing.T) {
	pool, _ := newDatabase(t, true)
	noReplacements := options()
	noReplacements.Replacements = nil
	require.ErrorIs(t, guidswitch.Run(context.Background(), pool, []byte(list), noReplacements), guidswitch.ErrNotRestored)
	changed := strings.Replace(list, `"column":"agent_id","type":"bigint","object":"agent","decision":"moves"`, `"column":"agent_id","type":"bigint","object":"agent","decision":"stays"`, 1)
	require.ErrorIs(t, guidswitch.Run(context.Background(), pool, []byte(changed), options()), guidswitch.ErrListChanged)
}

func TestSwitchStopsAtANumberLeftAtAKnownColumn(t *testing.T) {
	pool, _ := newDatabase(t, true)
	// public.strict says on_deleted "none": its agent number 5 names no object.
	exec(t, pool, `INSERT INTO public.strict (project_id, application_id) VALUES (1, 5)`)
	err := guidswitch.Run(context.Background(), pool, []byte(list), options())
	require.ErrorIs(t, err, guidswitch.ErrNumberLeft)
	require.Contains(t, err.Error(), "public.strict")
	// The unit rolled back: the column is still a number, and the rows are there.
	require.Equal(t, "bigint", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'public.strict'::regclass AND attname = 'application_id'`))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM public.strict`))
	require.True(t, scalar[bool](t, pool, `SELECT to_regnamespace('p_1') IS NOT NULL`))
}

// A rule of the list that cannot settle a number without an object is found by
// the check, before the window. A rule that removes the row or empties the value
// is not a problem: the run applies it and counts it.
func TestTheCheckFindsANumberWithoutAnObjectThatNoRuleSettles(t *testing.T) {
	pool, _ := newDatabase(t, true)
	ctx := context.Background()
	report, err := guidswitch.Check(ctx, pool, []byte(list), guidswitch.DefaultRules())
	require.NoError(t, err)
	require.NotEmpty(t, report.Orphans, "the seed has numbers without an object that the rules settle")
	require.Empty(t, report.Problems, "a settled orphan is not a problem: %v", report.Problems)
	exec(t, pool, `INSERT INTO public.strict (project_id, application_id) VALUES (1, 5)`)
	report, err = guidswitch.Check(ctx, pool, []byte(list), guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Len(t, report.Problems, 1)
	require.Equal(t, "shared public.strict.application_id", report.Problems[0].Column)
	require.Contains(t, report.Problems[0].Problem, "a person must decide")
}

func TestSwitchStopsAtANumberLeftInJSON(t *testing.T) {
	pool, _ := newDatabase(t, true)
	withNone := strings.Replace(list, `"path":"$.version_id","type":"jsonb","object":"agent_version","decision":"moves","on_deleted":"set-empty"`,
		`"path":"$.version_id","type":"jsonb","object":"agent_version","decision":"moves","on_deleted":"none"`, 1)
	exec(t, pool, `INSERT INTO public.schedules (project_id, application_id, meta) VALUES (1, 1, '{"version_id": 4242}')`)
	err := guidswitch.Run(context.Background(), pool, []byte(withNone), options())
	require.ErrorIs(t, err, guidswitch.ErrNumberLeft)
	require.Contains(t, err.Error(), "meta $.version_id")
	require.JSONEq(t, `{"version_id": 4242}`, scalar[string](t, pool, `SELECT meta::text FROM public.schedules WHERE id = 4`))
}

func TestTheSecondReadingOfAPathSeesWhatIsLeft(t *testing.T) {
	pool, _ := newDatabase(t, false)
	for _, tc := range []struct {
		path, doc string
		left      bool
	}{
		{"$.project_id", `{"project_id": 7}`, true},
		{"$.project_id", `{"project_id": "7"}`, true},
		{"$.project_id", `{"project_id": "00000000-0000-4000-8000-000000000001"}`, false},
		{"$.project_id", `{"project_id": null, "other": 7}`, false},
		{"$..toolkit_id", `{"a": [{"b": {"toolkit_id": 3}}]}`, true},
		{"$[*].id", `[{"id": "00000000-0000-4000-8000-000000000001"}, {"id": 4}]`, true},
		{"$.ids", `{"ids": ["00000000-0000-4000-8000-000000000001", 5]}`, true},
		{"$.ids", `{"ids": ["00000000-0000-4000-8000-000000000001"]}`, false},
		{"$.m.*.s.*.by", `{"m": {"a": {"s": {"-1": {"by": 3}}}, "b": null}}`, true},
		{"$.m.*.s.*.by", `{"m": {"a": {"s": {"7": {"by": null}}}, "b": 4}}`, false},
		{"$.m.*.s.~", `{"m": {"a": {"s": {"-1": {}, "7": {}}}}}`, true},
		{"$.m.*.s.~", `{"m": {"a": {"s": {"-1": {}, "00000000-0000-4000-8000-000000000001": {}}}, "b": {"s": 5}}}`, false},
	} {
		path, err := guidswitch.ParsePath(tc.path)
		require.NoError(t, err)
		require.Equal(t, tc.left, scalar[bool](t, pool, `SELECT jsonb_path_exists($1::jsonb, $2::jsonpath)`, tc.doc, path.SQL()), "%s on %s", tc.path, tc.doc)
	}
}

func TestOnlyOneSwitchRunsAtATime(t *testing.T) {
	pool, _ := newDatabase(t, true)
	ctx := context.Background()
	holder, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer holder.Release()
	var got bool
	require.NoError(t, holder.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, guidswitch.AdvisoryKey).Scan(&got))
	require.True(t, got)
	o := options()
	o.LockWait = 300 * time.Millisecond
	require.ErrorIs(t, guidswitch.Run(ctx, pool, []byte(list), o), guidswitch.ErrBusy)
}

/* ── killed in the middle ──────────────────────────────────────────────── */

const (
	childEnv  = "GUIDSWITCH_CHILD_DATABASE_URL"
	killAtEnv = "GUIDSWITCH_CHILD_KILL_AT" // "step unit"
)

// preflight behaves like the GUID check of the command: it passes only on a
// database that no unit has converted yet (the id of a project is a number).
func preflight(ctx context.Context, pool *pgxpool.Pool) error {
	var typ string
	if err := pool.QueryRow(ctx, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'centry.project'::regclass AND attname = 'id'`).Scan(&typ); err != nil {
		return err
	}
	if typ != "bigint" {
		return fmt.Errorf("not ready: the id of a project is %s", typ)
	}
	return nil
}

// TestSwitchChild is the command that the next test kills. It runs only when
// the next test starts it, and it stops inside the unit that the next test names,
// after that unit did its work and before it commits.
func TestSwitchChild(t *testing.T) {
	dsn := testpg.DSN(os.Getenv(childEnv))
	if dsn == "" {
		t.Skip("started by TestSwitchIsKilledInTheMiddleAndContinues")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	require.NoError(t, err)
	o := options()
	o.Parallel = 1
	o.Preflight = preflight
	killAt := os.Getenv(killAtEnv)
	o.BeforeCommit = func(step, unit string) {
		if step+" "+unit == killAt {
			fmt.Println("STALLED")
			_ = os.Stdout.Sync()
			time.Sleep(time.Hour)
		}
	}
	t.Fatal(guidswitch.Run(context.Background(), pool, []byte(list), o))
}

func TestSwitchIsKilledInTheMiddleAndContinues(t *testing.T) {
	// Each point is a different state to continue from: a half converted
	// database, a half restored one, a half renamed one, and one that only has
	// the helper tables left.
	for _, killAt := range []string{"convert project:2", "restore project:2", "rename project:2", "cleanup helpers"} {
		t.Run(killAt, func(t *testing.T) { killAndContinue(t, killAt) })
	}
}

func killAndContinue(t *testing.T, killAt string) {
	pool, name := newDatabase(t, true)
	o := readObjects(t, pool)
	parsed, err := url.Parse(adminURL(t))
	require.NoError(t, err, "the child needs a URL, not key=value pairs")
	parsed.Path = "/" + name
	childURL := parsed.String()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	child := osexec.CommandContext(ctx, os.Args[0], "-test.run=^TestSwitchChild$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"="+childURL, killAtEnv+"="+killAt)
	stdout, err := child.StdoutPipe()
	require.NoError(t, err)
	var childErr lockedBuffer
	child.Stderr = &childErr
	require.NoError(t, child.Start())
	stalled := false
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		if scanner.Text() == "STALLED" {
			stalled = true
			break
		}
	}
	require.True(t, stalled, "the command did not reach %s: %s", killAt, childErr.String())
	require.NoError(t, child.Process.Kill())
	_ = child.Wait()

	// What was committed before the kill is there, and what was open is not.
	done := map[string]bool{}
	progress, err := guidswitch.ReadProgress(ctx, pool)
	require.NoError(t, err)
	for _, p := range progress {
		done[p.Step+" "+p.Unit] = true
	}
	require.True(t, done["map shared"] && done["drop shared:centry.project"] && done["convert project:1"], "%v", done)
	require.False(t, done[killAt], "the unit that was open at the kill is not recorded")
	if strings.HasPrefix(killAt, "convert") {
		require.Equal(t, "uuid", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'p_1.applications'::regclass AND attname = 'id'`))
		require.Equal(t, "bigint", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'p_2.applications'::regclass AND attname = 'id'`))
	}
	if strings.HasPrefix(killAt, "rename") {
		require.True(t, done["rename project:1"], "the first project was renamed before the kill")
		require.True(t, scalar[bool](t, pool, `SELECT to_regnamespace('p_2') IS NOT NULL`), "the second project still has its old name")
	}
	// After the rename, the second project has its new name already.
	p2Now := "p_2"
	if !scalar[bool](t, pool, `SELECT to_regnamespace('p_2') IS NOT NULL`) {
		renamed, err := tenantschema.GUIDName(o.project2)
		require.NoError(t, err)
		p2Now = renamed
	}
	rowsBefore := scalar[int](t, pool, fmt.Sprintf(`SELECT count(*) FROM %s.application_versions`, pgx.Identifier{p2Now}.Sanitize()))

	// The same command continues, with the preflight of the command: it does
	// not ask again, because the database is partly converted. A unit that was
	// finished before the kill must not start again.
	var mu sync.Mutex
	started := map[string]bool{}
	resume := options()
	resume.Preflight = preflight
	resume.BeforeCommit = func(step, unit string) {
		mu.Lock()
		defer mu.Unlock()
		started[step+" "+unit] = true
	}
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(list), resume))
	assertConverted(t, pool, o)
	for key := range done {
		require.False(t, started[key], "%s ran again after it was finished", key)
	}
	require.True(t, started[killAt], "the open unit ran again: %v", started)
	p2, err := tenantschema.GUIDName(o.project2)
	require.NoError(t, err)
	require.Equal(t, rowsBefore, scalar[int](t, pool, fmt.Sprintf(`SELECT count(*) FROM %s.application_versions`, pgx.Identifier{p2}.Sanitize())))

	// A second start of a finished run does not ask the preflight either.
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(list), resume))
}

// A key that names no object is set empty in a NOT NULL column: the key keeps
// its prefix and holds the empty GUID (a person or object that is gone).
func TestAKeyWithoutAnObjectInANotNullColumnIsNamed(t *testing.T) {
	pool, _ := newEmptyDatabase(t)
	exec(t, pool, `CREATE SCHEMA centry;
CREATE TABLE centry.project (id bigserial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE public.keyed (id serial PRIMARY KEY, k text NOT NULL);
INSERT INTO centry.project DEFAULT VALUES;
INSERT INTO public.keyed (k) VALUES ('gone:9');`)
	small := `[
 {"scope":"shared","table":"centry.project","column":"id","type":"bigint","object":"project","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.keyed","column":"k","type":"text","object":"project","decision":"moves","on_deleted":"set-empty"}]`
	o := options()
	o.After = nil
	o.Rules = guidswitch.Rules{Text: map[string]guidswitch.TextRewriter{
		"shared public.keyed.k": func(string, guidswitch.Resolver) (string, error) { return "", guidswitch.ErrNoObject },
	}}
	err := guidswitch.Run(context.Background(), pool, []byte(small), o)
	require.NoError(t, err)
	require.Equal(t, "gone:"+guidswitch.NilGUID, scalar[string](t, pool, `SELECT k FROM public.keyed`))
}
