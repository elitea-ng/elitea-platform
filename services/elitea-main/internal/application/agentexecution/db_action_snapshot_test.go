package agentexecution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

type stubDBRuleLoader struct {
	rules map[string]dbaction.FrozenRule
	err   error
	calls int
}

func (l *stubDBRuleLoader) LoadFrozenRule(_ context.Context, projectID objectids.ProjectID, _ objectids.UserID, ruleName string) (dbaction.FrozenRule, error) {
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
		ID:              objectids.ObjectIDFromTestNumber(10),
		ProjectID:       objectids.ProjectIDFromTestNumber(uint64(projectID)),
		Revision:        2,
		SchemaVersion:   dbaction.RuleSchema,
		Name:            name,
		ConfigurationID: objectids.ConfigurationIDFromTestNumber(5),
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
			"id":         "00000000-0000-0000-0000-000000000031",
			"version_id": "00000000-0000-0000-0000-000000000041",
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
	err := svc.attachFrozenDBActionSnapshot(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), buildInput(dbYAML))
	require.ErrorIs(t, err, ErrUnsupportedCurrentAgentStart)

	// Non-DB pipeline does zero queries even with nil loader.
	err = svc.attachFrozenDBActionSnapshot(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), buildInput("nodes:\n  - id: s\n    type: state_modifier\n"))
	require.NoError(t, err)

	// Attaches verified db_action_snapshot when loader succeeds.
	loader := &stubDBRuleLoader{
		rules: map[string]dbaction.FrozenRule{
			"warehouse.read": makeTestDBRule(7, "warehouse.read", "postgres", "read", ""),
		},
	}
	svc.WithDBActionRules(loader)
	inp := buildInput(dbYAML)
	require.NoError(t, svc.attachFrozenDBActionSnapshot(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), inp))
	require.Equal(t, 1, loader.calls)

	var app map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(inp.Application, &app))
	var vd map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(app["version_details"], &vd))
	var snap dbaction.FrozenSnapshot
	require.NoError(t, json.Unmarshal(vd["db_action_snapshot"], &snap))
	require.NoError(t, snap.Verify(objectids.ProjectIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)))
	require.Len(t, snap.Rules, 1)
	require.Equal(t, "warehouse.read", snap.Rules[0].Name)

	// Dialect mismatch fails closed with typed pipelinelimits refusal.
	loader.rules["warehouse.read"] = makeTestDBRule(7, "warehouse.read", "mysql", "read", "")
	err = svc.attachFrozenDBActionSnapshot(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), buildInput(dbYAML))
	require.Error(t, err)
	require.NotNil(t, pipelinelimits.Refusal(err))

	// Unauthorized actor fails closed.
	loader.err = errors.New("forbidden")
	err = svc.attachFrozenDBActionSnapshot(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), buildInput(dbYAML))
	require.ErrorIs(t, err, ErrUnsupportedCurrentAgentStart)

	// SEC-01: Pre-existing db_action_snapshot is stripped defensively even when
	// the pipeline has no DB nodes or is not a pipeline.
	staleVD, err := json.Marshal(map[string]any{
		"agent_type":         "pipeline",
		"instructions":       "nodes:\n  - id: s\n    type: state_modifier\n",
		"db_action_snapshot": map[string]any{"schema_version": "elitea.runtime.db-action-snapshot.v1", "rules": []any{}},
	})
	require.NoError(t, err)
	staleApp, err := json.Marshal(map[string]any{
		"id":              "00000000-0000-0000-0000-000000000031",
		"version_id":      "00000000-0000-0000-0000-000000000041",
		"version_details": json.RawMessage(staleVD),
	})
	require.NoError(t, err)
	staleInput := &runtimev1.AgentExecutionInputV1{Application: staleApp}
	require.NoError(t, svc.attachFrozenDBActionSnapshot(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), staleInput))
	require.NotContains(t, string(staleInput.Application), "db_action_snapshot")
}

