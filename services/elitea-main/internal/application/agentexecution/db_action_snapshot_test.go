package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

type stubDBRuleLoader struct {
	rules map[string]dbaction.FrozenRule
	err   error
	calls int
}

func (l *stubDBRuleLoader) LoadFrozenRule(_ context.Context, projectID, _ int64, ruleName string) (dbaction.FrozenRule, error) {
	l.calls++
	if l.err != nil {
		return dbaction.FrozenRule{}, l.err
	}
	rule, ok := l.rules[ruleName]
	if !ok {
		return dbaction.FrozenRule{}, dbaction.ErrPolicyDenied
	}
	_ = projectID
	return rule, nil
}

func makeTestDBRule(projectID int64, name, dialect, mode, marker string) dbaction.FrozenRule {
	r := dbaction.Rule{
		ID:              10,
		ProjectID:       projectID,
		Revision:        2,
		SchemaVersion:   dbaction.RuleSchema,
		Name:            name,
		ConfigurationID: 5,
		Dialect:         dialect,
		DatabaseName:    "warehouse",
		Mode:            mode,
		MarkerTable:     marker,
		Enabled:         true,
	}
	return dbaction.FrozenRule{
		Name:            name,
		RuleID:          r.ID,
		Revision:        r.Revision,
		Dialect:         r.Dialect,
		DatabaseName:    r.DatabaseName,
		Mode:            r.Mode,
		MarkerTable:     r.MarkerTable,
		ConfigurationID: r.ConfigurationID,
		SQLConfiguration: map[string]any{
			"host":     "db.example.com",
			"port":     5432,
			"username": "loader",
			"password": "{{secret.db_pw}}",
		},
		PolicyDigest: r.PolicyDigest(),
	}
}

func TestAttachFrozenDBActionSnapshot(t *testing.T) {
	t.Parallel()

	dbYAML := `state:
  run_id: {type: str}
  res: {type: dict}
entry_point: q1
nodes:
  - id: q1
    type: db
    operation: warehouse.read
    mode: read
    statements:
      - sql: SELECT 1 WHERE $1 = $1
        params: [{from: run_id, type: text}]
    result: {mode: rows, max_rows: 100}
    output: [res]
    transition: END
`
	buildInput := func(instructions string) *runtimev1.AgentExecutionInputV1 {
		app, err := json.Marshal(map[string]any{
			"id":         31,
			"version_id": 41,
			"version_details": map[string]any{
				"agent_type":   "pipeline",
				"instructions": instructions,
			},
		})
		require.NoError(t, err)
		return &runtimev1.AgentExecutionInputV1{Application: app}
	}

	// Fails closed when loader is nil.
	svc := &CurrentApplicationStartService{}
	err := svc.attachFrozenDBActionSnapshot(t.Context(), 7, 11, 31, 41, buildInput(dbYAML))
	require.ErrorIs(t, err, ErrUnsupportedCurrentAgentStart)

	// Non-DB pipeline does zero queries even with nil loader.
	err = svc.attachFrozenDBActionSnapshot(t.Context(), 7, 11, 31, 41, buildInput("nodes:\n  - id: s\n    type: state_modifier\n"))
	require.NoError(t, err)

	// Attaches verified db_action_snapshot when loader succeeds.
	loader := &stubDBRuleLoader{
		rules: map[string]dbaction.FrozenRule{
			"warehouse.read": makeTestDBRule(7, "warehouse.read", "postgres", "read", ""),
		},
	}
	svc.WithDBActionRules(loader)
	inp := buildInput(dbYAML)
	require.NoError(t, svc.attachFrozenDBActionSnapshot(t.Context(), 7, 11, 31, 41, inp))
	require.Equal(t, 1, loader.calls)

	var app map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(inp.Application, &app))
	var vd map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(app["version_details"], &vd))
	var snap dbaction.FrozenSnapshot
	require.NoError(t, json.Unmarshal(vd["db_action_snapshot"], &snap))
	require.NoError(t, snap.Verify(7, 31, 41))
	require.Len(t, snap.Rules, 1)
	require.Equal(t, "warehouse.read", snap.Rules[0].Name)

	// Dialect mismatch fails closed with typed pipelinelimits refusal.
	loader.rules["warehouse.read"] = makeTestDBRule(7, "warehouse.read", "mysql", "read", "")
	err = svc.attachFrozenDBActionSnapshot(t.Context(), 7, 11, 31, 41, buildInput(dbYAML))
	require.Error(t, err)
	require.NotNil(t, pipelinelimits.Refusal(err))

	// Unauthorized actor fails closed.
	loader.err = errors.New("forbidden")
	err = svc.attachFrozenDBActionSnapshot(t.Context(), 7, 11, 31, 41, buildInput(dbYAML))
	require.ErrorIs(t, err, ErrUnsupportedCurrentAgentStart)
}
