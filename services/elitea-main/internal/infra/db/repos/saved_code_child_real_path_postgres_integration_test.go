package repos

// Real-PostgreSQL evidence on Main's production registration path for a Code
// node inside a saved pipeline (W3-2b).
//
// Boundary crossed: the production CodeIntentRepository configuration (as in
// code_registration_real_path_postgres_integration_test.go: the shared store,
// checkRecoveryPermission over seeded RBAC, the captured root source and
// CodeDefinitionSourceAdapter), the real captures written by Main's own
// producer (CaptureFrozenSavedChildVersion, the method the nested version
// route calls when the Worker resolves a saved version under its claim), and
// the real visit and intent statements. Only the Worker side is played by the
// test: it sends the visit and intent requests the Worker sends for a Code
// node of a saved pipeline. Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	httpapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	code "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/codesandbox"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
)

var (
	savedChildApplication = objectids.ApplicationIDFromTestNumber(23)
	savedChildVersion     = objectids.ApplicationVersionIDFromTestNumber(29)
	otherChildApplication = objectids.ApplicationIDFromTestNumber(31)
	otherChildVersion     = objectids.ApplicationVersionIDFromTestNumber(37)
	// An application the root selects but Main never captured.
	uncapturedApplication = objectids.ApplicationIDFromTestNumber(41)
	uncapturedVersion     = objectids.ApplicationVersionIDFromTestNumber(43)
)

const (
	// The root pipeline: Agent nodes run saved pipelines at the root
	// (run_saved and run_again, the same saved pipeline twice), as a Map
	// worker (map_saved) and as Parallel branches (branch_saved, branch_other).
	savedChildRootInstructions = "entry_point: run_saved\nstate:\n  entity: str\n  out: str\n  rows: list\n  mapped: list\n  joined: list\nnodes:\n" +
		"  - id: run_saved\n    type: agent\n    tool: saved_etl\n    transition: run_again\n" +
		"  - id: run_again\n    type: agent\n    tool: saved_etl\n    transition: each\n" +
		"  - id: each\n    type: map\n    worker: map_saved\n    source: rows\n    item: entity\n    index: item_index\n    outputs: [out]\n    destination: mapped\n    max_items: 8\n    max_concurrency: 4\n    reduction: ordered_collection\n    transition: gather\n" +
		"  - id: map_saved\n    type: agent\n    tool: saved_etl\n" +
		"  - id: gather\n    type: parallel\n    branches: [{id: left, node: branch_saved}, {id: right, node: branch_other}]\n    max_concurrency: 2\n    wait: all\n    output: [joined]\n    transition: run_uncaptured\n" +
		"  - id: branch_saved\n    type: agent\n    tool: saved_etl\n" +
		"  - id: branch_other\n    type: agent\n    tool: other_etl\n" +
		"  - id: run_uncaptured\n    type: agent\n    tool: uncaptured_etl\n    transition: END\n"
	// The saved pipeline (23, 29): validate (Code) → route_quality (Router)
	// → normalize (Code), the ETL silver_partition shape.
	savedChildInstructions = "entry_point: validate\nstate:\n  entity: str\n  out: str\nnodes:\n" +
		"  - id: validate\n    type: code\n    language: python\n    code: '1'\n    input: [entity]\n    output: [out]\n    transition: route_quality\n" +
		"  - id: route_quality\n    type: router\n    condition: out\n    routes: [normalize]\n    default_output: END\n" +
		"  - id: normalize\n    type: code\n    language: python\n    code: '2'\n    input: [out]\n    output: [out]\n    transition: END\n"
	// The other saved pipeline (31, 37): one Code node only it declares.
	otherChildInstructions = "entry_point: shape\nstate:\n  entity: str\n  out: str\nnodes:\n" +
		"  - id: shape\n    type: code\n    language: python\n    code: '3'\n    input: [entity]\n    output: [out]\n    transition: END\n"
	savedChildCodeCfg = `{"id":"validate","type":"code","language":"python","code":{"type":"fixed","value":"1"},"input":["entity"],"output":["out"],"structured_output":false,"debug":false,"transition":"route_quality"}`
	otherChildCodeCfg = `{"id":"shape","type":"code","language":"python","code":{"type":"fixed","value":"3"},"input":["entity"],"output":["out"],"structured_output":false,"debug":false,"transition":"END"}`
)

// savedChildRootTools is the root version's tool list: each Agent node's
// alias selects a saved pipeline application at its version.
func savedChildRootTools() []map[string]any {
	tool := func(alias string, application objectids.ApplicationID, version objectids.ApplicationVersionID) map[string]any {
		return map[string]any{"type": "application", "toolkit_name": alias, "settings": map[string]any{"application_id": application, "application_version_id": version}}
	}
	return []map[string]any{
		tool("saved_etl", savedChildApplication, savedChildVersion),
		tool("other_etl", otherChildApplication, otherChildVersion),
		tool("uncaptured_etl", uncapturedApplication, uncapturedVersion),
	}
}

// savedChildWorld is a running root whose Agent nodes run the saved
// pipelines (23, 29) and (31, 37), each captured by Main at freeze.
type savedChildWorld struct {
	*realPathWorld
	project     objectids.ProjectID
	digest      string
	otherDigest string
}

func newSavedChildWorld(t *testing.T) *savedChildWorld {
	t.Helper()
	r := newRealPathWorldWithVersion(t, effectsParent, effectsClaim2, 3, savedChildRootInstructions, savedChildRootTools())
	var project objectids.ProjectID
	if err := r.w.pool.QueryRow(t.Context(), `SELECT resource_project_id FROM elitea_runtime.execution_jobs WHERE execution_id=$1`, effectsParent).Scan(&project); err != nil {
		t.Fatal(err)
	}
	world := &savedChildWorld{realPathWorld: r, project: project}
	world.digest = world.capture(t, world.claim, savedChildApplication, savedChildVersion, savedChildInstructions)
	world.otherDigest = world.capture(t, world.claim, otherChildApplication, otherChildVersion, otherChildInstructions)
	return world
}

