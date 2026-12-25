package guidswitch_test

// The definition digests of bindings and releases: computed again only where
// the old digest was valid. The shapes are the real ones (the tables, the
// guard trigger of the releases, the service accounts); the definition of a
// version is a stored body that both readers read, once under the numbers and
// once under the GUIDs.

import (
	"bufio"
	"context"
	"fmt"
	"net/url"
	"os"
	osexec "os/exec"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

const digestList = `[
 {"scope":"shared","table":"centry.project","column":"id","type":"bigint","object":"project","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"applications","column":"id","type":"bigint","object":"agent","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"application_versions","column":"id","type":"bigint","object":"agent_version","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"application_versions","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"},
 {"scope":"project","table":"elitea_tools","column":"id","type":"bigint","object":"toolkit","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.definitions","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.definitions","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.definitions","column":"version_id","type":"bigint","object":"agent_version","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"elitea_identity.agent_identity_bindings","column":"tenant_project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"elitea_identity.agent_identity_bindings","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"elitea_identity.agent_identity_bindings","column":"application_version_id","type":"bigint","object":"agent_version","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"tenant_project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"application_version_id","type":"bigint","object":"agent_version","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"definition","path":"$..application_id","type":"jsonb","object":"agent","decision":"moves","on_deleted":"keep-number"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"definition","path":"$..configuration_project_id","type":"jsonb","object":"project","decision":"moves","on_deleted":"keep-number"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"definition","path":"$..model_project_id","type":"jsonb","object":"project","decision":"moves","on_deleted":"keep-number"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"definition","path":"$..project_id","type":"jsonb","object":"project","decision":"moves","on_deleted":"keep-number"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"definition","path":"$..toolkit_id","type":"jsonb","object":"toolkit","decision":"moves","on_deleted":"keep-number"},
 {"scope":"shared","table":"elitea_lifecycle.application_releases","column":"toolkit_pins","path":"$[*].toolkit_id","type":"jsonb","object":"toolkit","decision":"moves","on_deleted":"remove-element"}
]`

// digestDDL has the shape of the real tables, and the guard of the releases.
const digestDDL = `
CREATE SCHEMA centry; CREATE SCHEMA elitea_identity; CREATE SCHEMA elitea_lifecycle;
CREATE TABLE centry.project (id bigserial PRIMARY KEY, name text, create_success boolean NOT NULL DEFAULT true, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE public.auth_core__user (id serial PRIMARY KEY, email text UNIQUE, name text, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE public.definitions (project_id bigint NOT NULL, application_id bigint NOT NULL, version_id bigint NOT NULL, body bytea NOT NULL, PRIMARY KEY (project_id, application_id, version_id));
CREATE TABLE elitea_identity.agent_identity_bindings (
    id uuid PRIMARY KEY, tenant_project_id bigint NOT NULL CHECK (tenant_project_id > 0), application_id bigint NOT NULL CHECK (application_id > 0),
    application_version_id bigint NOT NULL CHECK (application_version_id > 0), definition_digest bytea NOT NULL CHECK (octet_length(definition_digest) = 32));
CREATE TABLE elitea_lifecycle.application_releases (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE, seq bigserial UNIQUE, tenant_project_id bigint NOT NULL CHECK (tenant_project_id > 0), application_id bigint NOT NULL CHECK (application_id > 0),
    application_version_id bigint NOT NULL CHECK (application_version_id > 0), definition_digest bytea NOT NULL CHECK (octet_length(definition_digest) = 32),
    definition jsonb NOT NULL, toolkit_pins jsonb NOT NULL DEFAULT '[]'::jsonb, state text NOT NULL DEFAULT 'published', withdrawn_at timestamptz,
    CONSTRAINT application_releases_digest_key UNIQUE (tenant_project_id, definition_digest));
CREATE FUNCTION elitea_lifecycle.application_releases_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.definition_digest IS DISTINCT FROM OLD.definition_digest OR NEW.definition IS DISTINCT FROM OLD.definition OR NEW.toolkit_pins IS DISTINCT FROM OLD.toolkit_pins THEN
        RAISE EXCEPTION 'an application release is immutable' USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER application_releases_immutable BEFORE UPDATE ON elitea_lifecycle.application_releases FOR EACH ROW EXECUTE FUNCTION elitea_lifecycle.application_releases_immutable();
`

func digestTenantDDL(n int) string {
	return fmt.Sprintf(`CREATE SCHEMA p_%[1]d;
CREATE TABLE p_%[1]d.applications (id bigserial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE p_%[1]d.application_versions (id bigserial PRIMARY KEY, application_id bigint NOT NULL REFERENCES p_%[1]d.applications (id), uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE p_%[1]d.elitea_tools (id bigserial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);`, n)
}

// body is the stored definition of a version in the test.
func body(project, app, version int64) []byte {
	return []byte(fmt.Sprintf(`{"id":%d,"application_id":%d,"name":"p%d-a%d-v%d","instructions":"do the work"}`, version, app, project, app, version))
}

// digestReaders are the two readers over public.definitions. The reader of the
// old numbers is the one of the audit; the other reads under the GUIDs.
func digestReadersFor(pool *pgxpool.Pool) guidswitch.DigestReaders {
	return guidswitch.DigestReaders{
		Old: func(ctx context.Context, project, app, version int64) ([]byte, bool, error) {
			var raw []byte
			err := pool.QueryRow(ctx, `SELECT body FROM public.definitions WHERE project_id = $1 AND application_id = $2 AND version_id = $3`, project, app, version).Scan(&raw)
			if err == pgx.ErrNoRows {
				return nil, false, nil
			}
			return raw, err == nil, err
		},
		New: func(ctx context.Context, tx pgx.Tx, project, app, version uuid.UUID) ([]byte, bool, error) {
			var raw []byte
			// A text of its own: a statement prepared for the numbers is not reused.
			err := tx.QueryRow(ctx, `SELECT body /* converted */ FROM public.definitions WHERE project_id = $1 AND application_id = $2 AND version_id = $3`, project, app, version).Scan(&raw)
			if err == pgx.ErrNoRows {
				return nil, false, nil
			}
			return raw, err == nil, err
		},
	}
}

func digestDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := newEmptyDatabase(t)
	exec(t, pool, digestDDL+digestTenantDDL(1)+digestTenantDDL(2))
	exec(t, pool, `
INSERT INTO centry.project (name) VALUES ('one'), ('two');
INSERT INTO p_1.applications DEFAULT VALUES; INSERT INTO p_1.applications DEFAULT VALUES; INSERT INTO p_2.applications DEFAULT VALUES;
INSERT INTO p_1.application_versions (application_id) VALUES (1), (2); INSERT INTO p_2.application_versions (application_id) VALUES (1);
INSERT INTO p_1.elitea_tools DEFAULT VALUES;
INSERT INTO public.auth_core__user (email) VALUES ('system_user_1@centry.user'), ('system_user_2@centry.user'), ('system_user_77@centry.user'), ('person@example.test');`)
	// The same numbers in two projects: project 1 version 1, and project 2 version 1.
	for _, d := range [][3]int64{{1, 1, 1}, {1, 2, 2}, {2, 1, 1}} {
		exec(t, pool, `INSERT INTO public.definitions VALUES ($1, $2, $3, $4)`, d[0], d[1], d[2], body(d[0], d[1], d[2]))
	}
	return pool
}

