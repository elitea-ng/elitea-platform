package main

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// The default chart has no agent-state database. The conversion must not refuse
// after the copy and the migrations for that: there are no worker sessions to
// delete, and the log says what to do when the worker has a database of its own.
func TestNoAgentStateDatabaseIsAWarningNotARefusal(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	c := &converter{lookup: func(string) (string, bool) { return "", false }}
	env := upgrade.Env{Run: upgrade.Run{Databases: []upgrade.Database{{Name: "elitea", Role: upgrade.RoleMain}}}, Log: log}

	pool, closeAgent, err := c.agentSessions(context.Background(), env, upgrade.OnCopy, log)
	require.NoError(t, err)
	require.Nil(t, pool)
	closeAgent()
	require.Contains(t, buf.String(), upgrade.EnvAgentStateURL)
	require.Contains(t, buf.String(), `"level":"WARN"`)
}
