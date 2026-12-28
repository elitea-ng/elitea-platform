package upgrade_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

// pgWorld is a PostgreSQL server with a platform-shaped set of databases and the
// roles of a managed service: an owner role, an app role, and an admin role
// that may create databases and end the sessions of the app role but is not a
// superuser. The test server is a real PostgreSQL, so CREATE DATABASE ...
// TEMPLATE, ALLOW_CONNECTIONS and the renames are the server's own.
type pgWorld struct {
	t     *testing.T
	super string // DSN of the superuser, on the postgres database
	id    string

	owner, app, admin string

	main, agent, control string
	session              upgrade.Session
}

// pgWorldPassword is the password of every role the world creates.
const pgWorldPassword = "world-pass"

func newPGWorld(t *testing.T) *pgWorld {
	t.Helper()
	dsn := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the database copy tests")
	}
	id := fmt.Sprintf("u%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
	w := &pgWorld{t: t, super: dsn, id: id,
		owner: "own_" + id, app: "app_" + id, admin: "adm_" + id,
		main: "main_" + id, agent: "agent_" + id, control: "ctl_" + id}
	ctx := context.Background()
	conn := w.connect(ctx, "postgres")
	defer func() { _ = conn.Close(ctx) }()
	for _, sql := range []string{
		fmt.Sprintf("CREATE ROLE %s NOLOGIN", w.owner),
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", w.app, pgWorldPassword),
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' CREATEDB IN ROLE %s, pg_signal_backend", w.admin, pgWorldPassword, w.owner),
		fmt.Sprintf("CREATE DATABASE %s", w.control),
		fmt.Sprintf("CREATE DATABASE %s OWNER %s", w.main, w.owner),
		fmt.Sprintf("CREATE DATABASE %s OWNER %s", w.agent, w.owner),
		// The ACL that the copy must carry: the app role connects and nobody else.
		fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", w.main),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", w.main, w.app),
		fmt.Sprintf("GRANT CONNECT, TEMPORARY ON DATABASE %s TO %s WITH GRANT OPTION", w.agent, w.app),
		fmt.Sprintf("ALTER DATABASE %s SET search_path TO app, public", w.main),
		fmt.Sprintf("ALTER DATABASE %s SET statement_timeout TO '7s'", w.main),
		fmt.Sprintf("ALTER DATABASE %s WITH CONNECTION LIMIT 40", w.agent),
		fmt.Sprintf("COMMENT ON DATABASE %s IS 'the platform''s database'", w.main),
	} {
		_, err := conn.Exec(ctx, sql)
		require.NoError(t, err, sql)
	}
	w.seed(w.main, 3)
	w.seed(w.agent, 2)
	t.Cleanup(w.drop)
	return w
}

func (w *pgWorld) dsnAs(role, database string) string {
	u, err := url.Parse(w.super)
	require.NoError(w.t, err)
	if role != "" {
		// Every role of the world has one password, so that a server that asks
		// for passwords (CI's) accepts it. The superuser keeps the password of the URL.
		u.User = url.UserPassword(role, pgWorldPassword)
	}
	u.Path = "/" + database
	return u.String()
}

func (w *pgWorld) connect(ctx context.Context, database string) *pgx.Conn {
	w.t.Helper()
	conn, err := pgx.Connect(ctx, w.dsnAs("", database))
	require.NoError(w.t, err)
	return conn
}

func (w *pgWorld) exec(database, sql string, args ...any) {
	w.t.Helper()
	ctx := context.Background()
	conn := w.connect(ctx, database)
	defer func() { _ = conn.Close(ctx) }()
	_, err := conn.Exec(ctx, sql, args...)
	require.NoError(w.t, err, sql)
}

func (w *pgWorld) seed(database string, rows int) {
	w.t.Helper()
	w.exec(database, "CREATE TABLE items (id integer PRIMARY KEY, name text NOT NULL)")
	for i := 1; i <= rows; i++ {
		w.exec(database, "INSERT INTO items VALUES ($1, $2)", i, fmt.Sprintf("item %d of %s", i, database))
	}
}