func oldDigest(t *testing.T, project, app, version int64) []byte {
	t.Helper()
	digest, err := agentidentity.LegacyVersionDefinitionDigest(project, app, version, body(project, app, version))
	require.NoError(t, err)
	return digest[:]
}

var wrongDigest = []byte("01234567890123456789012345678901")

func seedDigests(t *testing.T, pool *pgxpool.Pool) (binding1, binding2, binding3 string) {
	t.Helper()
	binding1, binding2, binding3 = uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, b := range []struct {
		id                string
		project, app, ver int64
		digest            []byte
	}{
		{binding1, 1, 1, 1, oldDigest(t, 1, 1, 1)},
		{binding2, 1, 2, 2, wrongDigest}, // did not match before
		{binding3, 2, 1, 1, oldDigest(t, 2, 1, 1)},
	} {
		exec(t, pool, `INSERT INTO elitea_identity.agent_identity_bindings VALUES ($1, $2, $3, $4, $5)`, b.id, b.project, b.app, b.ver, b.digest)
	}
	exec(t, pool, `INSERT INTO elitea_lifecycle.application_releases (tenant_project_id, application_id, application_version_id, definition_digest, definition, toolkit_pins) VALUES
 (1, 1, 1, $1, '{"application_id": 1, "project_id": 1, "settings": {"toolkit_id": 1, "other": {"toolkit_id": 99}}, "model_project_id": 2}', '[{"toolkit_id": 1}, {"toolkit_id": 98}]'),
 (1, 2, 2, $2, '{"application_id": 2}', '[]')`, oldDigest(t, 1, 1, 1), wrongDigest)
	return
}