// capture runs Main's own freeze producer for one saved version, as the
// nested version route does when the Worker resolves it under claim.
func (s *savedChildWorld) capture(t *testing.T, claim storage.ContentClaim, application objectids.ApplicationID, version objectids.ApplicationVersionID, instructions string) string {
	t.Helper()
	captures, err := NewExecutionChildScopesRepository(s.w.pool, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source, _ := json.Marshal(map[string]any{"instructions": instructions, "agent_type": "pipeline"})
	frozen, _ := json.Marshal(map[string]any{"instructions": instructions, "agent_type": "pipeline", "frozen": true})
	digest := scope.FrozenDefinitionDigest(s.project, application, version, frozen)
	if err := captures.CaptureFrozenSavedChildVersion(t.Context(), claim, application, version, digest, frozen, source); err != nil {
		t.Fatalf("capture: %v", err)
	}
	return digest
}

// rootScope is the owner scope the Worker names for the saved pipeline its
// root Agent node agent runs.
func (s *savedChildWorld) rootScope(agent string) map[string]any {
	return map[string]any{"schema": storage.SavedCodeChildScopeSchema, "application_id": savedChildApplication, "version_id": savedChildVersion, "definition_sha256": s.digest,
		"agent_node_id": agent, "fanout": nil, "parent_thread_id": s.root, "child_thread_id": s.root + "/" + agent, "code_node_id": "validate"}
}

// mapScope is the scope of Map item ordinal of count, whose worker
// map_saved runs the saved pipeline.
func (s *savedChildWorld) mapScope(ordinal, count int) map[string]any {
	parent := fmt.Sprintf("m1:item-%d", ordinal)
	return map[string]any{"schema": storage.SavedCodeChildScopeSchema, "application_id": savedChildApplication, "version_id": savedChildVersion, "definition_sha256": s.digest,
		"agent_node_id": "map_saved", "fanout": map[string]any{"kind": "map_item", "node_id": "each", "ordinal": ordinal, "item_count": count},
		"parent_thread_id": parent, "child_thread_id": parent + "/map_saved", "code_node_id": "validate"}
}

// branchScope is the scope of Parallel branch "left", whose branch_saved
// runs the saved pipeline.
func (s *savedChildWorld) branchScope() map[string]any {
	return map[string]any{"schema": storage.SavedCodeChildScopeSchema, "application_id": savedChildApplication, "version_id": savedChildVersion, "definition_sha256": s.digest,
		"agent_node_id": "branch_saved", "fanout": map[string]any{"kind": "parallel_branch", "node_id": "gather", "ordinal": 0, "item_count": 2},
		"parent_thread_id": "p1:left", "child_thread_id": "p1:left/branch_saved", "code_node_id": "validate"}
}

func marshalScope(t *testing.T, value map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// savedCodeRequest is one Code node of a saved pipeline: its node id, its
// pipeline's instructions and its configuration.
type savedCodeRequest struct{ node, instructions, configuration string }

var (
	validateCode = savedCodeRequest{"validate", savedChildInstructions, savedChildCodeCfg}
	shapeCode    = savedCodeRequest{"shape", otherChildInstructions, otherChildCodeCfg}
)

// codeVisit is the visit request for Code node c on thread, carrying
// childScope, under activation.
func (s *savedChildWorld) codeVisit(t *testing.T, activation int, thread string, c savedCodeRequest, childScope json.RawMessage) (code.VisitRequest, []byte) {
	t.Helper()
	yamlSHA := code.Digest([]byte(c.instructions))
	policy, err := storage.OriginalSavedCodePolicy(c.instructions, yamlSHA, c.node)
	if err != nil {
		t.Fatal(err)
	}
	declaration, err := storage.MatchOriginalSavedCodeConfiguration(policy, c.configuration)
	if err != nil {
		t.Fatal(err)
	}
	prepared := []byte(fmt.Sprintf(`{"revision":1,"language":"python","source":"%s","input":{"entity":"row-%d"},"image_digest":"sha256:%s","policy_revision":"code-v1","timeout_seconds":10}`, map[string]string{"validate": "1", "shape": "3"}[c.node], activation, strings.Repeat("9", 64)))
	return code.VisitRequest{Schema: "elitea.sandbox.original-code-visit-request.v1", ActivationID: fmt.Sprintf("%064x", 0xe000+activation), NodeID: c.node, GraphThread: thread, Step: 1, Attempt: 1,
		NodeDigest: hex.EncodeToString(declaration.ConfigurationDigest[:]), OwningYAMLSHA256: yamlSHA,
		ConfigurationBase64URL: base64.RawURLEncoding.EncodeToString([]byte(c.configuration)), PreWorkspacePreparedBase64URL: base64.RawURLEncoding.EncodeToString(prepared), SavedChildScope: childScope}, prepared
}

// registerValidate registers the visit and then the intent of "validate"
// under scope, as the Worker does before submission; it returns the visit.
func (s *savedChildWorld) registerValidate(ctx context.Context, t *testing.T, activation int, value map[string]any) (code.VisitResponse, error) {
	request, prepared := s.codeVisit(t, activation, value["child_thread_id"].(string), validateCode, marshalScope(t, value))
	visit, err := s.repo.RegisterOriginalCodeVisit(ctx, s.claim, request)
	if err != nil {
		return code.VisitResponse{}, fmt.Errorf("visit: %w", err)
	}
	policy, _ := storage.OriginalSavedCodePolicy(savedChildInstructions, code.Digest([]byte(savedChildInstructions)), "validate")
	declaration, _ := storage.MatchOriginalSavedCodeConfiguration(policy, savedChildCodeCfg)
	metadata, err := storage.MatchCodePrepared(declaration, []byte(savedChildCodeCfg), prepared)
	if err != nil {
		return code.VisitResponse{}, err
	}
	intent := code.IntentRequest{Schema: "elitea.sandbox.original-code-intent-request.v1", OriginalVisit: visit.OriginalVisit, DispatchActivation: fmt.Sprintf("%064x", 0xf000+activation),
		RequestDigest: metadata.Fingerprint, SupervisorAudience: realPathAudience, PreparedBase64URL: base64.RawURLEncoding.EncodeToString(prepared)}
	if _, err := s.repo.RegisterOriginalCodeIntent(ctx, s.claim, intent); err != nil {
		return code.VisitResponse{}, fmt.Errorf("intent: %w", err)
	}
	return visit, nil
}

func refusedRegistration(err error) bool {
	return errors.Is(err, code.ErrRejected) || errors.Is(err, storage.ErrContentUnauthorized)
}

// registrationStage is the step Main's fault line names for err.
func registrationStage(err error) string {
	var labelled *codeRegistrationStage
	if errors.As(err, &labelled) {
		return labelled.stage
	}
	return ""
}

// Q-b1, then D-b1: a Code node inside a saved pipeline that the root's Agent
// node runs (outside any fan-out) registers its visit and intent on Main's
// production path once the visit names its saved-child owner scope. The
// shape the Worker sent before W3-2b (no scope, on the saved pipeline's own
// subgraph thread) stays refused: on 36788446f this test sent only that
// shape and failed with "source: original Code authority denied".
func TestSavedChildCodeAtTheRootRegistersOnTheProductionPathPostgres(t *testing.T) {
	s := newSavedChildWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	unscoped, _ := s.codeVisit(t, 1, s.root+"/run_saved", validateCode, json.RawMessage(`null`))
	if _, err := s.repo.RegisterOriginalCodeVisit(ctx, s.claim, unscoped); !refusedRegistration(err) {
		t.Fatalf("an unscoped saved child's Code visit was %v, want a refusal", err)
	}
	first, err := s.registerValidate(ctx, t, 1, s.rootScope("run_saved"))
	if err != nil {
		t.Fatalf("the saved child's Code was refused: %v", err)
	}
	// B3: the same saved pipeline used twice in one run; each use's thread
	// is bound to its own visit.
	second, err := s.registerValidate(ctx, t, 2, s.rootScope("run_again"))
	if err != nil {
		t.Fatalf("the second use of the saved pipeline was refused: %v", err)
	}
	if first.OriginalVisit.VisitID == second.OriginalVisit.VisitID {
		t.Fatal("two uses of one saved pipeline share a visit")
	}
	crossed := s.rootScope("run_again")
	request, _ := s.codeVisit(t, 3, s.root+"/run_saved", validateCode, marshalScope(t, crossed))
	if _, err := s.repo.RegisterOriginalCodeVisit(ctx, s.claim, request); !refusedRegistration(err) || registrationStage(err) != "saved_child_scope" {
		t.Fatalf("a visit naming the other use's thread was %v, want a saved_child_scope refusal", err)
	}
	// A replay is idempotent: the same visit, no second record.
	again, err := s.registerValidate(ctx, t, 1, s.rootScope("run_saved"))
	if err != nil || again.OriginalVisit != first.OriginalVisit {
		t.Fatalf("the replay did not re-attach to its visit: %v", err)
	}
	if visits, intents := s.count(t, "original_code_visits"), s.count(t, "original_code_intents"); visits != 2 || intents != 2 {
		t.Fatalf("visits=%d intents=%d, want 2 each", visits, intents)
	}
	waitNoAdvisoryLocks(t, s.w)
}

// Depth 2: the saved pipeline as a Map worker and as a Parallel branch of a
// root fan-out node, Code inside it.
func TestSavedChildCodeInAFanoutMemberRegistersOnTheProductionPathPostgres(t *testing.T) {
	s := newSavedChildWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for item := range 4 {
		if _, err := s.registerValidate(ctx, t, 10+item, s.mapScope(item, 4)); err != nil {
			t.Fatalf("Map item %d: %v", item, err)
		}
	}
	if _, err := s.registerValidate(ctx, t, 20, s.branchScope()); err != nil {
		t.Fatalf("Parallel branch: %v", err)
	}
	// The other branch runs the other captured saved pipeline.
	other := s.branchScope()
	other["application_id"], other["version_id"], other["definition_sha256"] = otherChildApplication, otherChildVersion, s.otherDigest
	other["agent_node_id"], other["child_thread_id"], other["parent_thread_id"], other["code_node_id"] = "branch_other", "p1:right/branch_other", "p1:right", "shape"
	other["fanout"] = map[string]any{"kind": "parallel_branch", "node_id": "gather", "ordinal": 1, "item_count": 2}
	request, _ := s.codeVisit(t, 21, "p1:right/branch_other", shapeCode, marshalScope(t, other))
	if _, err := s.repo.RegisterOriginalCodeVisit(ctx, s.claim, request); err != nil {
		t.Fatalf("the other branch: %v", err)
	}
	if visits := s.count(t, "original_code_visits"); visits != 6 {
		t.Fatalf("visits=%d, want 6", visits)
	}
	waitNoAdvisoryLocks(t, s.w)
}

// B2, B3, B4: every field of the scope is bound to Main's own state; anything
// else is refused fail closed, at its named stage, before any visit row.
func TestSavedChildCodeScopeFailsClosedOnTheProductionPathPostgres(t *testing.T) {
	s := newSavedChildWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	with := func(base map[string]any, patch map[string]any) map[string]any {
		out := maps.Clone(base)
		maps.Copy(out, patch)
		return out
	}
	root := s.rootScope("run_saved")
	item := s.mapScope(1, 4)
	// Another run's root thread: the same project, another conversation.
	otherRoot := httpapp.RootGraphThread(s.project.String(), s.project, s.project, "other-thread")
	fanout := func(patch map[string]any) map[string]any {
		out := map[string]any{"kind": "map_item", "node_id": "each", "ordinal": 1, "item_count": 4}
		maps.Copy(out, patch)
		return out
	}
	cases := []struct {
		name   string
		scope  map[string]any
		thread string // the visit's thread; the scope's child thread when empty
		code   savedCodeRequest
		stage  string
	}{
		{"a version other than the selected and captured one", with(root, map[string]any{"version_id": objectids.ApplicationVersionIDFromTestNumber(30)}), "", validateCode, "saved_child_edge"},
		{"a digest other than the captured one", with(root, map[string]any{"definition_sha256": strings.Repeat("a", 64)}), "", validateCode, "saved_child_capture"},
		{"an application the root selects but Main never captured for this execution", with(root, map[string]any{"application_id": uncapturedApplication, "version_id": uncapturedVersion, "agent_node_id": "run_uncaptured", "child_thread_id": s.root + "/run_uncaptured"}), "", validateCode, "saved_child_capture"},
		{"an application the Agent node does not select", with(root, map[string]any{"application_id": otherChildApplication, "version_id": otherChildVersion, "definition_sha256": s.otherDigest}), "", validateCode, "saved_child_edge"},
		{"a Code node declared in a different captured application than the scope names", with(root, map[string]any{"code_node_id": "shape"}), "", shapeCode, "saved_child_code"},
		{"a node of the saved pipeline that is not Code", with(root, map[string]any{"code_node_id": "route_quality"}), "", validateCode, "saved_child_code"},
		{"a visit node differing from the scope's Code node", with(root, map[string]any{"code_node_id": "normalize"}), "", validateCode, "saved_child_scope"},
		{"a visit thread differing from the scope's child thread", root, s.root + "/run_again", validateCode, "saved_child_scope"},
		{"a parent thread that is not this run's root", with(root, map[string]any{"parent_thread_id": "another-root", "child_thread_id": "another-root/run_saved"}), "", validateCode, "saved_child_parent"},
		{"a scope from another execution", with(root, map[string]any{"parent_thread_id": otherRoot, "child_thread_id": otherRoot + "/run_saved"}), "", validateCode, "saved_child_parent"},
		{"a child thread that is not the Agent node's subgraph thread", with(root, map[string]any{"child_thread_id": s.root + "/run_saved/deeper"}), "", validateCode, "saved_child_thread"},
		{"a root-thread child", with(root, map[string]any{"child_thread_id": s.root}), "", validateCode, "saved_child_thread"},
		{"an Agent node a Map owns, named at the root", with(root, map[string]any{"agent_node_id": "map_saved", "child_thread_id": s.root + "/map_saved"}), "", validateCode, "saved_child_edge"},
		{"a nested saved child (an Agent node of the saved pipeline, not the root)", with(root, map[string]any{"agent_node_id": "route_quality", "child_thread_id": s.root + "/route_quality"}), "", validateCode, "saved_child_edge"},
		{"a Map index outside the frozen count", with(item, map[string]any{"fanout": fanout(map[string]any{"ordinal": 4})}), "", validateCode, "saved_child_edge"},
		{"a frozen count above max_items", with(item, map[string]any{"fanout": fanout(map[string]any{"item_count": 9})}), "", validateCode, "saved_child_edge"},
		{"a forged family for a Map node", with(item, map[string]any{"fanout": fanout(map[string]any{"kind": "parallel_branch"}), "parent_thread_id": "p1:item-1", "child_thread_id": "p1:item-1/map_saved"}), "", validateCode, "saved_child_edge"},
		{"a forged family kind", with(item, map[string]any{"fanout": fanout(map[string]any{"kind": "agent_graph"})}), "", validateCode, "saved_child_parent"},
		{"a fan-out member on the root thread", with(item, map[string]any{"parent_thread_id": s.root, "child_thread_id": s.root + "/map_saved"}), "", validateCode, "saved_child_parent"},
		{"a fan-out member of the other family", with(item, map[string]any{"parent_thread_id": "p1:item-1", "child_thread_id": "p1:item-1/map_saved"}), "", validateCode, "saved_child_parent"},
		{"a Parallel branch at the wrong ordinal", with(s.branchScope(), map[string]any{"fanout": map[string]any{"kind": "parallel_branch", "node_id": "gather", "ordinal": 1, "item_count": 2}}), "", validateCode, "saved_child_edge"},
		{"a Parallel branch count that is not its declared count", with(s.branchScope(), map[string]any{"fanout": map[string]any{"kind": "parallel_branch", "node_id": "gather", "ordinal": 0, "item_count": 3}}), "", validateCode, "saved_child_edge"},
		{"a root Agent node named as a fan-out member", with(item, map[string]any{"agent_node_id": "run_saved", "child_thread_id": "m1:item-1/run_saved"}), "", validateCode, "saved_child_edge"},
		{"an unknown scope field", with(root, map[string]any{"project_id": "00000000-0000-0000-0000-000000000001"}), "", validateCode, "source"},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			thread := tc.thread
			if thread == "" {
				thread, _ = tc.scope["child_thread_id"].(string)
			}
			request, _ := s.codeVisit(t, 100+index, thread, tc.code, marshalScope(t, tc.scope))
			if node := tc.scope["code_node_id"]; node == "route_quality" {
				// The Router's id on a Code visit: the declaration lookup refuses it.
				request.NodeID = "route_quality"
			}
			_, err := s.repo.RegisterOriginalCodeVisit(ctx, s.claim, request)
			if !refusedRegistration(err) {
				t.Fatalf("got %v, want a refusal", err)
			}
			if stage := registrationStage(err); stage != tc.stage {
				t.Fatalf("refused at stage %q (%v), want %q", stage, err, tc.stage)
			}
		})
	}
	if visits := s.count(t, "original_code_visits"); visits != 0 {
		t.Fatalf("a refused scope wrote %d visits", visits)
	}
	waitNoAdvisoryLocks(t, s.w)
}