// signature is what a database holds: its rows, hashed.
func (w *pgWorld) signature(database string) string {
	w.t.Helper()
	ctx := context.Background()
	conn := w.connect(ctx, database)
	defer func() { _ = conn.Close(ctx) }()
	var sig string
	require.NoError(w.t, conn.QueryRow(ctx,
		`SELECT count(*)::text || ':' || coalesce(md5(string_agg(id::text || name, ',' ORDER BY id)), '') FROM items`).Scan(&sig))
	return sig
}

func (w *pgWorld) drop() {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, w.dsnAs("", "postgres"))
	if err != nil {
		return
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE $1`, "%"+w.id+"%")
	if err == nil {
		var names []string
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			names = append(names, n)
		}
		rows.Close()
		for _, n := range names {
			_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{n}.Sanitize()+" WITH (FORCE)")
		}
	}
	for _, r := range []string{w.admin, w.app, w.owner} {
		_, _ = conn.Exec(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{r}.Sanitize())
	}
}

// exists says whether a database of that name exists.
func (w *pgWorld) exists(name string) bool {
	w.t.Helper()
	ctx := context.Background()
	conn := w.connect(ctx, "postgres")
	defer func() { _ = conn.Close(ctx) }()
	var has bool
	require.NoError(w.t, conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&has))
	return has
}

// allows is datallowconn of a database.
func (w *pgWorld) allows(name string) bool {
	w.t.Helper()
	ctx := context.Background()
	conn := w.connect(ctx, "postgres")
	defer func() { _ = conn.Close(ctx) }()
	var allow bool
	require.NoError(w.t, conn.QueryRow(ctx, `SELECT datallowconn FROM pg_database WHERE datname = $1`, name).Scan(&allow))
	return allow
}

func (w *pgWorld) databases() []upgrade.Database {
	return []upgrade.Database{{Role: upgrade.RoleMain, Name: w.main}, {Role: upgrade.RoleAgentState, Name: w.agent}}
}

// copier is the copier under test, with the admin role.
func (w *pgWorld) copier() *upgrade.PgCopier {
	c := upgrade.NewPgCopierIn(w.dsnAs(w.admin, w.control), w.control)
	c.SessionWait = 5 * time.Second
	c.Poll = 20 * time.Millisecond
	return c
}

// env starts a run in the in-memory state store and returns the Env of a part.
func (w *pgWorld) env(t *testing.T) func() upgrade.Env {
	t.Helper()
	store := upgradetest.NewMemStore()
	sess, err := store.Acquire(context.Background(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Release(context.Background()) })
	_, err = sess.Begin(context.Background(), "0123456789ab", w.databases(), time.Now())
	require.NoError(t, err)
	w.session = sess
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return func() upgrade.Env { return upgrade.Env{Run: sess.Run(), Ledger: sess, Log: log} }
}

func (w *pgWorld) intent() {
	w.t.Helper()
	require.NoError(w.t, w.session.Update(context.Background(), func(r *upgrade.Run) {
		r.Intent = &upgrade.SwapIntent{Order: upgrade.IntentOrder(r.Databases), Recorded: time.Now()}
	}))
}

func pgCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

/* ── the probe ─────────────────────────────────────────────────────────── */

func TestProbeLeavesNothingBehindAndTestsTheRights(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)

	// A probe that was killed leaves a scratch database. The next probe drops it.
	w.exec("postgres", fmt.Sprintf("CREATE DATABASE elitea_upg_probe_deadbeef OWNER %s", w.owner))

	require.NoError(t, w.copier().Probe(ctx, env()))
	for _, name := range []string{"elitea_upg_probe_deadbeef"} {
		require.False(t, w.exists(name), "a scratch database of a killed probe is dropped")
	}
	ctl := w.connect(ctx, "postgres")
	defer func() { _ = ctl.Close(ctx) }()
	var left int
	require.NoError(t, ctl.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname LIKE 'elitea_upg_probe_%'`).Scan(&left))
	require.Zero(t, left, "the probe drops its own scratch databases")
	require.True(t, w.allows(w.main), "the probe does not touch the originals")
}