func digestOptions(readers guidswitch.DigestReaders) guidswitch.Options {
	before, after := guidswitch.DigestSteps(readers)
	return guidswitch.Options{Confirm: true, Parallel: 2, LockWait: 20 * time.Second, NoMappingFile: true,
		Before: []guidswitch.Step{before}, After: []guidswitch.Step{after, guidswitch.ServiceAccountsStep{}}}
}

func TestADigestThatWasValidIsComputedAgainAndOneThatWasNotStaysAsItWas(t *testing.T) {
	pool := digestDatabase(t)
	binding1, binding2, binding3 := seedDigests(t, pool)
	ctx := context.Background()
	project1, project2 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`), scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 2`)
	guidOf := func(sql string) uuid.UUID { return uuid.MustParse(scalar[string](t, pool, sql)) }
	app1p1, ver1p1 := guidOf(`SELECT uuid::text FROM p_1.applications WHERE id = 1`), guidOf(`SELECT uuid::text FROM p_1.application_versions WHERE id = 1`)
	app1p2, ver1p2 := guidOf(`SELECT uuid::text FROM p_2.applications WHERE id = 1`), guidOf(`SELECT uuid::text FROM p_2.application_versions WHERE id = 1`)
	tool1 := scalar[string](t, pool, `SELECT uuid::text FROM p_1.elitea_tools WHERE id = 1`)

	readers := digestReadersFor(pool)
	require.ErrorIs(t, guidswitch.CheckDigests(ctx, pool, guidswitch.DigestReaders{Old: readers.Old}), guidswitch.ErrDigestsNotSettled,
		"without a reader of the converted database a valid digest is refused before the first change")
	require.NoError(t, guidswitch.CheckDigests(ctx, pool, readers))

	require.NoError(t, guidswitch.Run(ctx, pool, []byte(digestList), digestOptions(readers)))

	digestOf := func(sql string, args ...any) []byte { return scalar[[]byte](t, pool, sql, args...) }
	want1, err := agentidentity.VersionDefinitionDigestGUID(uuid.MustParse(project1), app1p1, ver1p1, body(1, 1, 1))
	require.NoError(t, err)
	want3, err := agentidentity.VersionDefinitionDigestGUID(uuid.MustParse(project2), app1p2, ver1p2, body(2, 1, 1))
	require.NoError(t, err)
	got1 := digestOf(`SELECT definition_digest FROM elitea_identity.agent_identity_bindings WHERE id = $1`, binding1)
	got3 := digestOf(`SELECT definition_digest FROM elitea_identity.agent_identity_bindings WHERE id = $1`, binding3)
	require.Equal(t, want1[:], got1, "a valid binding matches its agent version in the new form")
	require.Equal(t, want3[:], got3)
	require.NotEqual(t, got1, got3, "the same numbers in two projects are two digests")
	require.NotEqual(t, oldDigest(t, 1, 1, 1), got1)
	require.Equal(t, wrongDigest, digestOf(`SELECT definition_digest FROM elitea_identity.agent_identity_bindings WHERE id = $1`, binding2), "a binding that did not match still does not")

	// The releases the same way, and the frozen definition names GUIDs.
	releases := func() [][]byte {
		rows, err := pool.Query(ctx, `SELECT definition_digest FROM elitea_lifecycle.application_releases ORDER BY seq`)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		require.NoError(t, err)
		return out
	}()
	require.Equal(t, want1[:], releases[0])
	require.Equal(t, wrongDigest, releases[1])
	require.JSONEq(t, fmt.Sprintf(`{"application_id": %q, "project_id": %q, "settings": {"toolkit_id": %q, "other": {"toolkit_id": 99}}, "model_project_id": %q}`, app1p1, project1, tool1, project2),
		scalar[string](t, pool, `SELECT definition::text FROM elitea_lifecycle.application_releases ORDER BY seq LIMIT 1`), "ids become GUIDs; a number with no object stays")
	require.JSONEq(t, fmt.Sprintf(`[{"toolkit_id": %q}, {}]`, tool1), scalar[string](t, pool, `SELECT toolkit_pins::text FROM elitea_lifecycle.application_releases ORDER BY seq LIMIT 1`), "the core converts the pins of a guarded row too: the id of a toolkit that is gone leaves its pin")

	// The guard is back and the audit is gone.
	require.Equal(t, "O", scalar[string](t, pool, `SELECT tgenabled::text FROM pg_trigger WHERE tgname = 'application_releases_immutable'`))
	_, err = pool.Exec(ctx, `UPDATE elitea_lifecycle.application_releases SET toolkit_pins = '[]' WHERE seq = 1`)
	require.Error(t, err, "a release is immutable again")
	require.False(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.digest_audit') IS NOT NULL`))

	// The service accounts name the project by its GUID. An account of a project that
	// is gone, and a person, are left.
	require.ElementsMatch(t, []string{"system_user_" + project1 + "@centry.user", "system_user_" + project2 + "@centry.user", "system_user_77@centry.user", "person@example.test"},
		column(t, pool, `SELECT email FROM public.auth_core__user`))
	require.Equal(t, 2, scalar[int](t, pool, `SELECT count(*) FROM public.auth_core__user WHERE id IN (1, 2) AND email LIKE 'system_user_%-%@centry.user'`), "the accounts keep their ids")
}

