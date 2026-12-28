package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

var selfCheckDatabases = []upgrade.Database{
	{Role: upgrade.RoleMain, Name: "app"},
	{Role: upgrade.RoleAgentState, Name: "app_agentstate"},
}

func envMap(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func TestSelfCheckEnvironmentReachesOnlyTheCopy(t *testing.T) {
	parent := []string{
		"DATABASE_URL=postgres://u:hunter2@db:5432/app?sslmode=disable",
		"DATABASE_OWNER_URL=postgresql://owner:hunter3@db:5432/app?sslmode=disable",
		"AGENTSTATE_DATABASE_URL=postgres://u:hunter2@db:5432/app_agentstate",
		"UNRELATED_URL=postgres://u:hunter2@db:5432/another",
		"ELITEA_RUNTIME_ENABLED=true", "ELITEA_RUNTIME_NATS_URL=nats://n:4222", "GATEWAY_NATS_URL=nats://n:4222",
		"ELITEA_EVENTS_NATS_URL=nats://n:4222", "ELITEA_VECTOR_GRPC_TARGET=vector:9000", "ELITEA_AUDIT_EXPORT_SINKS=x",
		"ELITEA_EGRESS_AUDIT_CLIENTS=worker", "ELITEA_MODEL_SERVICE_CLIENTS=gw", "ELITEA_UPGRADE_ADMIN_DATABASE_URL=postgres://root:rootpw@db/postgres",
		"PGURL=postgres://root:rootpw@db/postgres", "OTEL_EXPORTER_OTLP_ENDPOINT=http://otel:4318",
		"LLM_GATEWAY_URL=https://gw:8443", "LLM_GATEWAY_CLIENT_KEY=/k", "GATEWAY_IDENTITY_SECRET=s3cret",
		"ELITEA_ARTIFACTS_ENABLED=true", "ELITEA_VAULT_KEYRING_FILE=/keys/ring.json", "APPLICATION_SECRET_KEY=abc",
		"STORAGE_BACKEND=s3", "SMTP_HOST=mail", "SMTP_PASSWORD=pw", "ELITEA_WEB_PUSH_SUBJECT=mailto:a@b.c", "ELITEA_EMAIL_SUPPRESS=false",
	}
	env, err := selfCheckEnvironment(parent, selfCheckDatabases)
	require.NoError(t, err)
	got := envMap(env)

	require.Equal(t, "postgres://u:hunter2@db:5432/app_guid_new?sslmode=disable", got["DATABASE_URL"])
	require.Equal(t, "postgresql://owner:hunter3@db:5432/app_guid_new?sslmode=disable", got["DATABASE_OWNER_URL"])
	require.Equal(t, "postgres://u:hunter2@db:5432/app_agentstate_guid_new", got["AGENTSTATE_DATABASE_URL"])
	require.Equal(t, "postgres://u:hunter2@db:5432/another", got["UNRELATED_URL"], "a database that is not an original stays")

	for _, gone := range []string{
		"ELITEA_RUNTIME_NATS_URL", "GATEWAY_NATS_URL", "ELITEA_EVENTS_NATS_URL", "ELITEA_VECTOR_GRPC_TARGET",
		"ELITEA_AUDIT_EXPORT_SINKS", "ELITEA_EGRESS_AUDIT_CLIENTS", "ELITEA_MODEL_SERVICE_CLIENTS",
		"ELITEA_UPGRADE_ADMIN_DATABASE_URL", "PGURL", "OTEL_EXPORTER_OTLP_ENDPOINT",
		"SMTP_HOST", "SMTP_PASSWORD", "ELITEA_WEB_PUSH_SUBJECT",
		"LLM_GATEWAY_URL", "LLM_GATEWAY_CLIENT_KEY", "GATEWAY_IDENTITY_SECRET",
	} {
		require.NotContains(t, got, gone, gone)
	}
	require.Equal(t, "false", got["ELITEA_RUNTIME_ENABLED"])
	require.Equal(t, "false", got["ELITEA_ARTIFACTS_ENABLED"])
	require.Equal(t, "true", got["OTEL_SDK_DISABLED"])
	require.Equal(t, "true", got["ELITEA_EMAIL_SUPPRESS"], "no mail leaves the check")
	require.Equal(t, "/keys/ring.json", got["ELITEA_VAULT_KEYRING_FILE"], "the keys stay: the server needs them to start")
	require.Equal(t, "abc", got["APPLICATION_SECRET_KEY"])
	// No value is set twice.
	require.Len(t, env, len(got))
}

func TestSelfCheckEnvironmentErrorNeverHoldsAPassword(t *testing.T) {
	_, err := selfCheckEnvironment([]string{"DATABASE_URL=postgres://u:hunter2@db:5432/%zz"}, selfCheckDatabases)
	require.Error(t, err)
	require.ErrorIs(t, err, upgrade.ErrUsage)
	require.NotContains(t, err.Error(), "hunter2")
}

func selfCheckEnvFor(t *testing.T, script string) (upgrade.Env, *selfCheck, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	env := upgrade.Env{
		Run: upgrade.Run{Databases: selfCheckDatabases},
		Log: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	c := &selfCheck{
		environ: func() []string { return []string{"DATABASE_URL=postgres://u:hunter2@db:5432/app"} },
		binary:  func() (string, error) { return "sh", nil },
		command: func(ctx context.Context, _ string) *exec.Cmd { return exec.CommandContext(ctx, "sh", "-c", script) },
	}
	return env, c, &logs
}

func TestSelfCheckPassesWhenEveryCallPasses(t *testing.T) {
	env, c, logs := selfCheckEnvFor(t, `echo '{"check":"liveness","ok":true}'; echo '{"check":"list","ok":true}'`)
	require.NoError(t, c.Run(context.Background(), env))
	require.Contains(t, logs.String(), "self-check passed")
}

func TestSelfCheckFailsWhenACallFails(t *testing.T) {
	env, c, logs := selfCheckEnvFor(t, `echo '{"check":"liveness","ok":true}'; echo '{"check":"list","ok":false,"detail":"answered 500"}'; exit 1`)
	err := c.Run(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "1 of 2 calls failed")
	require.Contains(t, logs.String(), "answered 500")
	require.False(t, errors.Is(err, upgrade.ErrRefused), "a failed check returns the platform; it is not a stop for a person")
}

func TestSelfCheckFailsWhenTheServerDoesNotStand(t *testing.T) {
	env, c, logs := selfCheckEnvFor(t, `echo '{"level":"ERROR","msg":"public project is a GUID"}' >&2; echo '{"check":"composition","ok":false,"detail":"x"}'; exit 1`)
	err := c.Run(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, logs.String(), "public project is a GUID", "what the child said is in the log")

	// Exit 0 with no result is not a pass.
	env, c, _ = selfCheckEnvFor(t, `exit 0`)
	err = c.Run(context.Background(), env)
	require.ErrorContains(t, err, "reported no result")

	// A crash with no output.
	env, c, _ = selfCheckEnvFor(t, `kill -9 $$`)
	require.Error(t, c.Run(context.Background(), env))
}

func TestSelfCheckPassesNoAdminDSNToTheChild(t *testing.T) {
	// The child reports whether the admin DSN reached it.
	env, c, _ := selfCheckEnvFor(t, `if [ -n "$PGURL$ELITEA_UPGRADE_ADMIN_DATABASE_URL" ]; then echo '{"check":"admin","ok":false,"detail":"leak"}'; else echo '{"check":"admin","ok":true}'; fi`)
	c.environ = func() []string {
		return []string{"PGURL=postgres://root:x@db/postgres", "ELITEA_UPGRADE_ADMIN_DATABASE_URL=postgres://root:x@db/postgres", "DATABASE_URL=postgres://u@db/app"}
	}
	require.NoError(t, c.Run(context.Background(), env))
}

func TestSelfCheckStopsWithTheContext(t *testing.T) {
	env, c, _ := selfCheckEnvFor(t, `sleep 30`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, c.Run(ctx, env))
}