func TestProbeRefusesAnAdminRoleThatCannotCreateDatabases(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	w.exec("postgres", fmt.Sprintf("CREATE ROLE nodb_%s LOGIN PASSWORD '%s' IN ROLE %s", w.id, pgWorldPassword, w.owner))
	c := upgrade.NewPgCopierIn(w.dsnAs("nodb_"+w.id, w.control), w.control)
	err := c.Probe(pgCtx(t), env())
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.Equal(t, upgrade.ExitRefused, upgrade.ExitCode(err))
	require.NotContains(t, err.Error(), "postgres://", "a message never holds the DSN")
	w.exec("postgres", fmt.Sprintf("DROP ROLE nodb_%s", w.id))
}

func TestProbeRefusesWhenTheAdminRoleCannotEndTheSessionsThatHoldTheDatabaseNow(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	// The old servers run: the app role holds a session.
	session, err := pgx.Connect(ctx, w.dsnAs(w.app, w.main))
	require.NoError(t, err)
	defer func() { _ = session.Close(ctx) }()

	require.NoError(t, w.copier().Probe(ctx, env()), "with pg_signal_backend the admin role can end it")

	w.exec("postgres", fmt.Sprintf("REVOKE pg_signal_backend FROM %s", w.admin))
	err = w.copier().Probe(ctx, env())
	require.ErrorIs(t, err, upgrade.ErrRefused, "found in phase A: no outage")
	require.Contains(t, err.Error(), w.app)
	require.Contains(t, err.Error(), "pg_signal_backend")

	// Membership in the role of the session is enough too.
	w.exec("postgres", fmt.Sprintf("GRANT %s TO %s", w.app, w.admin))
	require.NoError(t, w.copier().Probe(ctx, env()))

	// A session of a superuser can only be ended by a superuser.
	w.exec("postgres", fmt.Sprintf("ALTER ROLE %s SUPERUSER", w.app))
	t.Cleanup(func() { w.exec("postgres", fmt.Sprintf("ALTER ROLE %s NOSUPERUSER", w.app)) })
	err = w.copier().Probe(ctx, env())
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.Contains(t, err.Error(), w.app)
}

// A process that the admin role may not end (here a superuser's session, on a
// server an autovacuum) stops DROP DATABASE WITH (FORCE). When it goes away, the
// drop succeeds; when it stays, the message of the refusal is kept.
func TestADropWaitsForAProcessThatTheAdminRoleCannotEnd(t *testing.T) {
	w := newPGWorld(t)
	ctx := pgCtx(t)
	admin, err := pgx.Connect(ctx, w.dsnAs(w.admin, w.control))
	require.NoError(t, err)
	defer func() { _ = admin.Close(ctx) }()
	name := "elitea_upg_drop_" + w.id
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)

	stays := w.connect(ctx, name)
	err = upgrade.DropDatabase(ctx, admin, name)
	require.ErrorContains(t, err, "permission denied to terminate process")

	time.AfterFunc(time.Second, func() { _ = stays.Close(context.Background()) })
	require.NoError(t, upgrade.DropDatabase(ctx, admin, name))
	var left int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&left))
	require.Zero(t, left)
}

func TestProbeRefusesAStaleOldName(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	// An earlier upgrade left <name>_pre_guid. The swap could not tell it from its own.
	w.exec("postgres", fmt.Sprintf("CREATE DATABASE %s_pre_guid", w.main))
	err := w.copier().Probe(pgCtx(t), env())
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.Contains(t, err.Error(), w.main+"_pre_guid")
}