func TestARunThatCannotReadAValidVersionAgainStopsAndNamesTheRow(t *testing.T) {
	pool := digestDatabase(t)
	binding1, _, _ := seedDigests(t, pool)
	ctx := context.Background()
	readers := digestReadersFor(pool)
	lost := readers
	lost.New = func(context.Context, pgx.Tx, uuid.UUID, uuid.UUID, uuid.UUID) ([]byte, bool, error) {
		return nil, false, nil
	}
	err := guidswitch.Run(ctx, pool, []byte(digestList), digestOptions(lost))
	require.ErrorIs(t, err, guidswitch.ErrDigestLost)
	require.Contains(t, err.Error(), "the version is not found under its GUIDs")

	// Nothing of the table was changed, and the run goes on once the reader works.
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_identity.agent_identity_bindings WHERE definition_digest = $1`, wrongDigest))
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(digestList), digestOptions(readers)))
	require.Equal(t, 0, scalar[int](t, pool, `SELECT count(*) FROM elitea_identity.agent_identity_bindings WHERE definition_digest = $1 AND id::text = $2`, wrongDigest, binding1))
}

func TestWithoutAReaderOfTheConvertedDatabaseAValidDigestStopsTheRun(t *testing.T) {
	pool := digestDatabase(t)
	seedDigests(t, pool)
	readers := digestReadersFor(pool)
	readers.New = nil
	err := guidswitch.Run(context.Background(), pool, []byte(digestList), digestOptions(readers))
	require.ErrorIs(t, err, guidswitch.ErrDigestsNotSettled)
}

func TestADatabaseWithNoValidDigestPassesWithoutAReader(t *testing.T) {
	pool := digestDatabase(t)
	exec(t, pool, `INSERT INTO elitea_identity.agent_identity_bindings VALUES (gen_random_uuid(), 1, 2, 2, $1)`, wrongDigest)
	readers := digestReadersFor(pool)
	readers.New = nil
	require.NoError(t, guidswitch.CheckDigests(context.Background(), pool, readers))
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(digestList), digestOptions(readers)))
}

/* ── killed in the middle ──────────────────────────────────────────────── */

const digestKillEnv = "GUIDSWITCH_DIGEST_CHILD_KILL_AT"

// TestDigestChild is the command that the next test kills, inside a unit, after
// its work and before its commit.
func TestDigestChild(t *testing.T) {
	dsn, killAt := testpg.DSN(os.Getenv(childEnv)), os.Getenv(digestKillEnv)
	if dsn == "" || killAt == "" {
		t.Skip("started by TestTheDigestStepsAreKilledInTheMiddleAndContinue")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	require.NoError(t, err)
	o := digestOptions(digestReadersFor(pool))
	o.Parallel = 1
	o.BeforeCommit = func(step, unit string) {
		if step+" "+unit == killAt {
			fmt.Println("STALLED")
			_ = os.Stdout.Sync()
			time.Sleep(time.Hour)
		}
	}
	t.Fatal(guidswitch.Run(context.Background(), pool, []byte(digestList), o))
}

func TestTheDigestStepsAreKilledInTheMiddleAndContinue(t *testing.T) {
	for _, killAt := range []string{"digests-audit audit", "digests releases", "digests finish", "service-accounts rename"} {
		t.Run(killAt, func(t *testing.T) { killDigestsAt(t, killAt) })
	}
}

func killDigestsAt(t *testing.T, killAt string) {
	pool := digestDatabase(t)
	binding1, binding2, _ := seedDigests(t, pool)
	name := scalar[string](t, pool, `SELECT current_database()`)
	parsed, err := url.Parse(adminURL(t))
	require.NoError(t, err)
	parsed.Path = "/" + name
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	child := osexec.CommandContext(ctx, os.Args[0], "-test.run=^TestDigestChild$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"="+parsed.String(), digestKillEnv+"="+killAt)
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

	done := map[string]bool{}
	progress, err := guidswitch.ReadProgress(ctx, pool)
	require.NoError(t, err)
	for _, p := range progress {
		done[p.Step+" "+p.Unit] = true
	}
	require.False(t, done[killAt], "the unit that was open at the kill is not recorded")
	if killAt == "digests releases" {
		// The unit rolled back: the digest of the release is still the old one.
		require.Equal(t, oldDigest(t, 1, 1, 1), scalar[[]byte](t, pool, `SELECT definition_digest FROM elitea_lifecycle.application_releases ORDER BY seq LIMIT 1`))
		require.Equal(t, "D", scalar[string](t, pool, `SELECT tgenabled::text FROM pg_trigger WHERE tgname = 'application_releases_immutable'`), "the guard is lifted until the last unit")
	}

	require.NoError(t, guidswitch.Run(ctx, pool, []byte(digestList), digestOptions(digestReadersFor(pool))))
	require.Equal(t, "O", scalar[string](t, pool, `SELECT tgenabled::text FROM pg_trigger WHERE tgname = 'application_releases_immutable'`))
	require.NotEqual(t, oldDigest(t, 1, 1, 1), scalar[[]byte](t, pool, `SELECT definition_digest FROM elitea_identity.agent_identity_bindings WHERE id = $1`, binding1))
	require.Equal(t, wrongDigest, scalar[[]byte](t, pool, `SELECT definition_digest FROM elitea_identity.agent_identity_bindings WHERE id = $1`, binding2))
	require.Equal(t, 0, scalar[int](t, pool, `SELECT count(*) FROM public.auth_core__user WHERE email IN ('system_user_1@centry.user', 'system_user_2@centry.user')`))
	require.NotEqual(t, oldDigest(t, 1, 1, 1), scalar[[]byte](t, pool, `SELECT definition_digest FROM elitea_lifecycle.application_releases ORDER BY seq LIMIT 1`))
}
