package upgradesettings_test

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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

const platformConfigDDL = `
CREATE SCHEMA IF NOT EXISTS centry;
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`

// scratch makes a database of its own and returns a connection to it. withTable
// says whether it gets centry.platform_config.
func scratch(t *testing.T, withTable bool) *pgx.Conn {
	t.Helper()
	dsn := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the stored settings tests")
	}
	ctx := context.Background()
	name := fmt.Sprintf("upset_%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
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
	if withTable {
		_, err = conn.Exec(ctx, platformConfigDDL)
		require.NoError(t, err)
	}
	return conn
}

const guid = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10"

func TestAPlatformThatWasNeverUpgradedHasNoStoredSettings(t *testing.T) {
	ctx := context.Background()
	for _, withTable := range []bool{false, true} {
		conn := scratch(t, withTable)
		got, err := upgradesettings.Load(ctx, conn)
		require.NoError(t, err, "no schema and no rows are not an error: withTable=%v", withTable)
		require.Empty(t, got)
	}
}

func TestASavedSettingIsReadBackAndASecondSaveReplacesIt(t *testing.T) {
	ctx := context.Background()
	conn := scratch(t, true)
	require.NoError(t, upgradesettings.Save(ctx, conn, "public_project", upgradesettings.Entry{GUID: guid, Old: "7", Names: []string{"ELITEA_AI_PROJECT_ID"}, Run: "r1"}))
	require.NoError(t, upgradesettings.Save(ctx, conn, "public_project", upgradesettings.Entry{GUID: guid, Old: "7", Names: []string{"ELITEA_AI_PROJECT_ID"}, Run: "r2"}))
	require.NoError(t, upgradesettings.Save(ctx, conn, "support_project", upgradesettings.Entry{Old: "9", Reason: upgradesettings.ReasonNoObject}))
	got, err := upgradesettings.Load(ctx, conn)
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, upgradesettings.Entry{GUID: guid, Old: "7", Names: []string{"ELITEA_AI_PROJECT_ID"}, Run: "r2"}, got["public_project"])
	require.Equal(t, upgradesettings.ReasonNoObject, got["support_project"].Reason)
	// Only the section of the upgrade is read.
	_, err = conn.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value) VALUES ('branding', 'public_project', '{"guid":"x"}')`)
	require.NoError(t, err)
	got, err = upgradesettings.Load(ctx, conn)
	require.NoError(t, err)
	require.Len(t, got, 2)
}

func TestApplySetsTheTranslatedValueAndSaysWhatCanBeRemoved(t *testing.T) {
	ctx := context.Background()
	conn := scratch(t, true)
	require.NoError(t, upgradesettings.Save(ctx, conn, "public_project", upgradesettings.Entry{GUID: guid, Old: "7"}))
	env := map[string]string{"ELITEA_AI_PROJECT_ID": "7", "NOTHING": "else"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	set := func(name, value string, present bool) error {
		if present {
			env[name] = value
		} else {
			delete(env, name)
		}
		return nil
	}
	var logged logSink
	log := slog.New(slog.NewTextHandler(&logged, nil))
	require.NoError(t, upgradesettings.Apply(ctx, log, conn, lookup, set))
	require.Equal(t, guid, env["ELITEA_AI_PROJECT_ID"], "every later reader of the environment sees the GUID")
	require.Equal(t, "else", env["NOTHING"])
	require.Contains(t, logged.String(), "Set ELITEA_AI_PROJECT_ID to the GUID", "the note names the variable and says what to do (the gateway and the web app cannot use a number)")
	require.Contains(t, logged.String(), "ELITEA_AI_PROJECT_ID")

	// A second start finds a GUID that a person (or the first start) set and changes nothing.
	logged = logSink{}
	require.NoError(t, upgradesettings.Apply(ctx, log, conn, lookup, set))
	require.Empty(t, logged.String())

	// The variable is gone: the stored value is the setting.
	delete(env, "ELITEA_AI_PROJECT_ID")
	require.NoError(t, upgradesettings.Apply(ctx, log, conn, lookup, set))
	require.Equal(t, guid, env["ELITEA_AI_PROJECT_ID"])
}

func TestApplyOnAPlatformThatWasNeverUpgradedChangesNothing(t *testing.T) {
	conn := scratch(t, false)
	env := map[string]string{"ELITEA_AI_PROJECT_ID": "7"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	set := func(string, string, bool) error { t.Fatal("nothing is set"); return nil }
	require.NoError(t, upgradesettings.Apply(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), conn, lookup, set))
}

type logSink struct{ b []byte }

func (l *logSink) Write(p []byte) (int, error) { l.b = append(l.b, p...); return len(p), nil }
func (l *logSink) String() string              { return string(l.b) }