func TestProbeRefusesRoleSettingsTheAdminRoleCannotReplay(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	w.exec("postgres", fmt.Sprintf("ALTER ROLE %s IN DATABASE %s SET lock_timeout TO '3s'", w.app, w.main))
	err := w.copier().Probe(pgCtx(t), env())
	require.ErrorIs(t, err, upgrade.ErrRefused, "the admin role is not a superuser and has no right on the role")
	require.Contains(t, err.Error(), "role setting")
	// A superuser can: the same probe passes.
	super := upgrade.NewPgCopierIn(w.dsnAs("", w.control), w.control)
	require.NoError(t, super.Probe(pgCtx(t), env()))
}

/* ── guard, copy, return ───────────────────────────────────────────────── */

func TestGuardRefusesConnectionsAndEndsSessions(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()

	// An old server holds a session as the app role.
	session, err := pgx.Connect(ctx, w.dsnAs(w.app, w.main))
	require.NoError(t, err)
	defer func() { _ = session.Close(ctx) }()

	require.Error(t, c.ProveGuard(ctx, env()), "before the guard the originals accept connections")
	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.ProveGuard(ctx, env()))

	_, err = session.Exec(ctx, "SELECT 1")
	require.Error(t, err, "the session of an old server was ended")
	// Nobody connects, a superuser included.
	_, err = pgx.Connect(ctx, w.dsnAs(w.app, w.main))
	require.Error(t, err)
	_, err = pgx.Connect(ctx, w.dsnAs("", w.main))
	require.Error(t, err, "ALLOW_CONNECTIONS false refuses a superuser too")
	require.False(t, w.allows(w.main))
	require.False(t, w.allows(w.agent))

	// A session that comes back and is allowed by something else shows in the proof.
	w.exec("postgres", fmt.Sprintf("ALTER DATABASE %s WITH ALLOW_CONNECTIONS true", w.main))
	require.Error(t, c.ProveGuard(ctx, env()), "an original that accepts connections fails the proof")
}

func TestGuardRefusesWhenTheAdminRoleCannotEndTheSessionsOfTheAppRole(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	w.exec("postgres", fmt.Sprintf("REVOKE pg_signal_backend FROM %s", w.admin))

	session, err := pgx.Connect(ctx, w.dsnAs(w.app, w.main))
	require.NoError(t, err)
	defer func() { _ = session.Close(ctx) }()

	err = w.copier().Guard(ctx, env())
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.Contains(t, err.Error(), "pg_signal_backend")
	_, err = session.Exec(ctx, "SELECT 1")
	require.NoError(t, err, "a session that cannot be ended stays")
}