// B3: a capture from another generation of this execution, and one of
// another execution in the same project, prove nothing for this claim; a
// captured definition whose bytes no longer hash to its digest is refused.
func TestSavedChildCodeNeedsThisClaimsOwnCapturePostgres(t *testing.T) {
	t.Run("another generation", func(t *testing.T) {
		s := newSavedChildWorld(t)
		s.w.exec(`INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state, invocation_state, admitted_at)
SELECT execution_id, 2, command_id||'-2', tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key||'-2', 'FAILED', 'RUNNING', invocation_state, admitted_at FROM elitea_runtime.execution_jobs WHERE execution_id=$1 AND generation=1`, effectsParent)
		s.w.exec(`UPDATE elitea_runtime.execution_saved_child_captures SET generation=2 WHERE execution_id=$1`, effectsParent)
		request, _ := s.codeVisit(t, 1, s.root+"/run_saved", validateCode, marshalScope(t, s.rootScope("run_saved")))
		if _, err := s.repo.RegisterOriginalCodeVisit(t.Context(), s.claim, request); !refusedRegistration(err) || registrationStage(err) != "saved_child_capture" {
			t.Fatalf("got %v, want a saved_child_capture refusal", err)
		}
	})
	t.Run("another execution in the same project", func(t *testing.T) {
		s := newSavedChildWorld(t)
		s.w.exec(`DELETE FROM elitea_runtime.execution_saved_child_captures WHERE execution_id=$1`, effectsParent)
		// The sibling run of the same project, actor and input captured it.
		s.w.exec(`INSERT INTO elitea_runtime.input_bundles (input_bundle_id, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by)
SELECT 'bundle-'||$2, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by FROM elitea_runtime.input_bundles WHERE input_bundle_id='bundle-'||$1`, effectsParent, effectsForeign)
		s.w.exec(`INSERT INTO elitea_runtime.input_bundle_entries (input_bundle_id, entry_id, entry_version, semantic_role, media_type, content_digest, content_size, content_reference, classification, required_grant_audience, content_bytes)
SELECT 'bundle-'||$2, entry_id, entry_version, semantic_role, media_type, content_digest, content_size, content_reference, classification, required_grant_audience, content_bytes FROM elitea_runtime.input_bundle_entries WHERE input_bundle_id='bundle-'||$1`, effectsParent, effectsForeign)
		s.w.exec(`INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state, invocation_state, admitted_at)
SELECT $2, 1, command_id||'-sibling', tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, 'bundle-'||$2, sha256(convert_to($2::text,'UTF8')), idempotency_scope, idempotency_key||'-sibling', state, desired_state, invocation_state, admitted_at FROM elitea_runtime.execution_jobs WHERE execution_id=$1 AND generation=1`, effectsParent, effectsForeign)
		s.w.admit(effectsForeign)
		sibling := s.w.access(effectsForeign, s.project, effectsClaim4, 1, 5)
		if digest := s.capture(t, sibling, savedChildApplication, savedChildVersion, savedChildInstructions); digest != s.digest {
			t.Fatal("the sibling captured another definition")
		}
		request, _ := s.codeVisit(t, 1, s.root+"/run_saved", validateCode, marshalScope(t, s.rootScope("run_saved")))
		if _, err := s.repo.RegisterOriginalCodeVisit(t.Context(), s.claim, request); !refusedRegistration(err) || registrationStage(err) != "saved_child_capture" {
			t.Fatalf("got %v, want a saved_child_capture refusal", err)
		}
	})
	t.Run("captured bytes that no longer hash to the digest", func(t *testing.T) {
		s := newSavedChildWorld(t)
		s.w.exec(`UPDATE elitea_runtime.execution_captured_definitions SET definition_bytes=convert_to('{"instructions":"x"}','UTF8'), byte_length=octet_length(convert_to('{"instructions":"x"}','UTF8')) WHERE resource_project_id=$1 AND application_id=$2 AND definition_sha256=$3`, s.project, savedChildApplication, s.digest)
		request, _ := s.codeVisit(t, 1, s.root+"/run_saved", validateCode, marshalScope(t, s.rootScope("run_saved")))
		if _, err := s.repo.RegisterOriginalCodeVisit(t.Context(), s.claim, request); !refusedRegistration(err) || registrationStage(err) != "saved_child_capture" {
			t.Fatalf("got %v, want a saved_child_capture refusal", err)
		}
	})
}

// B5, Main's half: a Worker registers the saved child's Code of 4 of 8 Map
// items, then is replaced (its claim released, a new claim of the next
// attempt owns the run) and the replacement registers all 8 at once: the 4
// re-attach to the same visits, one visit and one intent per item, nothing
// is refused and nothing stays locked.
func TestATakeoverReRegistersSavedChildCodeOnTheProductionPathPostgres(t *testing.T) {
	const items = 8
	s := newSavedChildWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	first := map[int]string{}
	for item := range 4 {
		visit, err := s.registerValidate(ctx, t, 30+item, s.mapScope(item, items))
		if err != nil {
			t.Fatalf("first Worker, item %d: %v", item, err)
		}
		first[item] = visit.OriginalVisit.VisitID
	}
	s.w.exec(`UPDATE elitea_runtime.execution_claims SET released_at=clock_timestamp() WHERE claim_id=$1`, effectsClaim2)
	s.claim = s.w.access(effectsParent, s.project, effectsClaim3, 2, 4)
	errs := make([]error, items)
	visits := make([]string, items)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for item := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			visit, err := s.registerValidate(ctx, t, 30+item, s.mapScope(item, items))
			errs[item], visits[item] = err, visit.OriginalVisit.VisitID
		}()
	}
	close(start)
	wg.Wait()
	for item, err := range errs {
		if err != nil {
			t.Errorf("replacement Worker, item %d: %v", item, err)
		}
	}
	for item, visit := range first {
		if visits[item] != visit {
			t.Errorf("item %d did not re-attach to its visit", item)
		}
	}
	if visits, intents := s.count(t, "original_code_visits"), s.count(t, "original_code_intents"); visits != items || intents != items {
		t.Fatalf("visits=%d intents=%d, want %d each (one record per item)", visits, intents, items)
	}
	waitNoAdvisoryLocks(t, s.w)
}

// holdTable keeps table locked ACCESS EXCLUSIVE by another session until the
// returned release, as a failover or a statement timeout would fail a read.
func (s *savedChildWorld) holdTable(t *testing.T, table string) func() {
	t.Helper()
	conn, err := s.w.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `LOCK TABLE elitea_runtime.`+table+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	return func() {
		_ = tx.Rollback(context.Background())
		conn.Release()
	}
}

// #1925 M1 (R2 on the saved-child path): a read that fails for a database
// reason, not because the row is absent, is a dependency failure Main answers
// retryable (`code.registration_failed`), keeping its stage; it is never a
// refusal. The same registration succeeds once the database is back.
func TestASavedChildSourceReadFailureIsRetryableNeverARefusalPostgres(t *testing.T) {
	s := newSavedChildWorld(t)
	for _, tc := range []struct {
		table, stage string
		scope        func() map[string]any
	}{
		{"execution_saved_child_captures", "saved_child_capture", func() map[string]any { return s.rootScope("run_saved") }},
		{"execution_definition_source_refs", "saved_child_root", func() map[string]any { return s.mapScope(1, 4) }},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			value := tc.scope()
			request, _ := s.codeVisit(t, 400+len(tc.stage), value["child_thread_id"].(string), validateCode, marshalScope(t, value))
			release := s.holdTable(t, tc.table)
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			_, err := s.repo.RegisterOriginalCodeVisit(ctx, s.claim, request)
			cancel()
			release()
			if err == nil || refusedRegistration(err) {
				t.Fatalf("a failed %s read was %v, want a retryable dependency failure", tc.table, err)
			}
			if stage := registrationStage(err); stage != tc.stage {
				t.Fatalf("the failure names stage %q (%v), want %q", stage, err, tc.stage)
			}
			if _, err := s.repo.RegisterOriginalCodeVisit(t.Context(), s.claim, request); err != nil {
				t.Fatalf("the visit did not continue once the database was back: %v", err)
			}
		})
	}
	// The intent re-reads the source through its stored visit: the same rule.
	visitRequest, prepared := s.codeVisit(t, 450, s.root+"/run_again", validateCode, marshalScope(t, s.rootScope("run_again")))
	visit, err := s.repo.RegisterOriginalCodeVisit(t.Context(), s.claim, visitRequest)
	if err != nil {
		t.Fatal(err)
	}
	policy, _ := storage.OriginalSavedCodePolicy(savedChildInstructions, code.Digest([]byte(savedChildInstructions)), "validate")
	declaration, _ := storage.MatchOriginalSavedCodeConfiguration(policy, savedChildCodeCfg)
	metadata, err := storage.MatchCodePrepared(declaration, []byte(savedChildCodeCfg), prepared)
	if err != nil {
		t.Fatal(err)
	}
	intent := code.IntentRequest{Schema: "elitea.sandbox.original-code-intent-request.v1", OriginalVisit: visit.OriginalVisit, DispatchActivation: fmt.Sprintf("%064x", 0xf000+451),
		RequestDigest: metadata.Fingerprint, SupervisorAudience: realPathAudience, PreparedBase64URL: base64.RawURLEncoding.EncodeToString(prepared)}
	release := s.holdTable(t, "execution_saved_child_captures")
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	_, err = s.repo.RegisterOriginalCodeIntent(ctx, s.claim, intent)
	cancel()
	release()
	if err == nil || refusedRegistration(err) {
		t.Fatalf("a failed capture read during the intent was %v, want a retryable dependency failure", err)
	}
	if _, err := s.repo.RegisterOriginalCodeIntent(t.Context(), s.claim, intent); err != nil {
		t.Fatalf("the intent did not continue once the database was back: %v", err)
	}
	waitNoAdvisoryLocks(t, s.w)
}

