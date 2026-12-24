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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

const (
	guidSeven = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10"
	guidNine  = "9a0c1d2e-3f40-4a51-8b62-7c8d9e0f1a2b"
	guidOne   = "3d5e7f90-1a2b-4c3d-8e4f-5a6b7c8d9e01"
	guidKept  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
)

// settingsWorld is a server with a main database and its copy, as the
// translator finds them in the window.
type settingsWorld struct {
	t    *testing.T
	dsn  string // the platform's DATABASE_URL: on a database that is not the copy
	copy *pgx.Conn
	run  upgrade.Run
}

func newSettingsWorld(t *testing.T) *settingsWorld {
	t.Helper()
	dsn := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the settings translation tests")
	}
	ctx := context.Background()
	main := fmt.Sprintf("stmain_%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	for _, name := range []string{main, main + upgrade.CopySuffix} {
		_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		for _, name := range []string{main, main + upgrade.CopySuffix} {
			_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		}
		_ = admin.Close(ctx)
	})
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	u.Path = "/" + main
	cp := *u
	cp.Path = "/" + main + upgrade.CopySuffix
	conn, err := pgx.Connect(ctx, cp.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	_, err = conn.Exec(ctx, `
CREATE SCHEMA centry;
CREATE TABLE centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`)
	require.NoError(t, err)
	return &settingsWorld{t: t, dsn: u.String(), copy: conn,
		run: upgrade.Run{ID: "0123456789ab", Databases: []upgrade.Database{{Role: upgrade.RoleMain, Name: main}}}}
}

// helperMapping is the table of the conversion.
func (w *settingsWorld) helperMapping() {
	ctx := context.Background()
	_, err := w.copy.Exec(ctx, `
CREATE SCHEMA elitea_switch;
CREATE TABLE elitea_switch.guid_map (kind text NOT NULL, project_id bigint NOT NULL, old_id bigint NOT NULL, guid uuid NOT NULL, PRIMARY KEY (kind, project_id, old_id))`)
	require.NoError(w.t, err)
	_, err = w.copy.Exec(ctx, `INSERT INTO elitea_switch.guid_map VALUES ('project', 7, 7, $1), ('project', 9, 9, $2), ('agent', 7, 7, gen_random_uuid())`, guidSeven, guidNine)
	require.NoError(w.t, err)
}

// keptMapping is the table that the converted database keeps.
func (w *settingsWorld) keptMapping() {
	ctx := context.Background()
	_, err := w.copy.Exec(ctx, `
CREATE SCHEMA elitea_audit;
CREATE TABLE elitea_audit.guid_number_map (kind text NOT NULL, old_project_number bigint NOT NULL, old_number bigint NOT NULL, guid uuid NOT NULL)`)
	require.NoError(w.t, err)
	_, err = w.copy.Exec(ctx, `INSERT INTO elitea_audit.guid_number_map VALUES ('project', 7, 7, $1), ('agent', 7, 7, gen_random_uuid())`, guidKept)
	require.NoError(w.t, err)
}

func (w *settingsWorld) translator(env map[string]string) *upgrade.SettingsTranslatorPg {
	all := map[string]string{"DATABASE_URL": w.dsn}
	for k, v := range env {
		all[k] = v
	}
	return &upgrade.SettingsTranslatorPg{Lookup: func(k string) (string, bool) { v, ok := all[k]; return v, ok }}
}

func (w *settingsWorld) env() upgrade.Env {
	return upgrade.Env{Run: w.run, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func (w *settingsWorld) stored() map[string]upgradesettings.Entry {
	w.t.Helper()
	got, err := upgradesettings.Load(context.Background(), w.copy)
	require.NoError(w.t, err)
	return got
}

func (w *settingsWorld) storedNumbers() map[int64]string {
	w.t.Helper()
	got, err := upgradesettings.LoadProjectNumbers(context.Background(), w.copy)
	require.NoError(w.t, err)
	return got
}

func TestThePublicProjectNumberIsTranslatedWithTheMappingAndStoredOnTheCopy(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	tr := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "7", "PUBLIC_PROJECT_ID": "7"})
	require.NoError(t, tr.Translate(context.Background(), w.env()))
	got := w.stored()
	require.Len(t, got, 1)
	e := got["public_project"]
	require.Equal(t, guidSeven, e.GUID)
	require.Equal(t, "7", e.Old)
	require.Equal(t, []string{"ELITEA_AI_PROJECT_ID", "PUBLIC_PROJECT_ID"}, e.Names)
	require.Equal(t, "0123456789ab", e.Run)

	// The job is run again after a kill: one row, the same value.
	require.NoError(t, tr.Translate(context.Background(), w.env()))
	require.Equal(t, got, w.stored())
}

func TestTheKeptMappingOfTheConvertedDatabaseComesFirst(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	w.keptMapping()
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "7"}).Translate(context.Background(), w.env()))
	require.Equal(t, guidKept, w.stored()["public_project"].GUID)
}

func TestTheKeptMappingAloneIsEnough(t *testing.T) {
	// The helper tables are dropped when the conversion has finished.
	w := newSettingsWorld(t)
	w.keptMapping()
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "7"}).Translate(context.Background(), w.env()))
	require.Equal(t, guidKept, w.stored()["public_project"].GUID)
}

func TestTheSupportProjectIsTranslatedToo(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "7", "SUPPORT_PROJECT_ID": "9"}).Translate(context.Background(), w.env()))
	got := w.stored()
	require.Equal(t, guidSeven, got["public_project"].GUID)
	require.Equal(t, guidNine, got["support_project"].GUID)
}