func TestCopyIsAFullCopyWithTheAclAndTheSettings(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	before := map[string]string{w.main: w.signature(w.main), w.agent: w.signature(w.agent)}

	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.Copy(ctx, env()))

	for _, d := range w.databases() {
		require.True(t, w.exists(d.CopyName()))
		require.Equal(t, before[d.Name], w.signature(d.CopyName()), "the copy holds the rows of the original")
		require.True(t, w.allows(d.CopyName()), "the copy accepts connections: the conversion works on it")
	}
	conn := w.connect(ctx, "postgres")
	defer func() { _ = conn.Close(ctx) }()
	for _, d := range w.databases() {
		var origACL, copyACL, origOwner, copyOwner, origLimit, copyLimit, origComment, copyComment any
		q := func(name string, acl, owner, limit, comment *any) {
			require.NoError(t, conn.QueryRow(ctx, `
SELECT coalesce((SELECT string_agg(a.privilege_type || ':' || CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END || ':' || a.is_grantable, ',' ORDER BY a.privilege_type, a.grantee)
                   FROM aclexplode(d.datacl) a), ''),
       pg_get_userbyid(d.datdba), d.datconnlimit, coalesce(shobj_description(d.oid, 'pg_database'), '')
  FROM pg_database d WHERE d.datname = $1`, name).Scan(acl, owner, limit, comment))
		}
		q(d.Name, &origACL, &origOwner, &origLimit, &origComment)
		q(d.CopyName(), &copyACL, &copyOwner, &copyLimit, &copyComment)
		require.Equal(t, origOwner, copyOwner, d.Name)
		require.Equal(t, origLimit, copyLimit, d.Name)
		require.Equal(t, origComment, copyComment, d.Name)
		require.Equal(t, origACL, copyACL, "the ACL of %s is replayed on its copy", d.Name)
	}
	var origSettings, copySettings string
	for name, dst := range map[string]*string{w.main: &origSettings, w.main + "_guid_new": &copySettings} {
		require.NoError(t, conn.QueryRow(ctx, `
SELECT coalesce(string_agg(array_to_string(s.setconfig, ';'), '|' ORDER BY s.setrole), '')
  FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname = $1`, name).Scan(dst))
	}
	require.NotEmpty(t, origSettings)
	require.Equal(t, origSettings, copySettings, "the settings of ALTER DATABASE are replayed, search_path with its list form")
	// The app role can connect to the copy as it can to the original.
	app, err := pgx.Connect(ctx, w.dsnAs(w.app, w.main+"_guid_new"))
	require.NoError(t, err)
	_ = app.Close(ctx)
	// A role that the ACL does not name cannot connect to the original, and so
	// not to the copy: the revoke of PUBLIC came with it.
	w.exec("postgres", fmt.Sprintf("CREATE ROLE oth_%s LOGIN PASSWORD '%s'", w.id, pgWorldPassword))
	t.Cleanup(func() { w.exec("postgres", fmt.Sprintf("DROP ROLE IF EXISTS oth_%s", w.id)) })
	_, err = pgx.Connect(ctx, w.dsnAs("oth_"+w.id, w.main))
	require.Error(t, err, "the original refuses a role that is not in the ACL")
	_, err = pgx.Connect(ctx, w.dsnAs("oth_"+w.id, w.main+"_guid_new"))
	require.Error(t, err, "the copy refuses it too: the ACL was replayed")
}

func TestACopyOfThisRunIsKeptAndAnyOtherDatabaseOfThatNameIsMadeAgain(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	require.NoError(t, c.Guard(ctx, env()))

	// A stray database holds the name of the copy, with other rows.
	w.exec("postgres", fmt.Sprintf("CREATE DATABASE %s_guid_new OWNER %s", w.main, w.owner))
	w.exec(w.main+"_guid_new", "CREATE TABLE items (id integer PRIMARY KEY, name text NOT NULL)")
	w.exec(w.main+"_guid_new", "INSERT INTO items VALUES (99, 'stray')")
	require.NoError(t, c.Copy(ctx, env()))
	require.Equal(t, w.signature(w.main+"_guid_new"), w.signatureOfOriginalAfterAllow(t, c, env), "the stray database was dropped and the copy made from the original")

	// The copy of this run is kept: a mark that the run put on it survives a second Copy.
	require.NoError(t, c.Guard(ctx, env()))
	w.exec(w.main+"_guid_new", "INSERT INTO items VALUES (100, 'work of the conversion')")
	require.NoError(t, c.Copy(ctx, env()))
	require.Contains(t, w.signature(w.main+"_guid_new"), "4:", "a resume keeps the finished copy and the work done on it")

	// A copy that was dropped and made again by someone else has another OID: it is not ours.
	w.exec("postgres", fmt.Sprintf("DROP DATABASE %s_guid_new", w.main))
	w.exec("postgres", fmt.Sprintf("CREATE DATABASE %s_guid_new OWNER %s", w.main, w.owner))
	w.exec(w.main+"_guid_new", "CREATE TABLE items (id integer PRIMARY KEY, name text NOT NULL)")
	require.NoError(t, c.Copy(ctx, env()))
	require.Equal(t, "3:", w.signature(w.main + "_guid_new")[:2], "a database with another OID is dropped and the copy made again")
}

// signatureOfOriginalAfterAllow reads the original's rows by opening it for a
// moment, then guards it again.
func (w *pgWorld) signatureOfOriginalAfterAllow(t *testing.T, c *upgrade.PgCopier, env func() upgrade.Env) string {
	t.Helper()
	w.exec("postgres", fmt.Sprintf("ALTER DATABASE %s WITH ALLOW_CONNECTIONS true", w.main))
	sig := w.signature(w.main)
	require.NoError(t, c.Guard(pgCtx(t), env()))
	return sig
}

