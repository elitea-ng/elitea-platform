package storage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"google.golang.org/protobuf/proto"
)

func buildValidDBActionSnapshot() dbaction.FrozenSnapshot {
	rule := dbaction.Rule{
		ID: objectids.ObjectIDFromTestNumber(5), ProjectID: objectids.ProjectIDFromTestNumber(1), Revision: 1, Name: "warehouse.read",
		ConfigurationID: objectids.ConfigurationIDFromTestNumber(12), Dialect: dbaction.DialectPostgres, DatabaseName: "analytics",
		Mode: dbaction.ModeRead, Enabled: true,
	}
	rule.Normalize()

	frozen := dbaction.FrozenRule{
		Name:            rule.Name,
		RuleID:          rule.ID,
		Revision:        rule.Revision,
		Dialect:         rule.Dialect,
		DatabaseName:    rule.DatabaseName,
		Mode:            rule.Mode,
		ConfigurationID: rule.ConfigurationID,
		SQLConfiguration: map[string]any{
			configurationapp.CurrentFrozenConfigurationMarker: true,
			"configuration_uuid":                              "60000000-0000-4000-8000-000000000721",
			"configuration_project_id":                        objectids.ProjectIDFromTestNumber(1).String(),
			"configuration_type":                              "sql",
			"host":                                            "warehouse.example.com",
			"port":                                            5432,
			"username":                                        "etl_ro",
			"password":                                        "{{secret.WH_PASS}}",
		},
		PolicyDigest: rule.PolicyDigest(),
	}
	snapshot := dbaction.FrozenSnapshot{
		SchemaVersion: dbaction.SnapshotSchema,
		ProjectID:     objectids.ProjectIDFromTestNumber(1),
		ApplicationID: objectids.ApplicationIDFromTestNumber(31).String(),
		VersionID:     objectids.ApplicationVersionIDFromTestNumber(41).String(),
		Rules:         []dbaction.FrozenRule{frozen},
	}
	snapshot.Rules[0].BindingDigest = dbaction.FrozenRuleBindingDigest(snapshot, snapshot.Rules[0])
	return snapshot
}