func TestFanoutWakeAdmitterReverifiesDBActionSnapshotAndRefusesRevokedRule(t *testing.T) {
	dbWriteYAML := `state:
  x: {type: str}
  out: {type: dict}
entry_point: w
nodes:
  - id: w
    type: db
    operation: warehouse.write
    mode: write
    statements:
      - sql: "INSERT INTO t(x) VALUES ($1)"
        params:
          - from: x
            type: text
    result:
      mode: affected_counts
    input: [x]
    output: [out]
    transition: END
`
	staleSnap := dbaction.FrozenSnapshot{
		SchemaVersion: "elitea.runtime.db-action-snapshot.v1",
		ProjectID:     objectids.ProjectIDFromTestNumber(7),
		ApplicationID: "31",
		VersionID:     "41",
		Rules:         []dbaction.FrozenRule{makeTestDBRule(7, "warehouse.write", "postgres", "write", "elitea_effects")},
	}
	vdBytes, err := json.Marshal(map[string]any{
		"agent_type":         "pipeline",
		"instructions":       dbWriteYAML,
		"db_action_snapshot": staleSnap,
	})
	require.NoError(t, err)
	appBytes, err := json.Marshal(map[string]any{
		"id":              "00000000-0000-0000-0000-000000000031",
		"version_id":      "00000000-0000-0000-0000-000000000041",
		"version_details": json.RawMessage(vdBytes),
	})
	require.NoError(t, err)

	makeTarget := func() FanoutWakeTarget {
		target := wakeTestTarget(t, func(in *runtimev1.AgentExecutionInputV1) {
			in.Application = appBytes
		})
		target.Turn.ProjectID = objectids.ProjectIDFromTestNumber(7)
		target.Turn.ActorUserID = objectids.UserIDFromTestNumber(11)
		raw, marshalErr := proto.Marshal(&runtimev1.AgentExecutionInputV1{
			SchemaRevision:      agentInputSchemaRevision,
			ExecutionGeneration: proto.String(target.Turn.ExecutionGeneration),
			ConversationId:      proto.String(target.Turn.ConversationUUID),
			ThreadId:            proto.String(target.Turn.ThreadID),
			Application:         appBytes,
			Meta:                []byte(`{}`),
		})
		require.NoError(t, marshalErr)
		sum := sha256.Sum256(raw)
		target.FrozenInput = raw
		target.FrozenInputDigest = sum[:]
		return target
	}

	// Case 1: DB rule disabled/revoked while parked -> Sweep fails wake with
	// FanoutWakeFailureGovernedCredential and never submits.
	revokedLoader := &stubDBRuleLoader{err: errors.New("rule disabled")}
	store := &fakeWakeStore{targets: []FanoutWakeTarget{makeTarget()}}
	submitter := &fakeWakeSubmitter{}
	admitter, err := NewFanoutWakeAdmitter(store, submitter, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	admitter.WithDBActionRules(revokedLoader)
	created, err := admitter.Sweep(t.Context())
	require.NoError(t, err)
	require.Equal(t, 0, created)
	require.Empty(t, submitter.requests)
	require.Equal(t, []string{FanoutWakeFailureGovernedCredential}, store.failed)

	// Case 2: DB rule downgraded from write -> read while parked -> Sweep fails
	// wake with FanoutWakeFailureAdmission and never submits.
	downgradedLoader := &stubDBRuleLoader{
		rules: map[string]dbaction.FrozenRule{
			"warehouse.write": makeTestDBRule(7, "warehouse.write", "postgres", "read", ""),
		},
	}
	store2 := &fakeWakeStore{targets: []FanoutWakeTarget{makeTarget()}}
	submitter2 := &fakeWakeSubmitter{}
	admitter2, err := NewFanoutWakeAdmitter(store2, submitter2, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	admitter2.WithDBActionRules(downgradedLoader)
	created, err = admitter2.Sweep(t.Context())
	require.NoError(t, err)
	require.Equal(t, 0, created)
	require.Empty(t, submitter2.requests)
	require.Equal(t, []string{FanoutWakeFailureAdmission}, store2.failed)
}

func TestStaticContinuationReverifiesDBActionSnapshotAndRefusesRevokedRule(t *testing.T) {
	pause, original := staticInputFixture(t)
	dbWriteYAML := `state:
  x: {type: str}
  out: {type: dict}
entry_point: w
nodes:
  - id: w
    type: db
    operation: warehouse.write
    mode: write
    statements:
      - sql: "INSERT INTO t(x) VALUES ($1)"
        params:
          - from: x
            type: text
    result:
      mode: affected_counts
    input: [x]
    output: [out]
    transition: END
`
	staleSnap := dbaction.FrozenSnapshot{
		SchemaVersion: "elitea.runtime.db-action-snapshot.v1",
		ProjectID:     objectids.ProjectIDFromTestNumber(7),
		ApplicationID: "31",
		VersionID:     "41",
		Rules:         []dbaction.FrozenRule{makeTestDBRule(7, "warehouse.write", "postgres", "write", "elitea_effects")},
	}
	vdBytes, err := json.Marshal(map[string]any{
		"agent_type":         "pipeline",
		"instructions":       dbWriteYAML,
		"llm_settings":       map[string]any{"integration_uid": "uid-1", "model_name": "gpt-4o"},
		"db_action_snapshot": staleSnap,
	})
	require.NoError(t, err)
	appBytes, err := json.Marshal(map[string]any{
		"id":              "00000000-0000-0000-0000-000000000031",
		"version_id":      "00000000-0000-0000-0000-000000000041",
		"version_details": json.RawMessage(vdBytes),
	})
	require.NoError(t, err)
	original.Application = appBytes

	resolver := pipelineHITLResolver([]string{"approve"})
	resolver.target.ApplicationID = objectids.ApplicationIDFromTestNumber(31)
	resolver.target.ApplicationVersionID = objectids.ApplicationVersionIDFromTestNumber(41)
	resolver.target.VersionDetails = vdBytes
	target := CurrentContinuationTarget{
		ContinuationKind:    CurrentContinuationStatic,
		Kind:                CurrentRegenerationApplication,
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(21),
		QuestionID:          "ee92ccbd-3312-4c72-b20b-fddf224e7c0e",
		UserInput:           "original task",
		ThreadID:            original.GetThreadId(),
		ExecutionGeneration: original.GetExecutionGeneration(),
		PipelineStaticPause: pause,
	}
	request := CurrentContinuationRequest{
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		ActorUserID:       objectids.UserIDFromTestNumber(11),
		ConversationUUID:  original.GetConversationId(),
		ResponseMessageID: "30e0913e-10d4-43db-b8d0-c7b79480935a",
		Kind:              CurrentContinuationStatic,
		StaticPauseID:     pause.Proof.PauseID,
		StaticInputText:   "approve",
	}

	svc, err := NewCurrentApplicationStartService(
		resolver, resolver, resolver, resolver,
		&currentAgentGuardrailStub{}, &currentApplicationVersionFreezerStub{},
		&currentApplicationAdmissionStub{},
	)
	require.NoError(t, err)

	// Rule disabled while parked -> static HITL / tool resume must refuse.
	svc.WithDBActionRules(&stubDBRuleLoader{err: errors.New("rule disabled")})
	_, err = svc.authorizeStaticFrozenInput(t.Context(), request, target, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), original)
	require.ErrorIs(t, err, ErrUnsupportedCurrentAgentStart)

	// Rule downgraded write -> read while parked -> static resume must refuse.
	svc.WithDBActionRules(&stubDBRuleLoader{
		rules: map[string]dbaction.FrozenRule{
			"warehouse.write": makeTestDBRule(7, "warehouse.write", "postgres", "read", ""),
		},
	})
	_, err = svc.authorizeStaticFrozenInput(t.Context(), request, target, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), original)
	require.Error(t, err)
	require.NotNil(t, pipelinelimits.Refusal(err))
}