func TestReturnLeavesTheOriginalAsItWas(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	before := map[string]string{w.main: w.signature(w.main), w.agent: w.signature(w.agent)}
	connLimit := func(name string) int {
		conn := w.connect(ctx, "postgres")
		defer func() { _ = conn.Close(ctx) }()
		var n int
		require.NoError(t, conn.QueryRow(ctx, `SELECT datconnlimit FROM pg_database WHERE datname = $1`, name).Scan(&n))
		return n
	}

	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.Copy(ctx, env()))
	// The conversion changes the copy.
	w.exec(w.main+"_guid_new", "ALTER TABLE items ALTER COLUMN id TYPE text USING id::text")
	w.exec(w.main+"_guid_new", "DELETE FROM items")

	// The return: allow, then drop the copies.
	require.NoError(t, c.Allow(ctx, env()))
	require.NoError(t, c.DropCopies(ctx, env()))

	for _, d := range w.databases() {
		require.True(t, w.allows(d.Name), "the original accepts connections again")
		require.False(t, w.exists(d.CopyName()), "the copy is gone")
		require.False(t, w.exists(d.PreName()))
		require.Equal(t, before[d.Name], w.signature(d.Name), "the original holds what it held: %s", d.Name)
	}
	require.Equal(t, 40, connLimit(w.agent), "the settings of the original were not touched")
	// The app role connects again, as it did.
	app, err := pgx.Connect(ctx, w.dsnAs(w.app, w.main))
	require.NoError(t, err)
	_ = app.Close(ctx)

	// A second return does the same and fails on nothing.
	require.NoError(t, c.Allow(ctx, env()))
	require.NoError(t, c.DropCopies(ctx, env()))
}

// A CREATE DATABASE that a killed instance left running holds the original as
// its template, and PostgreSQL holds new connections to it. The return must end
// that statement before it opens the original, so the old servers start at once.
func TestReturnEndsACopyThatIsStillBeingMade(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()

	// A session on the original keeps CREATE DATABASE waiting (PostgreSQL waits a
	// few seconds for other sessions on the template before it gives up).
	blocker := w.connect(ctx, w.main)
	defer func() { _ = blocker.Close(ctx) }()
	admin, err := pgx.Connect(ctx, w.dsnAs(w.admin, w.control))
	require.NoError(t, err)
	defer func() { _ = admin.Close(ctx) }()
	created := make(chan error, 1)
	go func() {
		_, err := admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s OWNER %s", pgx.Identifier{w.main + "_guid_new"}.Sanitize(), pgx.Identifier{w.main}.Sanitize(), w.owner))
		created <- err
	}()
	// Other test packages make databases on the same server.
	const ownCreates = `SELECT count(*) FROM pg_stat_activity WHERE state = 'active' AND query ILIKE 'CREATE DATABASE%' AND strpos(query, $1) > 0`
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, blocker.QueryRow(ctx, ownCreates, w.main+"_guid_new").Scan(&n))
		return n == 1
	}, 5*time.Second, 20*time.Millisecond, "the CREATE DATABASE is running")

	require.NoError(t, c.Allow(ctx, env()))
	var running int
	require.NoError(t, blocker.QueryRow(ctx, ownCreates, w.main+"_guid_new").Scan(&running))
	require.Zero(t, running, "the statement was ended before the original was opened")
	select {
	case err := <-created:
		require.Error(t, err, "the cancelled CREATE DATABASE reports it")
	case <-time.After(5 * time.Second):
		t.Fatal("the CREATE DATABASE did not end")
	}
	require.True(t, w.allows(w.main))
	require.False(t, w.exists(w.main+"_guid_new"), "a cancelled copy leaves nothing")
}