func marshalAgentExecutionWithDBSnapshot(t *testing.T, appID, versionID int64, snap any) []byte {
	t.Helper()
	applicationJSON, err := json.Marshal(map[string]any{
		"id":         objectids.ApplicationIDFromTestNumber(uint64(appID)).String(),
		"version_id": objectids.ApplicationVersionIDFromTestNumber(uint64(versionID)).String(),
		"version_details": map[string]any{
			"id":                 objectids.ApplicationVersionIDFromTestNumber(uint64(versionID)).String(),
			"agent_type":         "pipeline",
			"tools":              []any{},
			"db_action_snapshot": snap,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	requestBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(&runtimev1.AgentExecutionInputV1{
		SchemaRevision:         "elitea.runtime.agent-execution-input.v1",
		Llm:                    []byte(`{"kwargs":{}}`),
		ChatHistory:            []byte(`[]`),
		UserInput:              []byte(`"run"`),
		Tools:                  []byte(`[]`),
		Application:            applicationJSON,
		InternalTools:          []byte(`[]`),
		McpTokens:              []byte(`{}`),
		IgnoredMcpServers:      []byte(`[]`),
		UserDeclinedMcpServers: []byte(`[]`),
		HitlDecisions:          []byte(`[]`),
		Meta:                   []byte(`{}`),
		ContextSettings:        []byte(`{}`),
		InvokedSkills:          []byte(`[]`),
		AppliedSkills:          []byte(`[]`),
		AttachedSkills:         []byte(`[]`),
		InputAttachments:       []byte(`[]`),
		ParallelReconcile:      []byte(`null`),
		ParallelTerminalErrors: []byte(`[]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return requestBytes
}

func TestCurrentConfigurationsMaterializerUnsecretsDBActionSnapshot(t *testing.T) {
	t.Parallel()

	const sentinelPassword = "claimed-worker-only-sql-password"
	unsecreter := &currentMaterializationUnsecreterStub{values: map[objectids.ProjectID]map[string]string{
		objectids.ProjectIDFromTestNumber(1): {"WH_PASS": sentinelPassword},
		objectids.ProjectIDFromTestNumber(2): {"FOREIGN_SECRET": "do-not-leak"},
	}}
	materializer := newCurrentConfigurationsMaterializerForTest(t, unsecreter)

	snapshot := buildValidDBActionSnapshot()
	requestBytes := marshalAgentExecutionWithDBSnapshot(t, 31, 41, snapshot)

	materialized, err := materializer.MaterializeContent(context.Background(), ContentAuthorization{
		CapabilityID:      executiondomain.AgentApplicationCapability,
		ResourceProjectID: "00000000-0000-0000-0000-000000000001",
		ActorID:           "00000000-0000-0000-0000-000000000007",
		SemanticRole:      executiondomain.AgentExecutionRequestRole,
	}, requestBytes, 1<<20)
	if err != nil {
		t.Fatalf("MaterializeContent: %v", err)
	}
	// Verify only project 1 was unsecreted and ONLY the password key was passed.
	if len(unsecreter.inputs) != 1 || len(unsecreter.inputs[0]) != 1 {
		t.Fatalf("unsecreter inputs = %#v, want single map with password key only", unsecreter.inputs)
	}
	if _, hasPass := unsecreter.inputs[0]["password"]; !hasPass {
		t.Fatalf("unsecreter input missing password key: %#v", unsecreter.inputs[0])
	}

	var decoded runtimev1.AgentExecutionInputV1
	if err := proto.Unmarshal(materialized, &decoded); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(decoded.Application), configurationapp.CurrentFrozenConfigurationMarker) {
		t.Fatal("materialized payload still contains CurrentFrozenConfigurationMarker")
	}
	var app map[string]any
	if err := json.Unmarshal(decoded.Application, &app); err != nil {
		t.Fatal(err)
	}
	details := app["version_details"].(map[string]any)
	snapMap := details["db_action_snapshot"].(map[string]any)
	rules := snapMap["rules"].([]any)
	sqlCfg := rules[0].(map[string]any)["sql_configuration"].(map[string]any)
	cred, err := dbaction.ParseMaterializedSQLCredential(dbaction.DialectPostgres, sqlCfg)
	if err != nil {
		t.Fatalf("ParseMaterializedSQLCredential: %v", err)
	}
	defer cred.Zero()
	if cred.Password() != sentinelPassword || cred.Host != "warehouse.example.com" || cred.Port != 5432 {
		t.Fatalf("unexpected materialized credential: host=%s port=%d", cred.Host, cred.Port)
	}

	// Negative hardening cases (SEC-5E2-01, SEC-5E2-02, SEC-5E2-04):
	for _, tc := range []struct {
		name   string
		mutate func(*dbaction.FrozenSnapshot)
	}{
		{"missing binding_digest", func(s *dbaction.FrozenSnapshot) { s.Rules[0].BindingDigest = "" }},
		{"tampered policy_digest", func(s *dbaction.FrozenSnapshot) { s.Rules[0].PolicyDigest = strings.Repeat("0", 64) }},
		{"tampered mode read->write", func(s *dbaction.FrozenSnapshot) {
			s.Rules[0].Mode = dbaction.ModeWrite
			s.Rules[0].MarkerTable = dbaction.DefaultMarkerTable
		}},
		{"wrong snapshot project_id", func(s *dbaction.FrozenSnapshot) { s.ProjectID = objectids.ProjectIDFromTestNumber(2) }},
		{"wrong snapshot application_id", func(s *dbaction.FrozenSnapshot) { s.ApplicationID = "99" }},
		{"wrong snapshot version_id", func(s *dbaction.FrozenSnapshot) { s.VersionID = "99" }},
		{"foreign sql_configuration project_id", func(s *dbaction.FrozenSnapshot) {
			s.Rules[0].SQLConfiguration["configuration_project_id"] = int32(2)
		}},
		{"missing frozen marker", func(s *dbaction.FrozenSnapshot) {
			delete(s.Rules[0].SQLConfiguration, configurationapp.CurrentFrozenConfigurationMarker)
		}},
		{"wrong configuration_type", func(s *dbaction.FrozenSnapshot) {
			s.Rules[0].SQLConfiguration["configuration_type"] = "openapi"
		}},
		{"nested foreign config map in extra key", func(s *dbaction.FrozenSnapshot) {
			s.Rules[0].SQLConfiguration["nested"] = map[string]any{
				configurationapp.CurrentFrozenConfigurationMarker: true,
				"configuration_uuid":                              "foreign-uuid",
				"configuration_project_id":                        int32(2),
				"configuration_type":                              "sql",
				"leak":                                            "{{secret.FOREIGN_SECRET}}",
			}
		}},
		{"unsealed plaintext password in snapshot", func(s *dbaction.FrozenSnapshot) {
			s.Rules[0].SQLConfiguration["password"] = "raw-plaintext-password"
		}},
		{"secret placeholder in username", func(s *dbaction.FrozenSnapshot) {
			s.Rules[0].SQLConfiguration["username"] = "{{secret.WH_PASS}}"
		}},
		{"unresolved secret in password", func(s *dbaction.FrozenSnapshot) {
			s.Rules[0].SQLConfiguration["password"] = "{{secret.MISSING}}"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badSnap := buildValidDBActionSnapshot()
			tc.mutate(&badSnap)
			reqBytes := marshalAgentExecutionWithDBSnapshot(t, 31, 41, badSnap)
			if _, err := materializer.MaterializeContent(context.Background(), ContentAuthorization{
				CapabilityID: executiondomain.AgentApplicationCapability, ResourceProjectID: "00000000-0000-0000-0000-000000000001", ActorID: "00000000-0000-0000-0000-000000000007", SemanticRole: executiondomain.AgentExecutionRequestRole,
			}, reqBytes, 1<<20); err == nil {
				t.Fatalf("expected MaterializeContent refusal for %s", tc.name)
			}
		})
	}
}

func TestFreezeHTTPChildVersionStripsPreExistingDBActionSnapshot(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(map[string]any{
		"agent_type":         "pipeline",
		"instructions":       "entry_point: a\nnodes:\n  - id: a\n    type: llm\n    transition: END\n",
		"db_action_snapshot": buildValidDBActionSnapshot(),
	})
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := FreezeHTTPChildVersion(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), raw)
	if err != nil {
		t.Fatalf("FreezeHTTPChildVersion: %v", err)
	}
	if strings.Contains(string(frozen), "db_action_snapshot") {
		t.Fatalf("FreezeHTTPChildVersion kept pre-existing db_action_snapshot: %s", frozen)
	}
}

type stubDBActionRuleLoader struct {
	rules map[string]dbaction.FrozenRule
	err   error
	calls int
}

func (l *stubDBActionRuleLoader) LoadFrozenRule(_ context.Context, projectID objectids.ProjectID, actorID objectids.UserID, ruleName string) (dbaction.FrozenRule, error) {
	l.calls++
	if l.err != nil {
		return dbaction.FrozenRule{}, l.err
	}
	rule, ok := l.rules[ruleName]
	if !ok {
		return dbaction.FrozenRule{}, dbaction.ErrPolicyDenied
	}
	if projectID != objectids.ProjectIDFromTestNumber(1) || actorID != objectids.UserIDFromTestNumber(7) {
		return dbaction.FrozenRule{}, dbaction.ErrPolicyDenied
	}
	return rule, nil
}

func TestCurrentConfigurationsMaterializerApplicationVersionDBSnapshot(t *testing.T) {
	t.Parallel()
	const sentinelPassword = "child-pipeline-only-sql-password"
	unsecreter := &currentMaterializationUnsecreterStub{values: map[objectids.ProjectID]map[string]string{
		objectids.ProjectIDFromTestNumber(1): {"WH_PASS": sentinelPassword},
		objectids.ProjectIDFromTestNumber(2): {"FOREIGN_SECRET": "must-never-leak"},
	}}
	materializer := newCurrentConfigurationsMaterializerForTest(t, unsecreter)

	snapshot := buildValidDBActionSnapshot()
	source, err := json.Marshal(map[string]any{
		"id":                 objectids.ApplicationVersionIDFromTestNumber(41).String(),
		"agent_type":         "pipeline",
		"tools":              []any{},
		"db_action_snapshot": snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}

	materialized, err := materializer.MaterializeCurrentApplicationVersion(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), source)
	if err != nil {
		t.Fatalf("MaterializeCurrentApplicationVersion: %v", err)
	}
	if strings.Contains(string(materialized), configurationapp.CurrentFrozenConfigurationMarker) {
		t.Fatal("materialized child version retained CurrentFrozenConfigurationMarker")
	}
	if !strings.Contains(string(materialized), sentinelPassword) {
		t.Fatal("materialized child version did not unsecret password")
	}
	if len(unsecreter.inputs) != 1 || len(unsecreter.inputs[0]) != 1 {
		t.Fatalf("expected single password-only unsecret call, got %#v", unsecreter.inputs)
	}

	// Foreign project, mismatched appID/versionID, and tampered snapshot fail closed.
	if _, err := materializer.MaterializeCurrentApplicationVersion(context.Background(), objectids.ProjectIDFromTestNumber(2), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), source); err == nil {
		t.Fatal("foreign project child DB snapshot was materialized")
	}
	if _, err := materializer.MaterializeCurrentApplicationVersion(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(99), objectids.ApplicationVersionIDFromTestNumber(41), source); err == nil {
		t.Fatal("mismatched applicationID child DB snapshot was materialized")
	}
	if _, err := materializer.MaterializeCurrentApplicationVersion(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(99), source); err == nil {
		t.Fatal("mismatched versionID child DB snapshot was materialized")
	}
}

func TestRuntimeApplicationVersionServiceSavedChildDBSnapshotFreezeAndNoSecretCapture(t *testing.T) {
	t.Parallel()
	const sentinelPassword = "saved-child-live-warehouse-password"
	const childDBYAML = `state:
  run_id: {type: str}
  out: {type: dict}
entry_point: q1
nodes:
  - id: q1
    type: db
    operation: warehouse.read
    mode: read
    statements:
      - sql: "SELECT 1 WHERE $1 = $1"
        params: [{from: run_id, type: text}]
    result: {mode: rows}
    output: [out]
    transition: END
`
	validSnap := buildValidDBActionSnapshot()
	forgedDoc, err := json.Marshal(map[string]any{
		"id":                   objectids.ApplicationVersionIDFromTestNumber(41).String(),
		"agent_type":           "pipeline",
		"instructions":         childDBYAML,
		"tools":                []any{},
		"db_action_snapshot":   map[string]any{"forged": "caller"},
		"http_action_snapshot": map[string]any{"forged": "http"},
	})
	if err != nil {
		t.Fatal(err)
	}

	unsecreter := &currentMaterializationUnsecreterStub{values: map[objectids.ProjectID]map[string]string{
		objectids.ProjectIDFromTestNumber(1): {"WH_PASS": sentinelPassword},
	}}
	materializer := newCurrentConfigurationsMaterializerForTest(t, unsecreter)

	var capturedFrozen []byte
	var capturedDigest string
	capture := captureFunc(func(_ context.Context, _ ContentClaim, app objectids.ApplicationID, ver objectids.ApplicationVersionID, digest string, frozen, _ json.RawMessage) error {
		if app != objectids.ApplicationIDFromTestNumber(31) || ver != objectids.ApplicationVersionIDFromTestNumber(41) {
			t.Fatalf("unexpected capture ids (%s, %s)", app, ver)
		}
		capturedDigest = digest
		capturedFrozen = append([]byte(nil), frozen...)
		return nil
	})
	loader := &stubDBActionRuleLoader{rules: map[string]dbaction.FrozenRule{
		"warehouse.read": validSnap.Rules[0],
	}}

	makeService := func(projectID objectids.ProjectID, actorID string, rules dbaction.RuleLoader, withCapture bool) *RuntimeApplicationVersionService {
		t.Helper()
		svc, err := NewRuntimeApplicationVersionService(
			agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
				return RuntimeContextAuthorization{ResourceProjectID: projectID, ActorID: actorID}, nil
			}),
			currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
				return CurrentApplicationVersionRecord{ApplicationID: objectids.ApplicationIDFromTestNumber(31), VersionID: objectids.ApplicationVersionIDFromTestNumber(41), VersionDetails: forgedDoc}, nil
			}),
			currentApplicationVersionFreezerFunc(func(_ context.Context, _ agentexecutionapp.CurrentApplicationVersionFreezeRequest) (json.RawMessage, error) {
				return append(json.RawMessage(nil), forgedDoc...), nil
			}),
			materializer,
		)
		if err != nil {
			t.Fatal(err)
		}
		if withCapture {
			svc.WithFrozenSavedChildVersionCapture(capture)
		}
		if rules != nil {
			svc.WithDBActionRules(rules)
		}
		return svc
	}

	// 1. Authorized saved child with capture enabled: forged snapshots stripped BEFORE
	//    digest & capture, captured bytes are strictly pre-secret and db_action_snapshot-free,
	//    then db_action_snapshot is frozen and materialized for the claimed Worker.
	svc := makeService(objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7).String(), loader, true)
	result, err := svc.Resolve(context.Background(), ContentClaim{ExecutionID: "0123456789abcdef0123456789abcdef", Generation: 1}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41))
	if err != nil {
		t.Fatalf("Resolve saved child DB pipeline: %v", err)
	}
	if len(capturedFrozen) == 0 || capturedDigest != result.FrozenDefinitionSHA256 {
		t.Fatalf("captured digest %q != returned %q", capturedDigest, result.FrozenDefinitionSHA256)
	}
	for _, forbidden := range []string{"db_action_snapshot", "http_action_snapshot", "forged", "WH_PASS", sentinelPassword} {
		if strings.Contains(string(capturedFrozen), forbidden) {
			t.Fatalf("captured saved-child bytes leaked %q: %s", forbidden, capturedFrozen)
		}
	}
	if !strings.Contains(string(result.VersionDetails), `"db_action_snapshot"`) || !strings.Contains(string(result.VersionDetails), sentinelPassword) {
		t.Fatalf("returned child version missing materialized db_action_snapshot")
	}
	if strings.Contains(string(result.VersionDetails), "forged") {
		t.Fatalf("forged snapshot survived Resolve")
	}

	// 2. Without WithDBActionRules, a saved child pipeline with DB nodes fails closed.
	if _, err := makeService(objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7).String(), nil, true).Resolve(context.Background(), ContentClaim{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)); err == nil {
		t.Fatal("expected fail-closed refusal when DBActionRules is nil")
	}

	// 3. Unauthorized actor / foreign project rule load fails closed.
	if _, err := makeService(objectids.ProjectIDFromTestNumber(2), objectids.UserIDFromTestNumber(7).String(), loader, true).Resolve(context.Background(), ContentClaim{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)); err == nil {
		t.Fatal("expected fail-closed refusal for foreign project")
	}
	if _, err := makeService(objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(99).String(), loader, true).Resolve(context.Background(), ContentClaim{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)); err == nil {
		t.Fatal("expected fail-closed refusal for unauthorized actor")
	}
}

type captureFunc func(context.Context, ContentClaim, objectids.ApplicationID, objectids.ApplicationVersionID, string, json.RawMessage, json.RawMessage) error

func (f captureFunc) CaptureFrozenSavedChildVersion(ctx context.Context, claim ContentClaim, app objectids.ApplicationID, ver objectids.ApplicationVersionID, digest string, frozen, source json.RawMessage) error {
	return f(ctx, claim, app, ver, digest, frozen, source)
}