func TestANumberThatNamesNoObjectIsStoredAsSuchAndDoesNotStopTheUpgrade(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	// 8 is no project. It never worked: the old servers read schema p_8, which did not exist.
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "8", "SUPPORT_PROJECT_ID": "9"}).Translate(context.Background(), w.env()))
	got := w.stored()
	require.Empty(t, got["public_project"].GUID)
	require.Equal(t, upgradesettings.ReasonNoObject, got["public_project"].Reason)
	require.Equal(t, "8", got["public_project"].Old)
	require.Equal(t, guidNine, got["support_project"].GUID, "the other setting is translated as usual")
}

func TestAnObjectOfAnotherKindWithTheSameNumberIsNotTheProject(t *testing.T) {
	w := newSettingsWorld(t)
	_, err := w.copy.Exec(context.Background(), `
CREATE SCHEMA elitea_switch;
CREATE TABLE elitea_switch.guid_map (kind text NOT NULL, project_id bigint NOT NULL, old_id bigint NOT NULL, guid uuid NOT NULL, PRIMARY KEY (kind, project_id, old_id));
INSERT INTO elitea_switch.guid_map VALUES ('agent', 7, 7, gen_random_uuid())`)
	require.NoError(t, err)
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "7"}).Translate(context.Background(), w.env()))
	require.Equal(t, upgradesettings.ReasonNoObject, w.stored()["public_project"].Reason, "agent 7 is not project 7")
}

func TestWithNoSettingInTheEnvironmentOnlyTheProjectNumbersAreStored(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	require.NoError(t, w.translator(nil).Translate(context.Background(), w.env()))
	require.Empty(t, w.stored(), "no setting was translated")
	require.Equal(t, map[int64]string{7: guidSeven, 9: guidNine}, w.storedNumbers(), "a mounted file is translated by the server with these")
}

func TestTheStoredProjectNumbersHoldProjectsOnlyAndAreWrittenOnceMore(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	w.keptMapping()
	tr := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": guidSeven})
	require.NoError(t, tr.Translate(context.Background(), w.env()))
	require.NoError(t, tr.Translate(context.Background(), w.env()))
	require.Equal(t, map[int64]string{7: guidKept}, w.storedNumbers(), "the kept table wins; an agent number is no project")
	require.Empty(t, w.stored(), "a GUID needs no translation")
}

func TestAGUIDInTheEnvironmentIsLeftAlone(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": guidSeven}).Translate(context.Background(), w.env()))
	require.Empty(t, w.stored())
}

func TestTwoNamesOfOneSettingThatDisagreeAreARefusal(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	tr := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "7", "PUBLIC_PROJECT_ID": "9"})
	err := tr.Translate(context.Background(), w.env())
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.Equal(t, upgrade.ExitRefused, upgrade.ExitCode(err))
	require.Empty(t, w.stored(), "nothing is stored")
}

func TestAValueThatIsNotANumberIsARefusal(t *testing.T) {
	w := newSettingsWorld(t)
	for _, v := range []string{"abc", "0", "-3", "1.5"} {
		err := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": v}).Translate(context.Background(), w.env())
		require.ErrorIs(t, err, upgrade.ErrRefused, v)
	}
}

func TestWithNoMappingTheTranslationFailsAndStoresNothing(t *testing.T) {
	w := newSettingsWorld(t)
	err := w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": "7"}).Translate(context.Background(), w.env())
	require.Error(t, err)
	require.Contains(t, err.Error(), "conversion has not run")
	require.Empty(t, w.stored())
	require.NotContains(t, err.Error(), "postgres://")
}

func TestAMissingDatabaseURLIsAUsageError(t *testing.T) {
	w := newSettingsWorld(t)
	tr := &upgrade.SettingsTranslatorPg{Lookup: func(k string) (string, bool) {
		if k == "ELITEA_AI_PROJECT_ID" {
			return "7", true
		}
		return "", false
	}}
	err := tr.Translate(context.Background(), w.env())
	require.ErrorIs(t, err, upgrade.ErrUsage)
}

func TestAnUpgradeWithoutThePublicProjectSettingStoresTheFirstProjectAsTheDefault(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	_, err := w.copy.Exec(context.Background(), `INSERT INTO elitea_switch.guid_map VALUES ('project', 1, 1, $1)`, guidOne)
	require.NoError(t, err)
	require.NoError(t, w.translator(nil).Translate(context.Background(), w.env()))
	e, ok := w.stored()["public_project"]
	require.True(t, ok, "a platform that never set the variable used project 1; it keeps it")
	require.Equal(t, guidOne, e.GUID)
	require.Equal(t, "1", e.Old)
	require.True(t, e.Default)

	// A GUID in the environment of a later run is the person's choice: the
	// default of the first run stays stored, and the server prefers the variable.
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": guidSeven}).Translate(context.Background(), w.env()))
}

func TestAnUpgradeWithAGUIDOrWithNoFirstProjectStoresNoDefault(t *testing.T) {
	w := newSettingsWorld(t)
	w.helperMapping()
	_, err := w.copy.Exec(context.Background(), `INSERT INTO elitea_switch.guid_map VALUES ('project', 1, 1, $1)`, guidOne)
	require.NoError(t, err)
	require.NoError(t, w.translator(map[string]string{"ELITEA_AI_PROJECT_ID": guidSeven}).Translate(context.Background(), w.env()))
	require.Empty(t, w.stored(), "a GUID in the environment names the project")

	w = newSettingsWorld(t)
	w.helperMapping()
	require.NoError(t, w.translator(nil).Translate(context.Background(), w.env()))
	require.Empty(t, w.stored(), "there is no project number 1: nothing to default to")
}