func TestACopyThatCannotBeDroppedIsRenamedForTheCleanup(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.Copy(ctx, env()))
	// A template database cannot be dropped, and it can be renamed.
	w.exec("postgres", fmt.Sprintf("ALTER DATABASE %s_guid_new WITH IS_TEMPLATE true", w.agent))
	t.Cleanup(func() {
		w.exec("postgres", fmt.Sprintf("ALTER DATABASE %s_failed_0123456789ab WITH IS_TEMPLATE false", w.agent))
	})
	require.NoError(t, c.Allow(ctx, env()))
	require.NoError(t, c.DropCopies(ctx, env()))
	require.False(t, w.exists(w.agent+"_guid_new"), "the copy no longer holds the name")
	require.True(t, w.exists(w.agent+"_failed_0123456789ab"), "it is kept under a name that the cleanup finds")
	require.False(t, w.exists(w.main+"_guid_new"), "the other copy was dropped")
	require.True(t, w.allows(w.main) && w.allows(w.agent), "the originals are open again")
}

func TestReturnRefusesOnceANameWasMoved(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.Copy(ctx, env()))
	w.intent()
	w.copierWithKillAfter(2)(ctx, env)
	// The agent-state database is swapped: its name holds the converted copy, which
	// is closed. The main database has not moved.
	require.True(t, w.exists(w.agent+"_pre_guid"))
	require.True(t, w.exists(w.agent))
	require.False(t, w.allows(w.agent))

	err := c.Allow(ctx, env())
	require.Error(t, err, "opening a name that was moved would start old servers on the converted database")
	require.False(t, w.allows(w.agent), "the converted database stays closed")
	require.False(t, w.allows(w.main), "and the main original is not opened by a return that half runs")
	err = c.DropCopies(ctx, env())
	require.Error(t, err, "a copy is the only database that holds the platform once a name moved")
	require.True(t, w.exists(w.main+"_guid_new"))
}

/* ── the swap ──────────────────────────────────────────────────────────── */

// killed is what the swap hook panics with: a process that is killed writes
// nothing more.
type swapKilled struct{ n int }

// copierWithKillAfter runs Swap on a copier whose hook panics after the n-th
// rename, and returns when the "process" is dead.
func (w *pgWorld) copierWithKillAfter(n int) func(context.Context, func() upgrade.Env) {
	return func(ctx context.Context, env func() upgrade.Env) {
		c := w.copier()
		c.AfterRename = func(done int) {
			if done == n {
				panic(swapKilled{n})
			}
		}
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(swapKilled); !ok {
					panic(r)
				}
			}
		}()
		_ = c.Swap(ctx, env())
		w.t.Fatalf("the swap was not killed after rename %d", n)
	}
}

func TestSwapRenamesTheOriginalsAndTheCopiesAndOpensTheNewDatabases(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	origMain, origAgent := w.signature(w.main), w.signature(w.agent)

	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.Copy(ctx, env()))
	w.exec(w.main+"_guid_new", "ALTER TABLE items ADD COLUMN converted boolean NOT NULL DEFAULT true")
	state, err := c.SwapState(ctx, env())
	require.NoError(t, err)
	require.Equal(t, upgrade.SwapNotStarted, state)

	require.Error(t, c.Swap(ctx, env()), "no swap without a recorded intent")
	w.intent()
	require.NoError(t, c.Swap(ctx, env()))

	state, err = c.SwapState(ctx, env())
	require.NoError(t, err)
	require.Equal(t, upgrade.SwapDone, state)
	for _, d := range w.databases() {
		require.True(t, w.exists(d.Name))
		require.True(t, w.exists(d.PreName()))
		require.False(t, w.exists(d.CopyName()))
		require.True(t, w.allows(d.Name), "the new database is open")
		require.False(t, w.allows(d.PreName()), "the old database keeps refusing connections")
	}
	// The new name holds the converted data, the old name the original.
	w.exec(w.main, "SELECT converted FROM items LIMIT 1")
	require.Equal(t, origMain, w.signatureOfPre(w.main), "the original is kept untouched under its old name")
	require.Equal(t, origAgent, w.signatureOfPre(w.agent))
	app, err := pgx.Connect(ctx, w.dsnAs(w.app, w.main))
	require.NoError(t, err, "the ACL came with the copy: the app role connects to the new database")
	_ = app.Close(ctx)

	// Again, as after a kill: nothing is left to do and nothing fails.
	require.NoError(t, c.Swap(ctx, env()))
}

