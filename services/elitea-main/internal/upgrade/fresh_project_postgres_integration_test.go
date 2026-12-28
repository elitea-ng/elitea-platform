package upgrade_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

const (
	freshRandom = "5c3f1a2e-7b64-4e19-8a0d-2f6b9c4e1d73"
	freshNamed  = "0f8a6c1e-3b52-4d7a-9c04-5e1b2a7d8f60"
)

// freshWorld is one database as a fresh installation has it between the
// migrations and the conversion: the first project exists, with a random GUID.
type freshWorld struct {
	t    *testing.T
	dsn  string
	conn *pgx.Conn
	run  upgrade.Run
	log  *bytes.Buffer
}

func newFreshWorld(t *testing.T) *freshWorld {
	t.Helper()
	dsn := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the fresh installation tests")
	}
	ctx := context.Background()
	name := fmt.Sprintf("stfresh_%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	u.Path = "/" + name
	conn, err := pgx.Connect(ctx, u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	_, err = conn.Exec(ctx, `
CREATE SCHEMA centry;
CREATE TABLE centry.project (id bigint PRIMARY KEY, name text NOT NULL, uuid uuid NOT NULL DEFAULT gen_random_uuid());
CREATE TABLE centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO centry.project (id, name, uuid) VALUES (1, 'Default Project', $1)`, freshRandom)
	require.NoError(t, err)
	return &freshWorld{t: t, dsn: u.String(), conn: conn, log: &bytes.Buffer{},
		run: upgrade.Run{ID: "0123456789ab", Databases: []upgrade.Database{{Role: upgrade.RoleMain, Name: name}}}}
}

func (w *freshWorld) translator(env map[string]string) *upgrade.SettingsTranslatorPg {
	all := map[string]string{"DATABASE_URL": w.dsn}
	for k, v := range env {
		all[k] = v
	}
	return &upgrade.SettingsTranslatorPg{Lookup: func(k string) (string, bool) { v, ok := all[k]; return v, ok }}
}

func (w *freshWorld) env() upgrade.Env {
	return upgrade.Env{Run: w.run, Log: slog.New(slog.NewTextHandler(w.log, nil))}
}

// converted makes what the conversion leaves: the kept mapping of numbers to GUIDs,
// with the GUID that the first project has now.
func (w *freshWorld) converted() string {
	ctx := context.Background()
	var guid string
	require.NoError(w.t, w.conn.QueryRow(ctx, `SELECT uuid::text FROM centry.project WHERE id = 1`).Scan(&guid))
	_, err := w.conn.Exec(ctx, `
CREATE SCHEMA elitea_audit;
CREATE TABLE elitea_audit.guid_number_map (kind text NOT NULL, old_project_number bigint NOT NULL, old_number bigint NOT NULL, guid uuid NOT NULL)`)
	require.NoError(w.t, err)
	_, err = w.conn.Exec(ctx, `INSERT INTO elitea_audit.guid_number_map VALUES ('project', 1, 1, $1)`, guid)
	require.NoError(w.t, err)
	return guid
}

func (w *freshWorld) firstProject() string {
	var guid string
	require.NoError(w.t, w.conn.QueryRow(context.Background(), `SELECT uuid::text FROM centry.project WHERE id = 1`).Scan(&guid))
	return guid
}

func (w *freshWorld) stored() map[string]upgradesettings.Entry {
	got, err := upgradesettings.Load(context.Background(), w.conn)
	require.NoError(w.t, err)
	return got
}

// run does the three parts in the order of the orchestrator.
func (w *freshWorld) install(tr *upgrade.SettingsTranslatorPg) error {
	ctx := context.Background()
	if err := tr.CheckFresh(ctx, w.env()); err != nil {
		return err
	}
	if err := tr.NameFirstProject(ctx, w.env()); err != nil {
		return err
	}
	w.converted()
	return tr.SettleFresh(ctx, w.env())
}

func TestAFreshInstallGivesTheFirstProjectTheGUIDOfTheSetting(t *testing.T) {
	for _, name := range []string{"ELITEA_AI_PROJECT_ID", "PUBLIC_PROJECT_ID"} {
		t.Run(name, func(t *testing.T) {
			w := newFreshWorld(t)
			require.NoError(t, w.install(w.translator(map[string]string{name: freshNamed})))
			require.Equal(t, freshNamed, w.firstProject())
			require.Empty(t, w.stored(), "a GUID needs no translation")
		})
	}
}

func TestAFreshInstallWithoutTheSettingMakesTheFirstProjectThePublicProjectByDefault(t *testing.T) {
	w := newFreshWorld(t)
	require.NoError(t, w.install(w.translator(nil)))
	require.Equal(t, freshRandom, w.firstProject())
	require.Contains(t, w.log.String(), freshRandom, "the log names the GUID of the first project")
	require.Contains(t, w.log.String(), "nothing needs to be done")
	entry, ok := w.stored()["public_project"]
	require.True(t, ok, "an empty setting keeps its meaning: the first project; the server must not stop for it")
	require.Equal(t, freshRandom, entry.GUID)
	require.Equal(t, "1", entry.Old)
	require.True(t, entry.Default, "it is marked as the default, so a GUID in the environment wins")
}

func TestAFreshInstallWithAGUIDStoresNoDefault(t *testing.T) {
	w := newFreshWorld(t)
	require.NoError(t, w.install(w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": freshNamed})))
	require.Empty(t, w.stored())
}

func TestAFreshInstallTranslatesTheOldNumberOneLikeAnUpgrade(t *testing.T) {
	w := newFreshWorld(t)
	require.NoError(t, w.install(w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "1"})))
	require.Equal(t, freshRandom, w.firstProject(), "a number names no GUID, so the project keeps its own")
	entry, ok := w.stored()["public_project"]
	require.True(t, ok, "the translation is stored, so the server starts with the old value")
	require.Equal(t, freshRandom, entry.GUID)
	require.Equal(t, "1", entry.Old)
	require.False(t, entry.Default, "the setting was set, to the old number")
}

func TestAFreshInstallRefusesASettingThatIsNoGUIDBeforeAnythingIsWritten(t *testing.T) {
	for _, value := range []string{"7", "public", "0", "00000000-0000-0000-0000-000000000000", "1.5"} {
		t.Run(value, func(t *testing.T) {
			w := newFreshWorld(t)
			err := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": value}).CheckFresh(context.Background(), w.env())
			require.ErrorIs(t, err, upgrade.ErrRefused)
			require.Contains(t, err.Error(), "ELITEA_AI_PROJECT_ID")
			require.Contains(t, err.Error(), "Nothing was written")
			require.Equal(t, freshRandom, w.firstProject())
		})
	}
	w := newFreshWorld(t)
	err := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": freshNamed, "PUBLIC_PROJECT_ID": freshRandom}).CheckFresh(context.Background(), w.env())
	require.ErrorIs(t, err, upgrade.ErrRefused, "two variables of one setting that disagree")
}

func TestASettingNeverRenamesAProjectOfAnExistingDatabase(t *testing.T) {
	w := newFreshWorld(t)
	w.converted()
	// The translation of an upgrade (the window's step) holds no part that names
	// a project: a setting that already is a GUID is left alone, and the run needs
	// no copy for it.
	tr := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": freshNamed})
	// The window writes to the copy; here the database of the test stands in for it.
	tr.Connect = func(ctx context.Context, _ string) (*pgx.Conn, error) { return pgx.Connect(ctx, w.dsn) }
	require.NoError(t, tr.Translate(context.Background(), w.env()))
	require.Equal(t, freshRandom, w.firstProject())
	require.Empty(t, w.stored())
}