// #1925 M1: real refusals are unchanged on the W3-2a fan-out path and on the
// saved-child path: still refusals (Aborted, `code.registration_refused`).
func TestRealRefusalsStayRefusalsAfterTheDependencyFailureSplitPostgres(t *testing.T) {
	r := newRealPathWorld(t, effectsParent, effectsClaim2, 3)
	request, _ := r.visit(t, 5, 4) // a Map index outside the frozen count
	if _, err := r.repo.RegisterOriginalCodeVisit(t.Context(), r.claim, request); !refusedRegistration(err) {
		t.Fatalf("an index outside the frozen count was %v, want a refusal", err)
	}
	// The W3-2a fan-out path's own root-source read failure is retryable too.
	ok, _ := r.visit(t, 1, 4)
	conn, err := r.w.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `LOCK TABLE elitea_runtime.execution_definition_source_refs IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	_, err = r.repo.RegisterOriginalCodeVisit(ctx, r.claim, ok)
	cancel()
	_ = tx.Rollback(context.Background())
	conn.Release()
	if err == nil || refusedRegistration(err) {
		t.Fatalf("a failed root-source read on the fan-out path was %v, want a retryable dependency failure", err)
	}
	if _, err := r.repo.RegisterOriginalCodeVisit(t.Context(), r.claim, ok); err != nil {
		t.Fatalf("the fan-out visit did not continue once the database was back: %v", err)
	}
}

func TestNestedSavedCodeParentChainedScopesRealPathPostgres(t *testing.T) {
	var (
		silverCleanApp        = objectids.ApplicationIDFromTestNumber(23)
		silverCleanVer        = objectids.ApplicationVersionIDFromTestNumber(29)
		silverBatchApp        = objectids.ApplicationIDFromTestNumber(31)
		silverBatchVer        = objectids.ApplicationVersionIDFromTestNumber(37)
		goldBuildApp          = objectids.ApplicationIDFromTestNumber(53)
		goldBuildVer          = objectids.ApplicationVersionIDFromTestNumber(59)
		loadPostgresApp       = objectids.ApplicationIDFromTestNumber(61)
		loadPostgresVer       = objectids.ApplicationVersionIDFromTestNumber(67)
		loadMysqlApp          = objectids.ApplicationIDFromTestNumber(71)
		loadMysqlVer          = objectids.ApplicationVersionIDFromTestNumber(77)
		httpOnlyApp           = objectids.ApplicationIDFromTestNumber(81)
		httpOnlyVer           = objectids.ApplicationVersionIDFromTestNumber(83)
		blockedParentApp      = objectids.ApplicationIDFromTestNumber(91)
		blockedParentVer      = objectids.ApplicationVersionIDFromTestNumber(93)
		agentNativeParentApp  = objectids.ApplicationIDFromTestNumber(101)
		agentNativeParentVer  = objectids.ApplicationVersionIDFromTestNumber(103)
		helperAgentApp        = objectids.ApplicationIDFromTestNumber(105)
		helperAgentVer        = objectids.ApplicationVersionIDFromTestNumber(107)
		blockedHelperAgentApp = objectids.ApplicationIDFromTestNumber(109)
		blockedHelperAgentVer = objectids.ApplicationVersionIDFromTestNumber(111)
	)

	rootYAML := `entry_point: silver_clean
state:
  entity: str
  out: str
nodes:
  - id: silver_clean
    type: agent
    tool: silver_clean
    transition: gold_build
  - id: gold_build
    type: agent
    tool: gold_build
    transition: http_only_parent
  - id: http_only_parent
    type: agent
    tool: http_only_parent
    transition: blocked_parent
  - id: blocked_parent
    type: agent
    tool: blocked_parent
    transition: agent_native_parent
  - id: agent_native_parent
    type: agent
    tool: agent_native_parent
    transition: END
`
	silverCleanYAML := `entry_point: per_batch
state:
  entity: str
  out: str
  rows: list
  mapped: list
nodes:
  - id: per_batch
    type: map
    worker: batch_worker
    source: rows
    item: entity
    index: item_index
    outputs: [out]
    destination: mapped
    max_items: 4
    max_concurrency: 2
    reduction: ordered_collection
    transition: END
  - id: batch_worker
    type: agent
    tool: silver_batch
`
	silverBatchYAML := `entry_point: validate
state:
  entity: str
  out: str
  rows: list
  mapped: list
nodes:
  - id: validate
    type: code
    language: python
    code: '1'
    input: [entity]
    output: [out]
    transition: fetch
  - id: fetch
    type: http
    revision: 2
    operation: tracker.item
    request: {}
    response: {mode: json}
    output: [out]
    transition: db_op
  - id: db_op
    type: db
    operation: query
    transition: inner_map
  - id: inner_map
    type: map
    worker: owned_code
    source: rows
    item: entity
    index: item_index
    outputs: [out]
    destination: mapped
    max_items: 2
    max_concurrency: 1
    reduction: ordered_collection
    transition: END
  - id: owned_code
    type: code
    language: python
    code: '2'
    input: [entity]
    output: [out]
`
	goldBuildYAML := `entry_point: load_both
state:
  entity: str
  out: str
  joined: list
nodes:
  - id: load_both
    type: parallel
    branches: [{id: left, node: load_pg}, {id: right, node: load_my}]
    max_concurrency: 2
    wait: all
    output: [joined]
    transition: END
  - id: load_pg
    type: agent
    tool: load_postgres
  - id: load_my
    type: agent
    tool: load_mysql
`
	loadPostgresYAML := `entry_point: load_pg_code
state:
  entity: str
  out: str
nodes:
  - id: load_pg_code
    type: code
    language: python
    code: '1'
    input: [entity]
    output: [out]
    transition: END
`
	loadMysqlYAML := `entry_point: load_my_code
state:
  entity: str
  out: str
nodes:
  - id: load_my_code
    type: code
    language: python
    code: '1'
    input: [entity]
    output: [out]
    transition: END
`
	httpOnlyYAML := `entry_point: per_batch
state:
  entity: str
  out: str
  rows: list
  mapped: list
nodes:
  - id: per_batch
    type: map
    worker: batch_worker
    source: rows
    item: entity
    index: item_index
    outputs: [out]
    destination: mapped
    max_items: 2
    max_concurrency: 1
    reduction: ordered_collection
    transition: END
  - id: batch_worker
    type: agent
    tool: silver_batch
`
	blockedParentYAML := `entry_point: outer_map
state:
  entity: str
  out: str
  rows: list
  mapped: list
nodes:
  - id: outer_map
    type: map
    worker: blocked_agent
    source: rows
    item: entity
    index: item_index
    outputs: [out]
    destination: mapped
    max_items: 2
    max_concurrency: 1
    reduction: ordered_collection
    transition: END
  - id: blocked_agent
    type: agent
    tool: silver_clean
`
	agentNativeParentYAML := `entry_point: helper
state:
  entity: str
  out: str
  rows: list
  mapped: list
nodes:
  - id: helper
    type: agent
    tool: helper_agent
    transition: outer_map
  - id: outer_map
    type: map
    worker: blocked_scoped_agent
    source: rows
    item: entity
    index: item_index
    outputs: [out]
    destination: mapped
    max_items: 2
    max_concurrency: 1
    reduction: ordered_collection
    transition: END
  - id: blocked_scoped_agent
    type: agent
    tool: blocked_helper_agent
`

	appTool := func(alias string, app objectids.ApplicationID, ver objectids.ApplicationVersionID) map[string]any {
		return map[string]any{
			"type":         "application",
			"toolkit_name": alias,
			"settings": map[string]any{
				"application_id":         app,
				"application_version_id": ver,
			},
		}
	}

	r := newRealPathWorldWithVersion(t, effectsParent, effectsClaim2, 3, rootYAML, []map[string]any{
		appTool("silver_clean", silverCleanApp, silverCleanVer),
		appTool("gold_build", goldBuildApp, goldBuildVer),
		appTool("http_only_parent", httpOnlyApp, httpOnlyVer),
		appTool("blocked_parent", blockedParentApp, blockedParentVer),
		appTool("agent_native_parent", agentNativeParentApp, agentNativeParentVer),
	})
	var project objectids.ProjectID
	if err := r.w.pool.QueryRow(t.Context(), `SELECT resource_project_id FROM elitea_runtime.execution_jobs WHERE execution_id=$1`, effectsParent).Scan(&project); err != nil {
		t.Fatal(err)
	}

	scopesRepo, err := NewExecutionChildScopesRepository(r.w.pool, nil, []scope.Purpose{
		scope.NestedHTTP,
		scope.NestedDB,
		scope.CodeRecovery,
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo = scopesRepo.WithSavedChildCatalog(catalog)
	sources, err := NewCodeDefinitionSourceAdapter(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	r.repo.sources = sources

	captureTypedVersion := func(appID objectids.ApplicationID, verID objectids.ApplicationVersionID, agentType, instructions string, tools []map[string]any) string {
		t.Helper()
		payload := map[string]any{"instructions": instructions, "agent_type": agentType}
		if tools != nil {
			payload["tools"] = tools
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		digest := scope.FrozenDefinitionDigest(project, appID, verID, raw)
		if err := scopesRepo.CaptureFrozenSavedChildVersion(t.Context(), r.claim, appID, verID, digest, raw, raw); err != nil {
			t.Fatalf("capture (%s,%s): %v", appID, verID, err)
		}
		return digest
	}
	captureVersion := func(appID objectids.ApplicationID, verID objectids.ApplicationVersionID, instructions string, tools []map[string]any) string {
		return captureTypedVersion(appID, verID, "pipeline", instructions, tools)
	}

	silverBatchDigest := captureVersion(silverBatchApp, silverBatchVer, silverBatchYAML, nil)
	silverCleanDigest := captureVersion(silverCleanApp, silverCleanVer, silverCleanYAML, []map[string]any{
		appTool("silver_batch", silverBatchApp, silverBatchVer),
	})
	loadPostgresDigest := captureVersion(loadPostgresApp, loadPostgresVer, loadPostgresYAML, nil)
	loadMysqlDigest := captureVersion(loadMysqlApp, loadMysqlVer, loadMysqlYAML, nil)
	goldBuildDigest := captureVersion(goldBuildApp, goldBuildVer, goldBuildYAML, []map[string]any{
		appTool("load_postgres", loadPostgresApp, loadPostgresVer),
		appTool("load_mysql", loadMysqlApp, loadMysqlVer),
	})
	httpOnlyDigest := captureVersion(httpOnlyApp, httpOnlyVer, httpOnlyYAML, []map[string]any{
		appTool("silver_batch", silverBatchApp, silverBatchVer),
	})
	blockedParentDigest := captureVersion(blockedParentApp, blockedParentVer, blockedParentYAML, []map[string]any{
		appTool("silver_clean", silverCleanApp, silverCleanVer),
	})
	helperAgentDigest := captureTypedVersion(helperAgentApp, helperAgentVer, "agent", "Run helper.", []map[string]any{
		appTool("silver_batch", silverBatchApp, silverBatchVer),
	})
	blockedHelperAgentDigest := captureTypedVersion(blockedHelperAgentApp, blockedHelperAgentVer, "agent", "Run blocked helper.", []map[string]any{
		appTool("silver_batch", silverBatchApp, silverBatchVer),
	})
	agentNativeParentDigest := captureVersion(agentNativeParentApp, agentNativeParentVer, agentNativeParentYAML, []map[string]any{
		appTool("helper_agent", helperAgentApp, helperAgentVer),
		appTool("blocked_helper_agent", blockedHelperAgentApp, blockedHelperAgentVer),
	})

	agentGraphFamily := func(parentThread, childThread, nodeID string, appID objectids.ApplicationID, verID objectids.ApplicationVersionID, admitted []string) scope.OriginalFamily {
		t.Helper()
		batch := "batch-" + nodeID
		call := "call-" + nodeID
		argsDigest := scope.Digest([]byte("args-" + nodeID))
		toolName := storage.SavedApplicationCallName(appID, verID)
		lineage, err := json.Marshal(struct {
			Schema    string `json:"schema"`
			Batch     string `json:"original_batch_event_id"`
			Ordinal   uint32 `json:"original_ordinal"`
			Call      string `json:"parent_call_id"`
			Tool      string `json:"tool_name"`
			Arguments string `json:"arguments_digest"`
		}{
			Schema:    "elitea.pipeline.tool-call.v1",
			Batch:     batch,
			Ordinal:   1,
			Call:      call,
			Tool:      toolName,
			Arguments: argsDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		return scope.OriginalFamily{
			Kind:                   "agent_graph",
			ParentThreadID:         parentThread,
			ChildThreadID:          childThread,
			NodeID:                 nodeID,
			GraphStep:              0,
			Ordinal:                1,
			OriginalInvocationID:   "inv-" + nodeID,
			OriginalCallID:         call,
			OriginalBatchSHA256:    scope.Digest([]byte(batch)),
			OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineage),
			InputSHA256:            argsDigest,
			CatalogSHA256:          scope.Digest([]byte("cat-" + childThread)),
			AdmittedThreads:        admitted,
		}
	}

	submitCodeVisitAndIntentErr := func(ctx context.Context, activation int, thread, nodeID, instructions, cfg string, scopeRef scope.Reference) error {
		scopeBytes, _ := json.Marshal(scopeRef)
		yamlSHA := code.Digest([]byte(instructions))
		policy, err := storage.OriginalRootSavedCodePolicy(instructions, yamlSHA, nodeID)
		if err != nil {
			return fmt.Errorf("policy(%s): %w", nodeID, err)
		}
		decl, err := storage.MatchOriginalSavedCodeConfiguration(policy, cfg)
		if err != nil {
			return fmt.Errorf("match(%s): %w", nodeID, err)
		}
		prepared := []byte(fmt.Sprintf(`{"revision":1,"language":"python","source":"1","input":{"entity":"row-%d"},"image_digest":"sha256:%s","policy_revision":"code-v1","timeout_seconds":10}`, activation, strings.Repeat("9", 64)))
		req := code.VisitRequest{
			Schema:                        "elitea.sandbox.original-code-visit-request.v1",
			ActivationID:                  fmt.Sprintf("%064x", 0xa100+activation),
			NodeID:                        nodeID,
			GraphThread:                   thread,
			Step:                          1,
			Attempt:                       1,
			NodeDigest:                    hex.EncodeToString(decl.ConfigurationDigest[:]),
			OwningYAMLSHA256:              yamlSHA,
			ConfigurationBase64URL:        base64.RawURLEncoding.EncodeToString([]byte(cfg)),
			PreWorkspacePreparedBase64URL: base64.RawURLEncoding.EncodeToString(prepared),
			SavedChildScope:               scopeBytes,
		}
		visit, err := r.repo.RegisterOriginalCodeVisit(ctx, r.claim, req)
		if err != nil {
			return fmt.Errorf("RegisterOriginalCodeVisit(%s, %s): %w", thread, nodeID, err)
		}
		meta, err := storage.MatchCodePrepared(decl, []byte(cfg), prepared)
		if err != nil {
			return fmt.Errorf("MatchCodePrepared(%s): %w", nodeID, err)
		}
		intent := code.IntentRequest{
			Schema:             "elitea.sandbox.original-code-intent-request.v1",
			OriginalVisit:      visit.OriginalVisit,
			DispatchActivation: fmt.Sprintf("%064x", 0xb100+activation),
			RequestDigest:      meta.Fingerprint,
			SupervisorAudience: realPathAudience,
			PreparedBase64URL:  base64.RawURLEncoding.EncodeToString(prepared),
		}
		if _, err := r.repo.RegisterOriginalCodeIntent(ctx, r.claim, intent); err != nil {
			return fmt.Errorf("RegisterOriginalCodeIntent(%s, %s): %w", thread, nodeID, err)
		}
		return nil
	}
	submitCodeVisitAndIntent := func(ctx context.Context, activation int, thread, nodeID, instructions, cfg string, scopeRef scope.Reference) {
		t.Helper()
		if err := submitCodeVisitAndIntentErr(ctx, activation, thread, nodeID, instructions, cfg, scopeRef); err != nil {
			t.Fatal(err)
		}
	}

	validateCfg := `{"id":"validate","type":"code","language":"python","code":{"type":"fixed","value":"1"},"input":["entity"],"output":["out"],"structured_output":false,"debug":false,"transition":"fetch"}`
	loadPgCfg := `{"id":"load_pg_code","type":"code","language":"python","code":{"type":"fixed","value":"1"},"input":["entity"],"output":["out"],"structured_output":false,"debug":false,"transition":"END"}`
	loadMyCfg := `{"id":"load_my_code","type":"code","language":"python","code":{"type":"fixed","value":"1"},"input":["entity"],"output":["out"],"structured_output":false,"debug":false,"transition":"END"}`

	// 1. S1 (silver_clean) -> S2 (map_item: per_batch -> batch_worker -> silver_batch)
	s1MapThread := r.root + "/silver_clean"
	s1MapWire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: agentGraphFamily(r.root, s1MapThread, "silver_clean", silverCleanApp, silverCleanVer, []string{
			s1MapThread,
			s1MapThread + "/batch_worker",
		}),
		Selected: scope.SavedSelector{ApplicationID: silverCleanApp, VersionID: silverCleanVer, FrozenDefinitionSHA256: silverCleanDigest},
		Purposes: []scope.Purpose{scope.NestedHTTP, scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: s1MapThread, FrozenDefinitionSHA256: silverCleanDigest},
			{MemberPath: "batch_worker", ThreadID: s1MapThread + "/batch_worker", FrozenDefinitionSHA256: silverBatchDigest},
		},
	})
	if err != nil {
		t.Fatalf("S1 silver_clean RegisterSavedChild: %v", err)
	}
	s1MapRef := s1MapWire.Reference()
	s2MapThread := "m1:silver-0"
	s2MapWire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &s1MapRef,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  s1MapThread,
			ChildThreadID:   s2MapThread,
			NodeID:          "per_batch",
			OwnedNodeID:     "batch_worker",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("map-cfg")),
			InputSHA256:     scope.Digest([]byte("map-in-0")),
			WorkerSHA256:    scope.Digest([]byte("map-cfg")),
			SourceSHA256:    scope.Digest([]byte("map-src")),
			CatalogSHA256:   scope.Digest([]byte("map-cat")),
			AdmittedThreads: []string{s2MapThread, s2MapThread + "/batch_worker"},
		},
		Selected: scope.SavedSelector{ApplicationID: silverCleanApp, VersionID: silverCleanVer, FrozenDefinitionSHA256: silverCleanDigest},
		Purposes: []scope.Purpose{scope.NestedHTTP, scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: s2MapThread, FrozenDefinitionSHA256: silverCleanDigest},
			{MemberPath: "batch_worker", ThreadID: s2MapThread + "/batch_worker", FrozenDefinitionSHA256: silverBatchDigest},
		},
	})
	if err != nil {
		t.Fatalf("S2 map_item RegisterSavedChild: %v", err)
	}
	s2MapRef := s2MapWire.Reference()
	submitCodeVisitAndIntent(t.Context(), 1, s2MapThread+"/batch_worker", "validate", silverBatchYAML, validateCfg, s2MapRef)

	// 2. S1 (gold_build) -> concurrent S2 (parallel_branch: load_pg & load_my -> load_postgres/load_mysql)
	s1ParThread := r.root + "/gold_build"
	s1ParWire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: agentGraphFamily(r.root, s1ParThread, "gold_build", goldBuildApp, goldBuildVer, []string{
			s1ParThread,
			s1ParThread + "/load_pg",
			s1ParThread + "/load_my",
		}),
		Selected: scope.SavedSelector{ApplicationID: goldBuildApp, VersionID: goldBuildVer, FrozenDefinitionSHA256: goldBuildDigest},
		Purposes: []scope.Purpose{scope.NestedDB, scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: s1ParThread, FrozenDefinitionSHA256: goldBuildDigest},
			{MemberPath: "load_pg", ThreadID: s1ParThread + "/load_pg", FrozenDefinitionSHA256: loadPostgresDigest},
			{MemberPath: "load_my", ThreadID: s1ParThread + "/load_my", FrozenDefinitionSHA256: loadMysqlDigest},
		},
	})
	if err != nil {
		t.Fatalf("S1 gold_build RegisterSavedChild: %v", err)
	}
	s1ParRef := s1ParWire.Reference()

	type parSpec struct {
		branchThread string
		ownedNode    string
		ordinal      uint32
		childDigest  string
		codeNode     string
		instructions string
		cfg          string
		activation   int
	}
	parSpecs := []parSpec{
		{"p1:left", "load_pg", 0, loadPostgresDigest, "load_pg_code", loadPostgresYAML, loadPgCfg, 10},
		{"p1:right", "load_my", 1, loadMysqlDigest, "load_my_code", loadMysqlYAML, loadMyCfg, 11},
	}
	start := make(chan struct{})
	parErrs := make([]error, len(parSpecs))
	var wg sync.WaitGroup
	for i, ps := range parSpecs {
		wg.Add(1)
		go func(idx int, spec parSpec) {
			defer wg.Done()
			<-start
			wire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
				SchemaVersion: scope.Schema,
				Parent:        &s1ParRef,
				Family: scope.OriginalFamily{
					Kind:            "parallel_branch",
					ParentThreadID:  s1ParThread,
					ChildThreadID:   spec.branchThread,
					NodeID:          "load_both",
					OwnedNodeID:     spec.ownedNode,
					GraphStep:       2,
					Ordinal:         spec.ordinal,
					ConfigSHA256:    scope.Digest([]byte("par-cfg-" + spec.ownedNode)),
					InputSHA256:     scope.Digest([]byte("par-in-" + spec.ownedNode)),
					BranchesSHA256:  scope.Digest([]byte("par-br-" + spec.ownedNode)),
					CatalogSHA256:   scope.Digest([]byte("par-cat-" + spec.ownedNode)),
					AdmittedThreads: []string{spec.branchThread, spec.branchThread + "/" + spec.ownedNode},
				},
				Selected: scope.SavedSelector{ApplicationID: goldBuildApp, VersionID: goldBuildVer, FrozenDefinitionSHA256: goldBuildDigest},
				Purposes: []scope.Purpose{scope.NestedDB, scope.CodeRecovery},
				Members: []scope.RequestedMember{
					{MemberPath: "", ThreadID: spec.branchThread, FrozenDefinitionSHA256: goldBuildDigest},
					{MemberPath: spec.ownedNode, ThreadID: spec.branchThread + "/" + spec.ownedNode, FrozenDefinitionSHA256: spec.childDigest},
				},
			})
			if err != nil {
				parErrs[idx] = fmt.Errorf("S2 parallel_branch %s: %w", spec.ownedNode, err)
				return
			}
			parErrs[idx] = submitCodeVisitAndIntentErr(t.Context(), spec.activation, spec.branchThread+"/"+spec.ownedNode, spec.codeNode, spec.instructions, spec.cfg, wire.Reference())
		}(i, ps)
	}
	close(start)
	wg.Wait()
	for _, err := range parErrs {
		if err != nil {
			t.Fatal(err)
		}
	}

	// 3. Negative: blocked static parent member refused by M1.
	blockedS1Thread := r.root + "/blocked_parent"
	blockedS1Wire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: agentGraphFamily(r.root, blockedS1Thread, "blocked_parent", blockedParentApp, blockedParentVer, []string{
			blockedS1Thread,
			blockedS1Thread + "/blocked_agent",
			blockedS1Thread + "/blocked_agent/batch_worker",
		}),
		Selected: scope.SavedSelector{ApplicationID: blockedParentApp, VersionID: blockedParentVer, FrozenDefinitionSHA256: blockedParentDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: blockedS1Thread, FrozenDefinitionSHA256: blockedParentDigest},
			{MemberPath: "blocked_agent", ThreadID: blockedS1Thread + "/blocked_agent", FrozenDefinitionSHA256: silverCleanDigest},
			{MemberPath: "blocked_agent/batch_worker", ThreadID: blockedS1Thread + "/blocked_agent/batch_worker", FrozenDefinitionSHA256: silverBatchDigest},
		},
	})
	if err != nil {
		t.Fatalf("blocked_parent S1 failed: %v", err)
	}
	blockedS1Ref := blockedS1Wire.Reference()
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &blockedS1Ref,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  blockedS1Thread + "/blocked_agent",
			ChildThreadID:   "m1:blocked-0",
			NodeID:          "per_batch",
			OwnedNodeID:     "batch_worker",
			GraphStep:       3,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("blocked-cfg")),
			InputSHA256:     scope.Digest([]byte("blocked-in")),
			WorkerSHA256:    scope.Digest([]byte("blocked-cfg")),
			SourceSHA256:    scope.Digest([]byte("blocked-src")),
			CatalogSHA256:   scope.Digest([]byte("blocked-cat")),
			AdmittedThreads: []string{"m1:blocked-0", "m1:blocked-0/batch_worker"},
		},
		Selected: scope.SavedSelector{ApplicationID: silverCleanApp, VersionID: silverCleanVer, FrozenDefinitionSHA256: silverCleanDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: "m1:blocked-0", FrozenDefinitionSHA256: silverCleanDigest},
			{MemberPath: "batch_worker", ThreadID: "m1:blocked-0/batch_worker", FrozenDefinitionSHA256: silverBatchDigest},
		},
	}); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("M1 blocked parent member got %v, want scope.ErrDenied", err)
	}

	// 4. Negative: HTTP, DB, and Map-owned node IDs refused by RootSavedCodePolicy / AllowsNode.
	s2MapBytes, _ := json.Marshal(s2MapRef)
	preparedDummy := []byte(`{"revision":1,"language":"python","source":"2","input":{"entity":"row-50"},"image_digest":"sha256:` + strings.Repeat("9", 64) + `","policy_revision":"code-v1","timeout_seconds":10}`)
	for _, tc := range []struct {
		nodeID string
		cfg    string
	}{
		{"fetch", `{"id":"fetch","type":"http","revision":2}`},
		{"db_op", `{"id":"db_op","type":"db","operation":"query"}`},
		{"owned_code", `{"id":"owned_code","type":"code","language":"python","code":{"type":"fixed","value":"2"},"input":["entity"],"output":["out"]}`},
	} {
		req := code.VisitRequest{
			Schema:                        "elitea.sandbox.original-code-visit-request.v1",
			ActivationID:                  fmt.Sprintf("%064x", 0xc900+len(tc.nodeID)),
			NodeID:                        tc.nodeID,
			GraphThread:                   s2MapThread + "/batch_worker",
			Step:                          1,
			Attempt:                       1,
			NodeDigest:                    strings.Repeat("1", 64),
			OwningYAMLSHA256:              code.Digest([]byte(silverBatchYAML)),
			ConfigurationBase64URL:        base64.RawURLEncoding.EncodeToString([]byte(tc.cfg)),
			PreWorkspacePreparedBase64URL: base64.RawURLEncoding.EncodeToString(preparedDummy),
			SavedChildScope:               s2MapBytes,
		}
		if _, err := r.repo.RegisterOriginalCodeVisit(t.Context(), r.claim, req); !refusedRegistration(err) {
			t.Fatalf("node %q under registered Code scope got %v, want refusal", tc.nodeID, err)
		}
	}

	// 5. Negative: child requesting CodeRecovery under HTTP-only S1 has CodeRecovery stripped and is refused at visit time.
	httpS1Thread := r.root + "/http_only_parent"
	httpS1Wire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: agentGraphFamily(r.root, httpS1Thread, "http_only_parent", httpOnlyApp, httpOnlyVer, []string{
			httpS1Thread,
			httpS1Thread + "/batch_worker",
		}),
		Selected: scope.SavedSelector{ApplicationID: httpOnlyApp, VersionID: httpOnlyVer, FrozenDefinitionSHA256: httpOnlyDigest},
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: httpS1Thread, FrozenDefinitionSHA256: httpOnlyDigest},
			{MemberPath: "batch_worker", ThreadID: httpS1Thread + "/batch_worker", FrozenDefinitionSHA256: silverBatchDigest},
		},
	})
	if err != nil {
		t.Fatalf("HTTP-only S1 failed: %v", err)
	}
	httpS1Ref := httpS1Wire.Reference()
	strippedS2, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &httpS1Ref,
		Family: scope.OriginalFamily{
			Kind:            "map_item",
			ParentThreadID:  httpS1Thread,
			ChildThreadID:   "m1:http-only-0",
			NodeID:          "per_batch",
			OwnedNodeID:     "batch_worker",
			GraphStep:       4,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("http-cfg")),
			InputSHA256:     scope.Digest([]byte("http-in")),
			WorkerSHA256:    scope.Digest([]byte("http-cfg")),
			SourceSHA256:    scope.Digest([]byte("http-src")),
			CatalogSHA256:   scope.Digest([]byte("http-cat")),
			AdmittedThreads: []string{"m1:http-only-0", "m1:http-only-0/batch_worker"},
		},
		Selected: scope.SavedSelector{ApplicationID: httpOnlyApp, VersionID: httpOnlyVer, FrozenDefinitionSHA256: httpOnlyDigest},
		Purposes: []scope.Purpose{scope.NestedHTTP, scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: "m1:http-only-0", FrozenDefinitionSHA256: httpOnlyDigest},
			{MemberPath: "batch_worker", ThreadID: "m1:http-only-0/batch_worker", FrozenDefinitionSHA256: silverBatchDigest},
		},
	})
	if err != nil {
		t.Fatalf("S2 under HTTP-only S1 failed: %v", err)
	}
	if strippedS2.Allows(scope.CodeRecovery) {
		t.Fatalf("S2 under HTTP-only S1 widened to CodeRecovery: %+v", strippedS2.Purposes)
	}
	strippedBytes, _ := json.Marshal(strippedS2.Reference())
	visitReq, _ := (&savedChildWorld{realPathWorld: r}).codeVisit(t, 99, "m1:http-only-0/batch_worker", savedCodeRequest{"validate", silverBatchYAML, validateCfg}, strippedBytes)
	if _, err := r.repo.RegisterOriginalCodeVisit(t.Context(), r.claim, visitReq); !refusedRegistration(err) {
		t.Fatalf("visit under HTTP-only S1 scope got %v, want refusal", err)
	}

	// 6. Negative: foreign execution/claim refused on RegisterSavedChild and RegisterOriginalCodeVisit.
	foreignClaim := r.claim
	foreignClaim.ExecutionID = effectsForeign
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), foreignClaim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: agentGraphFamily(r.root, s1MapThread, "silver_clean", silverCleanApp, silverCleanVer, []string{
			s1MapThread,
			s1MapThread + "/batch_worker",
		}),
		Selected: scope.SavedSelector{ApplicationID: silverCleanApp, VersionID: silverCleanVer, FrozenDefinitionSHA256: silverCleanDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: s1MapThread, FrozenDefinitionSHA256: silverCleanDigest},
			{MemberPath: "batch_worker", ThreadID: s1MapThread + "/batch_worker", FrozenDefinitionSHA256: silverBatchDigest},
		},
	}); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("foreign execution RegisterSavedChild got %v, want scope.ErrDenied", err)
	}
	if _, err := r.repo.RegisterOriginalCodeVisit(t.Context(), foreignClaim, visitReq); !refusedRegistration(err) {
		t.Fatalf("foreign execution RegisterOriginalCodeVisit got %v, want refusal", err)
	}

	// 7. SEC-PR2-01: agent_native under Parent != nil is refused for pipeline parents
	//    and blocked fan-out ScopedAgents, and admitted for unblocked ScopedAgents.
	makeAgentNativeReg := func(parentRef scope.Reference, parentThread, tag string) scope.Registration {
		callName := storage.SavedApplicationCallName(silverBatchApp, silverBatchVer)
		batch := "batch-native-" + tag
		call := "call-native-" + tag
		argsDigest := scope.Digest([]byte("args-native-" + tag))
		lineage, err := json.Marshal(struct {
			Schema    string `json:"schema"`
			Batch     string `json:"original_batch_event_id"`
			Ordinal   uint32 `json:"original_ordinal"`
			Call      string `json:"parent_call_id"`
			Tool      string `json:"tool_name"`
			Arguments string `json:"arguments_digest"`
		}{
			Schema:    "elitea.pipeline.tool-call.v1",
			Batch:     batch,
			Ordinal:   1,
			Call:      call,
			Tool:      callName,
			Arguments: argsDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		childThread := durableToolPipelineThread(parentThread, batch, 1, call, callName, argsDigest)
		return scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        &parentRef,
			Family: scope.OriginalFamily{
				Kind:                   "agent_native",
				ParentThreadID:         parentThread,
				ChildThreadID:          childThread,
				NodeID:                 callName,
				GraphStep:              5,
				Ordinal:                1,
				OriginalInvocationID:   "inv-native-" + tag,
				OriginalCallID:         call,
				OriginalBatchSHA256:    scope.Digest([]byte(batch)),
				OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineage),
				InputSHA256:            argsDigest,
				CatalogSHA256:          scope.Digest([]byte("cat-native-" + tag)),
				AdmittedThreads:        []string{childThread},
			},
			Selected: scope.SavedSelector{ApplicationID: silverBatchApp, VersionID: silverBatchVer, FrozenDefinitionSHA256: silverBatchDigest},
			Purposes: []scope.Purpose{scope.CodeRecovery},
			Members:  []scope.RequestedMember{{ThreadID: childThread, FrozenDefinitionSHA256: silverBatchDigest}},
		}
	}

	// 7a. Negative: pipeline parent in S1 registering agent_native -> scope.ErrDenied.
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, makeAgentNativeReg(s1MapRef, s1MapThread, "pipeline")); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("SEC-PR2-01 pipeline parent agent_native got %v, want scope.ErrDenied", err)
	}

	agentNativeS1Thread := r.root + "/agent_native_parent"
	agentNativeS1Wire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: agentGraphFamily(r.root, agentNativeS1Thread, "agent_native_parent", agentNativeParentApp, agentNativeParentVer, []string{
			agentNativeS1Thread,
			agentNativeS1Thread + "/blocked_scoped_agent",
			agentNativeS1Thread + "/helper",
		}),
		Selected: scope.SavedSelector{ApplicationID: agentNativeParentApp, VersionID: agentNativeParentVer, FrozenDefinitionSHA256: agentNativeParentDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members: []scope.RequestedMember{
			{MemberPath: "", ThreadID: agentNativeS1Thread, FrozenDefinitionSHA256: agentNativeParentDigest},
			{MemberPath: "helper", ThreadID: agentNativeS1Thread + "/helper", FrozenDefinitionSHA256: helperAgentDigest},
			{MemberPath: "blocked_scoped_agent", ThreadID: agentNativeS1Thread + "/blocked_scoped_agent", FrozenDefinitionSHA256: blockedHelperAgentDigest},
		},
	})
	if err != nil {
		t.Fatalf("agent_native_parent S1 failed: %v", err)
	}
	agentNativeS1Ref := agentNativeS1Wire.Reference()

	// 7b. Negative: blocked fan-out ScopedAgent registering agent_native -> scope.ErrDenied.
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, makeAgentNativeReg(agentNativeS1Ref, agentNativeS1Thread+"/blocked_scoped_agent", "blocked-agent")); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("SEC-PR2-01 blocked ScopedAgent agent_native got %v, want scope.ErrDenied", err)
	}

	// 7c. Positive: unblocked ScopedAgent registering agent_native -> admitted and runs Code visit + intent.
	helperChildWire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, makeAgentNativeReg(agentNativeS1Ref, agentNativeS1Thread+"/helper", "unblocked-agent"))
	if err != nil {
		t.Fatalf("unblocked ScopedAgent agent_native failed: %v", err)
	}
	if err := submitCodeVisitAndIntentErr(t.Context(), 12, helperChildWire.Family.ChildThreadID, "validate", silverBatchYAML, validateCfg, helperChildWire.Reference()); err != nil {
		t.Fatalf("unblocked ScopedAgent agent_native Code visit + intent failed: %v", err)
	}

	waitNoAdvisoryLocks(t, r.w)
}

func TestDirectFanoutCodeOn0152Depth1AndNestedRealPathPostgres(t *testing.T) {
	const rootYAML = `entry_point: each
state:
  items: list
  out: str
nodes:
  - id: each
    type: map
    worker: shout
    source: items
    item: entity
    index: item_index
    outputs: [out]
    max_items: 4
    transition: gather
  - id: shout
    type: code
    language: python
    code: '1'
    input: [entity, item_index]
    output: [out]
  - id: gather
    type: parallel
    branches: [{id: left, node: par_code}]
    transition: delegate
  - id: par_code
    type: code
    language: python
    code: '2'
    input: []
    output: [out]
  - id: delegate
    type: agent
    tool: child_pipe
    transition: END
`
	const childYAML = `entry_point: inner_map
state:
  items: list
  out: str
nodes:
  - id: inner_map
    type: map
    worker: inner_code
    source: items
    item: entity
    index: item_index
    outputs: [out]
    max_items: 4
  - id: inner_code
    type: code
    language: python
    code: '3'
    input: [entity, item_index]
    output: [out]
  - id: inner_unowned
    type: code
    language: python
    code: '4'
    input: []
    output: [out]
    transition: END
`
	childApp := objectids.ApplicationIDFromTestNumber(211)
	childVer := objectids.ApplicationVersionIDFromTestNumber(221)
	appTool := func(alias string, appID objectids.ApplicationID, verID objectids.ApplicationVersionID) map[string]any {
		return map[string]any{"type": "application", "toolkit_name": alias, "settings": map[string]any{"application_id": appID, "application_version_id": verID}}
	}
	r := newRealPathWorldWithVersion(t, effectsParent, effectsClaim2, 3, rootYAML, []map[string]any{
		appTool("child_pipe", childApp, childVer),
	})
	var project objectids.ProjectID
	if err := r.w.pool.QueryRow(t.Context(), `SELECT resource_project_id FROM elitea_runtime.execution_jobs WHERE execution_id=$1`, r.claim.ExecutionID).Scan(&project); err != nil {
		t.Fatal(err)
	}
	scopesRepo, err := NewExecutionChildScopesRepository(r.w.pool, nil, []scope.Purpose{scope.CodeRecovery})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo = scopesRepo.WithSavedChildCatalog(catalog)
	sources, err := NewCodeDefinitionSourceAdapter(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	r.repo.sources = sources

	var rootSrc scope.SourceDefinition
	if err := scopesRepo.store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
		original, err := readSavedChildClaim(t.Context(), tx, r.claim)
		if err != nil {
			return err
		}
		rootSrc, err = scopesRepo.readOriginalRootSourceUnderOriginalAccess(t.Context(), tx, original)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rootDigest := rootSrc.Reference.SourceDefinitionSHA256
	childRaw, _ := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": childYAML})
	childDigest := scope.FrozenDefinitionDigest(project, childApp, childVer, childRaw)
	if err := scopesRepo.CaptureFrozenSavedChildVersion(t.Context(), r.claim, childApp, childVer, childDigest, childRaw, childRaw); err != nil {
		t.Fatal(err)
	}

	submitDirect := func(activation int, thread, nodeID, instructions, cfg, preparedInput, mapNode string, scopeRef scope.Reference) error {
		scopeBytes, _ := json.Marshal(scopeRef)
		yamlSHA := code.Digest([]byte(instructions))
		policy, err := storage.OriginalSavedCodePolicy(instructions, yamlSHA, nodeID)
		if err != nil {
			return fmt.Errorf("policy(%s): %w", nodeID, err)
		}
		decl, err := storage.MatchOriginalSavedCodeConfiguration(policy, cfg)
		if err != nil {
			return fmt.Errorf("match(%s): %w", nodeID, err)
		}
		src := "1"
		switch nodeID {
		case "par_code":
			src = "2"
		case "inner_code":
			src = "3"
		}
		prepared := []byte(fmt.Sprintf(`{"revision":1,"language":"python","source":%q,"input":%s,"image_digest":"sha256:%s","policy_revision":"code-v1","timeout_seconds":10}`, src, preparedInput, strings.Repeat("9", 64)))
		req := code.VisitRequest{
			Schema:                        "elitea.sandbox.original-code-visit-request.v1",
			ActivationID:                  fmt.Sprintf("%064x", 0xd100+activation),
			NodeID:                        nodeID,
			GraphThread:                   thread,
			Step:                          1,
			Attempt:                       1,
			NodeDigest:                    hex.EncodeToString(decl.ConfigurationDigest[:]),
			OwningYAMLSHA256:              yamlSHA,
			ConfigurationBase64URL:        base64.RawURLEncoding.EncodeToString([]byte(cfg)),
			PreWorkspacePreparedBase64URL: base64.RawURLEncoding.EncodeToString(prepared),
			SavedChildScope:               scopeBytes,
		}
		visit, err := r.repo.RegisterOriginalCodeVisit(t.Context(), r.claim, req)
		if err != nil {
			return fmt.Errorf("visit(%s, map=%s): %w", nodeID, mapNode, err)
		}
		meta, err := storage.MatchCodePrepared(decl, []byte(cfg), prepared)
		if err != nil {
			return err
		}
		intent := code.IntentRequest{
			Schema:             "elitea.sandbox.original-code-intent-request.v1",
			OriginalVisit:      visit.OriginalVisit,
			DispatchActivation: fmt.Sprintf("%064x", 0xe100+activation),
			RequestDigest:      meta.Fingerprint,
			SupervisorAudience: realPathAudience,
			PreparedBase64URL:  base64.RawURLEncoding.EncodeToString(prepared),
		}
		_, err = r.repo.RegisterOriginalCodeIntent(t.Context(), r.claim, intent)
		return err
	}

	// 1. Depth-1 direct map_item Code on 0152 (admits item + index via MapItemCodeInputPolicy).
	mapWire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind: "map_item", ParentThreadID: r.root, ChildThreadID: "m1:direct-0",
			NodeID: "each", OwnedNodeID: "shout", GraphStep: 1, Ordinal: 0,
			ConfigSHA256: scope.Digest([]byte("cfg")), InputSHA256: scope.Digest([]byte("in")),
			WorkerSHA256: scope.Digest([]byte("w")), SourceSHA256: scope.Digest([]byte("s")),
			CatalogSHA256: scope.Digest([]byte("c")), AdmittedThreads: []string{"m1:direct-0"},
		},
		Selected: scope.SavedSelector{ApplicationID: rootSrc.Reference.ApplicationID, VersionID: rootSrc.Reference.VersionID, FrozenDefinitionSHA256: rootDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{MemberPath: "", ThreadID: "m1:direct-0", FrozenDefinitionSHA256: rootDigest}},
	})
	if err != nil {
		t.Fatalf("root direct map_item Code register: %v", err)
	}
	shoutCfg := `{"id":"shout","type":"code","language":"python","code":{"type":"fixed","value":"1"},"input":["entity","item_index"],"output":["out"],"structured_output":false,"debug":false,"transition":null}`
	if err := submitDirect(1, "m1:direct-0", "shout", rootYAML, shoutCfg, `{"entity":{"k":1},"item_index":0}`, "each", mapWire.Reference()); err != nil {
		t.Fatalf("root direct map_item Code visit+intent: %v", err)
	}

	// 2. Depth-1 direct parallel_branch Code on 0152.
	parWire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind: "parallel_branch", ParentThreadID: r.root, ChildThreadID: "p1:direct-0",
			NodeID: "gather", OwnedNodeID: "par_code", GraphStep: 2, Ordinal: 0,
			ConfigSHA256: scope.Digest([]byte("pcfg")), InputSHA256: scope.Digest([]byte("pin")),
			BranchesSHA256: scope.Digest([]byte("pbr")), CatalogSHA256: scope.Digest([]byte("pcat")),
			AdmittedThreads: []string{"p1:direct-0"},
		},
		Selected: scope.SavedSelector{ApplicationID: rootSrc.Reference.ApplicationID, VersionID: rootSrc.Reference.VersionID, FrozenDefinitionSHA256: rootDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{MemberPath: "", ThreadID: "p1:direct-0", FrozenDefinitionSHA256: rootDigest}},
	})
	if err != nil {
		t.Fatalf("root direct parallel_branch Code register: %v", err)
	}
	parCfg := `{"id":"par_code","type":"code","language":"python","code":{"type":"fixed","value":"2"},"input":[],"output":["out"],"structured_output":false,"debug":false,"transition":null}`
	if err := submitDirect(2, "p1:direct-0", "par_code", rootYAML, parCfg, `{}`, "", parWire.Reference()); err != nil {
		t.Fatalf("root direct parallel_branch Code visit+intent: %v", err)
	}

	// 3. Nested direct map_item Code inside S1 (agent_graph) -> S2 (map_item).
	s1Thread := r.root + "/delegate"
	batch, call, argsDigest := "batch-del", "call-del", scope.Digest([]byte("args-del"))
	lineage, _ := json.Marshal(struct {
		Schema    string `json:"schema"`
		Batch     string `json:"original_batch_event_id"`
		Ordinal   uint32 `json:"original_ordinal"`
		Call      string `json:"parent_call_id"`
		Tool      string `json:"tool_name"`
		Arguments string `json:"arguments_digest"`
	}{"elitea.pipeline.tool-call.v1", batch, 1, call, storage.SavedApplicationCallName(childApp, childVer), argsDigest})
	s1Wire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind: "agent_graph", ParentThreadID: r.root, ChildThreadID: s1Thread,
			NodeID: "delegate", GraphStep: 3, Ordinal: 1,
			OriginalInvocationID: "inv-del", OriginalCallID: call,
			OriginalBatchSHA256:    scope.Digest([]byte(batch)),
			OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineage),
			InputSHA256:            argsDigest,
			CatalogSHA256:          scope.Digest([]byte("cat-del")),
			AdmittedThreads:        []string{s1Thread},
		},
		Selected: scope.SavedSelector{ApplicationID: childApp, VersionID: childVer, FrozenDefinitionSHA256: childDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{MemberPath: "", ThreadID: s1Thread, FrozenDefinitionSHA256: childDigest}},
	})
	if err != nil {
		t.Fatalf("S1 delegate register: %v", err)
	}
	s1Ref := s1Wire.Reference()
	s2Wire, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &s1Ref,
		Family: scope.OriginalFamily{
			Kind: "map_item", ParentThreadID: s1Thread, ChildThreadID: "m1:nested-0",
			NodeID: "inner_map", OwnedNodeID: "inner_code", GraphStep: 4, Ordinal: 0,
			ConfigSHA256: scope.Digest([]byte("ncfg")), InputSHA256: scope.Digest([]byte("nin")),
			WorkerSHA256: scope.Digest([]byte("nw")), SourceSHA256: scope.Digest([]byte("ns")),
			CatalogSHA256: scope.Digest([]byte("ncat")), AdmittedThreads: []string{"m1:nested-0"},
		},
		Selected: scope.SavedSelector{ApplicationID: childApp, VersionID: childVer, FrozenDefinitionSHA256: childDigest},
		Purposes: []scope.Purpose{scope.CodeRecovery},
		Members:  []scope.RequestedMember{{MemberPath: "", ThreadID: "m1:nested-0", FrozenDefinitionSHA256: childDigest}},
	})
	if err != nil {
		t.Fatalf("S2 nested direct map_item Code register: %v", err)
	}
	innerCfg := `{"id":"inner_code","type":"code","language":"python","code":{"type":"fixed","value":"3"},"input":["entity","item_index"],"output":["out"],"structured_output":false,"debug":false,"transition":null}`
	if err := submitDirect(3, "m1:nested-0", "inner_code", childYAML, innerCfg, `{"entity":"ok","item_index":0}`, "inner_map", s2Wire.Reference()); err != nil {
		t.Fatalf("S2 nested direct map_item Code visit+intent: %v", err)
	}

	// 4. Negative: unowned sibling node rejected by S2 direct scope.
	unownedCfg := `{"id":"inner_unowned","type":"code","language":"python","code":{"type":"fixed","value":"4"},"input":[],"output":["out"],"structured_output":false,"debug":false,"transition":"END"}`
	if err := submitDirect(4, "m1:nested-0", "inner_unowned", childYAML, unownedCfg, `{}`, "", s2Wire.Reference()); !refusedRegistration(err) {
		t.Fatalf("unowned sibling under S2 direct scope got %v, want refusal", err)
	}
	waitNoAdvisoryLocks(t, r.w)
}

func TestPostgresSavedChildNestedCatalogLockOrderHasZeroDeadlocks(t *testing.T) {
	const rootYAML = `entry_point: delegate
nodes:
  - id: delegate
    type: agent
    tool: child_pipe
    transition: END
`
	const childYAML = `entry_point: inner_code
nodes:
  - id: inner_code
    type: code
    language: python
    code: '1'
    input: []
    output: [out]
    transition: END
`
	childApp := objectids.ApplicationIDFromTestNumber(231)
	childVer := objectids.ApplicationVersionIDFromTestNumber(241)
	r := newRealPathWorldWithVersion(t, effectsParent, effectsClaim2, 3, rootYAML, []map[string]any{
		{"type": "application", "toolkit_name": "child_pipe", "settings": map[string]any{"application_id": childApp, "application_version_id": childVer}},
	})
	var project objectids.ProjectID
	if err := r.w.pool.QueryRow(t.Context(), `SELECT resource_project_id FROM elitea_runtime.execution_jobs WHERE execution_id=$1`, r.claim.ExecutionID).Scan(&project); err != nil {
		t.Fatal(err)
	}
	scopesRepo, err := NewExecutionChildScopesRepository(r.w.pool, nil, []scope.Purpose{scope.CodeRecovery})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo = scopesRepo.WithSavedChildCatalog(catalog)

	childRaw, _ := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": childYAML})
	childDigest := scope.FrozenDefinitionDigest(project, childApp, childVer, childRaw)
	if err := scopesRepo.CaptureFrozenSavedChildVersion(t.Context(), r.claim, childApp, childVer, childDigest, childRaw, childRaw); err != nil {
		t.Fatal(err)
	}

	const iterations = 40
	var wg sync.WaitGroup
	start := make(chan struct{})
	errCh := make(chan error, iterations*2)
	toolName := storage.SavedApplicationCallName(childApp, childVer)

	// Contender 1: RegisterSavedChild for an uncached child pipeline so Phase 2
	// invokes ReadFrozenSavedChildVersion in its own pooled Serializable tx.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			batch := fmt.Sprintf("lock-batch-%d", i)
			call := fmt.Sprintf("lock-call-%d", i)
			argsDigest := scope.Digest([]byte(fmt.Sprintf("lock-args-%d", i)))
			lineage, _ := json.Marshal(struct {
				Schema    string `json:"schema"`
				Batch     string `json:"original_batch_event_id"`
				Ordinal   uint32 `json:"original_ordinal"`
				Call      string `json:"parent_call_id"`
				Tool      string `json:"tool_name"`
				Arguments string `json:"arguments_digest"`
			}{"elitea.pipeline.tool-call.v1", batch, 1, call, toolName, argsDigest})
			childThread := r.root + "/delegate"
			if _, err := scopesRepo.RegisterSavedChild(t.Context(), r.claim, scope.Registration{
				SchemaVersion: scope.Schema,
				Family: scope.OriginalFamily{
					Kind: "agent_graph", ParentThreadID: r.root, ChildThreadID: childThread,
					NodeID: "delegate", GraphStep: uint64(i + 1), Ordinal: 1,
					OriginalInvocationID: fmt.Sprintf("inv-%d", i), OriginalCallID: call,
					OriginalBatchSHA256:    scope.Digest([]byte(batch)),
					OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineage),
					InputSHA256:            argsDigest,
					CatalogSHA256:          scope.Digest([]byte(fmt.Sprintf("cat-%d", i))),
					AdmittedThreads:        []string{childThread},
				},
				Selected: scope.SavedSelector{ApplicationID: childApp, VersionID: childVer, FrozenDefinitionSHA256: childDigest},
				Purposes: []scope.Purpose{scope.CodeRecovery},
				Members:  []scope.RequestedMember{{MemberPath: "", ThreadID: childThread, FrozenDefinitionSHA256: childDigest}},
			}); err != nil {
				errCh <- fmt.Errorf("iter %d RegisterSavedChild: %w", i, err)
				return
			}
		}
	}()

	// Contender 2: codeAccessSQL (FOR UPDATE OF j,c,ws,command) on the same run.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			err := r.repo.shared.WithinTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
				var a codeAccess
				return tx.QueryRow(t.Context(), codeAccessSQL, r.claim.ClaimID, r.claim.ExecutionID, int64(r.claim.Generation), effectsWorkload, r.claim.FenceToken, "RUNNING").Scan(
					&a.tenant, &a.project, &a.projection, &a.actor, &a.response, &a.inputBundle, &a.peer, &a.attempt, &a.epoch, &a.desired, &a.mode, &a.input, &a.digest, &a.now, &a.lease, &a.deadline,
				)
			})
			if err != nil {
				errCh <- fmt.Errorf("iter %d codeAccessSQL: %w", i, err)
				return
			}
		}
	}()

	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	waitNoAdvisoryLocks(t, r.w)
}