// signatureOfPre reads the old database for a moment by opening it, then closes it again.
func (w *pgWorld) signatureOfPre(name string) string {
	w.exec("postgres", fmt.Sprintf("ALTER DATABASE %s_pre_guid WITH ALLOW_CONNECTIONS true", name))
	sig := w.signature(name + "_pre_guid")
	w.exec("postgres", fmt.Sprintf("ALTER DATABASE %s_pre_guid WITH ALLOW_CONNECTIONS false", name))
	return sig
}

func TestASwapThatIsKilledAfterAnyRenameIsFinishedByTheNextCall(t *testing.T) {
	// The order is agent-state first, then main: renames 1 and 2, then 3 and 4.
	for kill := 1; kill <= 4; kill++ {
		t.Run(fmt.Sprintf("after rename %d", kill), func(t *testing.T) {
			w := newPGWorld(t)
			env := w.env(t)
			ctx := pgCtx(t)
			c := w.copier()
			require.NoError(t, c.Guard(ctx, env()))
			require.NoError(t, c.Copy(ctx, env()))
			w.exec(w.main+"_guid_new", "ALTER TABLE items ADD COLUMN converted boolean NOT NULL DEFAULT true")
			w.intent()

			w.copierWithKillAfter(kill)(ctx, env)

			state, err := c.SwapState(ctx, env())
			require.NoError(t, err)
			if kill == 4 {
				require.Equal(t, upgrade.SwapDone, state, "every database is swapped")
				require.False(t, w.allows(w.main), "the kill came before the new database was opened")
			} else {
				// One database is done and another is not: that is never "done".
				require.Equal(t, upgrade.SwapPartial, state)
			}

			require.NoError(t, c.Swap(ctx, env()), "the next call finishes it")
			state, err = c.SwapState(ctx, env())
			require.NoError(t, err)
			require.Equal(t, upgrade.SwapDone, state)
			for _, d := range w.databases() {
				require.True(t, w.exists(d.PreName()))
				require.False(t, w.exists(d.CopyName()))
				require.True(t, w.allows(d.Name))
				require.False(t, w.allows(d.PreName()))
			}
			w.exec(w.main, "SELECT converted FROM items LIMIT 1")
		})
	}
}

func TestASwapWhoseCopyIsGoneAfterTheFirstRenameIsReversed(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.Copy(ctx, env()))
	w.intent()
	w.copierWithKillAfter(3)(ctx, env) // main stepped aside, its copy is not yet renamed
	w.exec("postgres", fmt.Sprintf("DROP DATABASE %s_guid_new WITH (FORCE)", w.main))

	err := c.Swap(ctx, env())
	require.Error(t, err, "the converted database is gone: the swap cannot go on")
	require.True(t, w.exists(w.main), "the original has its name back")
	require.False(t, w.exists(w.main+"_pre_guid"))
}

func TestTheSwapRefusesAStaleOldNameThatNoIntentExplains(t *testing.T) {
	w := newPGWorld(t)
	env := w.env(t)
	ctx := pgCtx(t)
	c := w.copier()
	require.NoError(t, c.Guard(ctx, env()))
	require.NoError(t, c.Copy(ctx, env()))
	w.exec("postgres", fmt.Sprintf("CREATE DATABASE %s_pre_guid", w.main))
	w.exec("postgres", fmt.Sprintf("DROP DATABASE %s_guid_new", w.main)) // the pre name and no copy: looks like a finished swap
	_, err := c.SwapState(ctx, env())
	require.ErrorIs(t, err, upgrade.ErrRefused, "no recorded intent: the old name is not ours")
}
