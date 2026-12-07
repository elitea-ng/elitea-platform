package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type stubPipelineToolkitExecutor struct {
	toolkits []map[string]any
}

func (s *stubPipelineToolkitExecutor) Execute(_ context.Context, _ int64, _ int64, _ internalToolkitOperation, _ map[string]any) (internalApplicationExecution, error) {
	return jsonExecution(http.StatusOK, map[string]any{"rows": s.toolkits})
}

type stubPipelineAppExecutor struct {
	mu           sync.Mutex
	apps         []map[string]any
	created      []map[string]any
	patched      []map[string]any
	newVersions  []map[string]any
	instructions string
}

func (s *stubPipelineAppExecutor) Execute(_ context.Context, _ int64, _ int64, op internalApplicationOperation, args map[string]any) (internalApplicationExecution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch op {
	case internalListApplications:
		return jsonExecution(http.StatusOK, map[string]any{"rows": s.apps})
	case internalGetApplication:
		instr := s.instructions
		if instr == "" {
			instr = "entry_point: step1\nstate:\n  query: str\n  out: str\nnodes:\n  - id: step1\n    type: state_modifier\n    template: \"{{ query }}\"\n    output: [out]\n    transition: END\n"
		}
		return jsonExecution(http.StatusOK, map[string]any{
			"id":          int64(501),
			"name":        "ExistingPipe",
			"description": "Existing pipeline",
			"version_details": map[string]any{
				"id":                  int64(601),
				"name":                "base",
				"agent_type":          "pipeline",
				"instructions":        instr,
				"instructions_sha256": instructionsSHA256(instr),
			},
		})
	case internalCreateApplication:
		s.created = append(s.created, args)
		return jsonExecution(http.StatusCreated, map[string]any{
			"id":                 int64(701),
			"default_version_id": int64(801),
			"name":               args["name"],
			"version_details": map[string]any{
				"id":         int64(801),
				"agent_type": "pipeline",
			},
		})
	case internalPatchInstructions:
		s.patched = append(s.patched, args)
		if repl, ok := args["replacement"].(string); ok {
			s.instructions = repl
		}
		return jsonExecution(http.StatusCreated, map[string]any{
			"id":                args["version_id"],
			"backup_version_id": int64(602),
			"instructions":      s.instructions,
		})
	case internalCreateVersion:
		s.newVersions = append(s.newVersions, args)
		return jsonExecution(http.StatusCreated, map[string]any{
			"id":         int64(802),
			"name":       args["name"],
			"agent_type": "pipeline",
		})
	default:
		return jsonExecution(http.StatusOK, map[string]any{"ok": true})
	}
}

type stubPipelineStartUseCase struct {
	mu       sync.Mutex
	requests []agentexecutionapp.CurrentApplicationStartRequest
}

func (s *stubPipelineStartUseCase) StartCurrentApplication(_ context.Context, req agentexecutionapp.CurrentApplicationStartRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()
	return agentexecutionapp.CurrentApplicationStartOutcome{}, agentexecutionapp.ErrUnsupportedCurrentAgentStart
}

func TestMultiStepPipelineAuthoringWorkflowAndAuditTrail(t *testing.T) {
	draftStore := NewMemoryPipelineDraftStore()
	csStore := NewMemoryBuilderChangesetStore()
	auditRec := &recordingBuilderAudit{}
	apps := &stubPipelineAppExecutor{
		apps: []map[string]any{
			{"id": 501, "name": "ExistingPipe", "description": "helper", "default_version_id": 601},
		},
	}
	toolkits := &stubPipelineToolkitExecutor{
		toolkits: []map[string]any{
			{"id": 11, "name": "orders_toolkit", "type": "openapi"},
		},
	}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"41": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.versions.create",
			"models.applications.version.update",
			"models.chat.messages.create",
		},
	}}

	h := NewHandler(nil, nil, &stubPipelineStartUseCase{}, perms,
		WithPipelineDraftStore(draftStore),
		WithBuilderChangesetStore(csStore),
		WithBuilderAuditRecorder(auditRec),
	)
	h.internalApplications = apps
	h.internalToolkits = toolkits

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "41", UserID: "41"})))
		})
	})
	r.Post("/app/{projectID}/mcp/*", h.Endpoint)

	call := func(toolName string, args map[string]any) (bool, map[string]any) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      toolName,
				"arguments": args,
			},
		})
		return decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/7/mcp/elitea_core/builder", string(payload))))
	}

	// 1. draft_pipeline_init
	isErr, initRes := call("draft_pipeline_init", map[string]any{
		"name":        "OrdersETL",
		"description": "Paginated ETL pipeline",
		"trigger":     "chat",
		"state": map[string]any{
			"cursor":   "str",
			"raw_page": "dict",
			"items":    "list",
			"enriched": map[string]any{"type": "list", "reducer": "append"},
			"has_more": map[string]any{"type": "bool", "value": false},
			"summary":  "str",
		},
	})
	if isErr || initRes["revision"] != float64(1) {
		t.Fatalf("draft_pipeline_init failed: isErr=%v res=%+v", isErr, initRes)
	}
	draftID := initRes["draft_id"].(string)

	// 2. add_or_update_nodes batch 1 (code)
	isErr, batch1 := call("add_or_update_nodes", map[string]any{
		"draft_id":          draftID,
		"expected_revision": 1,
		"nodes": []any{
			map[string]any{
				"id":       "extract",
				"type":     "code",
				"language": "python",
				"code": map[string]any{
					"type":  "fixed",
					"value": "return {'items': [1, 2], 'has_more': False}",
				},
				"input":  []any{"raw_page"},
				"output": []any{"items", "has_more"},
			},
		},
	})
	if isErr || batch1["revision"] != float64(2) {
		t.Fatalf("batch 1 failed: isErr=%v res=%+v", isErr, batch1)
	}

	// 3. add_or_update_nodes batch 2 (llm worker + map + aggregate + router)
	isErr, batch2 := call("add_or_update_nodes", map[string]any{
		"draft_id":          draftID,
		"expected_revision": 2,
		"nodes": []any{
			map[string]any{
				"id":   "enrich_item",
				"type": "llm",
				"input_mapping": map[string]any{
					"prompt": map[string]any{"type": "fstring", "value": "Process {item}"},
				},
				"input":  []any{"item"},
				"output": []any{"summary"},
			},
			map[string]any{
				"id":              "enrich_map",
				"type":            "map",
				"worker":          "enrich_item",
				"source":          "items",
				"item":            "item",
				"index":           "idx",
				"outputs":         []any{"summary"},
				"destination":     "enriched",
				"max_items":       50,
				"max_concurrency": 4,
				"on_error":        "continue",
				"join":            "append",
			},
			map[string]any{
				"id":     "agg_total",
				"type":   "aggregate",
				"source": "enriched",
				"operations": []any{
					map[string]any{"operation": "count_rows", "output": "summary"},
				},
				"output": []any{"summary"},
			},
			map[string]any{
				"id":             "check_more",
				"type":           "router",
				"condition":      "{% if has_more %}extract{% else %}END{% endif %}",
				"routes":         []any{"extract"},
				"default_output": "END",
				"input":          []any{"has_more"},
			},
		},
	})
	if isErr || batch2["revision"] != float64(3) || batch2["total_nodes"] != float64(5) {
		t.Fatalf("batch 2 failed: isErr=%v res=%+v", isErr, batch2)
	}

	// 4. connect_edges
	isErr, connRes := call("connect_edges", map[string]any{
		"draft_id":          draftID,
		"expected_revision": 3,
		"entry_point":       "extract",
		"edges": []any{
			map[string]any{"from": "extract", "to": "enrich_map", "kind": "transition"},
			map[string]any{"from": "enrich_map", "to": "agg_total", "kind": "transition"},
			map[string]any{"from": "agg_total", "to": "check_more", "kind": "transition"},
			map[string]any{"from": "check_more", "to": "extract", "kind": "route"},
			map[string]any{"from": "check_more", "to": "END", "kind": "default_output"},
		},
	})
	if isErr || connRes["revision"] != float64(4) {
		t.Fatalf("connect_edges failed: isErr=%v res=%+v", isErr, connRes)
	}
	topo, _ := connRes["topology_summary"].(map[string]any)
	if topo["paths_to_end"] != true || topo["node_count"] != float64(5) {
		t.Fatalf("unexpected topology_summary: %+v", topo)
	}

	// 5. validate_pipeline_yaml
	isErr, valRes := call("validate_pipeline_yaml", map[string]any{"draft_id": draftID})
	if isErr || valRes["ok"] != true {
		t.Fatalf("validate_pipeline_yaml failed: isErr=%v res=%+v", isErr, valRes)
	}
	sha, _ := valRes["instructions_sha256"].(string)
	if len(sha) != 64 {
		t.Fatalf("expected 64-hex instructions_sha256, got %q", sha)
	}

	// 6. save_pipeline (create) -> links builder_changesets & emits audit.Event
	isErr, saveRes := call("save_pipeline", map[string]any{
		"draft_id":          draftID,
		"expected_revision": 4,
		"mode":              "create",
	})
	if isErr || saveRes["status"] != "saved" || saveRes["application_id"] != float64(701) {
		t.Fatalf("save_pipeline create failed: isErr=%v res=%+v", isErr, saveRes)
	}
	csID, _ := saveRes["changeset_id"].(string)
	cs, _ := csStore.Get(context.Background(), 7, csID)
	if cs == nil || !cs.Applied || cs.EntityType != "pipeline" {
		t.Fatalf("expected applied pipeline changeset, got %+v", cs)
	}
	if len(auditRec.events) != 1 || auditRec.events[0].Action != "builder_apply:pipeline:save_create" {
		t.Fatalf("expected builder_apply audit event, got %+v", auditRec.events)
	}

	// 7. Clone existing pipeline into a draft -> modify -> save_pipeline update_draft (creates backup version)
	isErr, cloneRes := call("draft_pipeline_init", map[string]any{
		"application_id": 501,
		"version_id":     601,
	})
	if isErr || cloneRes["node_count"] != float64(1) {
		t.Fatalf("clone draft_pipeline_init failed: isErr=%v res=%+v", isErr, cloneRes)
	}
	cloneID := cloneRes["draft_id"].(string)
	isErr, updSave := call("save_pipeline", map[string]any{
		"draft_id":          cloneID,
		"expected_revision": 1,
		"mode":              "update_draft",
	})
	if isErr || updSave["backup_version_id"] != float64(602) {
		t.Fatalf("save_pipeline update_draft failed: isErr=%v res=%+v", isErr, updSave)
	}

	// 8. run_pipeline dispatches via StartCurrentApplication (here stub returns ErrUnsupportedCurrentAgentStart -> error status)
	isErrRun, runRes := call("run_pipeline", map[string]any{
		"application_id": 501,
		"task":           "Run ETL",
		"input_state":    map[string]any{"query": "orders"},
	})
	if !isErrRun || runRes["status"] != "error" {
		t.Fatalf("expected run_pipeline to reach start seam and surface typed error, got isErr=%v res=%+v", isErrRun, runRes)
	}
}

func TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix(t *testing.T) {
	draftStore := NewMemoryPipelineDraftStore()
	csStore := NewMemoryBuilderChangesetStore()
	apps := &stubPipelineAppExecutor{
		apps: []map[string]any{{"id": 501, "name": "RealAgent"}},
	}
	toolkits := &stubPipelineToolkitExecutor{
		toolkits: []map[string]any{{"id": 11, "name": "real_jira"}},
	}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"41": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.versions.create",
			"models.applications.version.update",
			"models.chat.messages.create",
		},
		"42": { // Viewer (read-only)
			"models.applications.applications.list",
			"models.applications.application.details",
		},
		"43": { // Other project member with write rights (cannot touch 41's drafts!)
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.version.update",
		},
	}}

	h := NewHandler(nil, nil, nil, perms,
		WithPipelineDraftStore(draftStore),
		WithBuilderChangesetStore(csStore),
	)
	h.internalApplications = apps
	h.internalToolkits = toolkits

	makeRouter := func(userID string, oboOps []string) chi.Router {
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if userID != "" {
					ctx := auth.ContextWithUser(r.Context(), auth.User{ID: userID, UserID: userID})
					if len(oboOps) > 0 {
						uid := int64(41)
						if userID == "42" {
							uid = 42
						}
						ctx = ContextWithInternalOBOClaims(ctx, InternalOBOClaims{
							Version:           1,
							Ctx:               "ctx-matrix",
							ActorUserID:       uid,
							ProjectID:         7,
							AllowedOperations: oboOps,
							Epoch:             1,
						})
					}
					r = r.WithContext(ctx)
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Post("/app/{projectID}/mcp/*", h.Endpoint)
		return r
	}

	callAs := func(userID string, oboOps []string, toolName string, args map[string]any) (bool, map[string]any) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": args},
		})
		return decodeBuilderResultText(t, resultOf(t, post(t, makeRouter(userID, oboOps), "/app/7/mcp/elitea_core/builder", string(payload))))
	}

	// Owner creates a draft.
	isErr, initRes := callAs("41", nil, "draft_pipeline_init", map[string]any{
		"name":    "GuardPipe",
		"trigger": "schedule",
		"state":   map[string]any{"query": "str"},
	})
	if isErr {
		t.Fatalf("owner init failed: %+v", initRes)
	}
	draftID := initRes["draft_id"].(string)

	// 1. Atomic batch refusal cases: revision must remain 1 across ALL failures.
	badBatches := []struct {
		name string
		node map[string]any
	}{
		{"refused_node_type_loop", map[string]any{"id": "n1", "type": "loop"}},
		{"hitl_on_schedule_trigger", map[string]any{"id": "n1", "type": "hitl"}},
		{"http_timeout_over_30s", map[string]any{"id": "n1", "type": "http", "revision": 2, "operation": "api.get", "request": map[string]any{}, "response": map[string]any{}, "output": []any{"query"}, "settings": map[string]any{"timeout_ms": 45000}}},
		{"jinja_dunder_blocked", map[string]any{"id": "n1", "type": "state_modifier", "template": "{{ query.__class__ }}", "output": []any{"query"}}},
		{"jinja_unclosed_tag", map[string]any{"id": "n1", "type": "state_modifier", "template": "{% if query %}ok", "output": []any{"query"}}},
		{"jinja_undeclared_var", map[string]any{"id": "n1", "type": "router", "condition": "{% if missing_var %}END{% else %}END{% endif %}", "routes": []any{}}},
		{"fstring_undeclared_var", map[string]any{"id": "n1", "type": "llm", "input_mapping": map[string]any{"prompt": map[string]any{"type": "fstring", "value": "Hi {ghost_var}"}}}},
		{"code_unbalanced_brace", map[string]any{"id": "n1", "type": "code", "language": "python", "code": map[string]any{"type": "fixed", "value": "def f():\n  x = (1 + 2"}}},
		{"hallucinated_toolkit", map[string]any{"id": "n1", "type": "toolkit", "toolkit_name": "fake_github", "tool": "list_issues"}},
		{"hallucinated_agent", map[string]any{"id": "n1", "type": "agent", "tool": "NonExistentAgent", "input_mapping": map[string]any{"task": map[string]any{"type": "variable", "value": "query"}}}},
	}
	for _, tc := range badBatches {
		t.Run(tc.name, func(t *testing.T) {
			badErr, badMap := callAs("41", nil, "add_or_update_nodes", map[string]any{
				"draft_id":          draftID,
				"expected_revision": 1,
				"nodes": []any{
					map[string]any{"id": "good_one", "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}},
					tc.node,
				},
			})
			if !badErr || badMap["status"] != "invalid" {
				t.Fatalf("%s: expected invalid atomic batch refusal, got isErr=%v %+v", tc.name, badErr, badMap)
			}
			encoded, _ := json.Marshal(badMap)
			if len(encoded) > 1500 {
				t.Fatalf("%s: error feedback exceeded 1500 chars (%d)", tc.name, len(encoded))
			}
			// Verify revision is still 1!
			sess, err := draftStore.Get(context.Background(), 7, 41, draftID, time.Now().UTC())
			if err != nil || sess.Revision != 1 {
				t.Fatalf("%s: expected atomic rollback to rev 1, got sess=%+v err=%v", tc.name, sess, err)
			}
		})
	}

	// 2. Batch > 16 nodes refused at schema boundary; > 128 total nodes refused atomically.
	over16 := make([]any, 17)
	for i := range over16 {
		over16[i] = map[string]any{"id": fmt.Sprintf("n_%d", i), "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}}
	}
	if err17, _ := callAs("41", nil, "add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": 1, "nodes": over16,
	}); !err17 {
		t.Fatal("expected >16 nodes per batch to be refused")
	}

	// Add 128 valid nodes in batches of 16, then 129th must be refused.
	rev := 1
	for b := 0; b < 8; b++ {
		batch := make([]any, 16)
		for j := 0; j < 16; j++ {
			batch[j] = map[string]any{"id": fmt.Sprintf("node_%03d", b*16+j), "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}}
		}
		bErr, bRes := callAs("41", nil, "add_or_update_nodes", map[string]any{
			"draft_id": draftID, "expected_revision": rev, "nodes": batch,
		})
		if bErr {
			t.Fatalf("batch %d failed: %+v", b, bRes)
		}
		rev++
	}
	if over128Err, _ := callAs("41", nil, "add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": rev,
		"nodes": []any{map[string]any{"id": "node_129", "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}}},
	}); !over128Err {
		t.Fatal("expected 129th total node to be refused")
	}

	// 3. Stale expected_revision CAS returns conflict.
	staleErr, staleRes := callAs("41", nil, "connect_edges", map[string]any{
		"draft_id": draftID, "expected_revision": 1, "entry_point": "node_000", "edges": []any{},
	})
	if !staleErr || staleRes["status"] != "conflict" {
		t.Fatalf("expected 409 conflict on stale expected_revision, got isErr=%v %+v", staleErr, staleRes)
	}

	// 4. YAML alias/anchor bomb & deep nesting amplification checks in validate_pipeline_yaml.
	aliasBomb := "entry_point: n1\nnodes:\n  - id: n1\n    type: state_modifier\n    template: ok\nstate:\n  a: &a [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]\n  b: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]\n  c: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b, *b]\n  d: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c, *c]\n  e: &e [*d, *d, *d, *d, *d, *d, *d, *d, *d, *d]\n"
	_, bombRes := callAs("41", nil, "validate_pipeline_yaml", map[string]any{"yaml": aliasBomb})
	if bombRes["ok"] != false {
		t.Fatalf("expected YAML alias bomb to fail validation, got %+v", bombRes)
	}
	deepYAML := "entry_point: n1\nnodes:\n  - id: n1\n    type: state_modifier\n    template: ok\nstate:\n  x: " + strings.Repeat("[", 70) + "1" + strings.Repeat("]", 70) + "\n"
	_, deepRes := callAs("41", nil, "validate_pipeline_yaml", map[string]any{"yaml": deepYAML})
	if deepRes["ok"] != false {
		t.Fatalf("expected >64 depth YAML to fail validation, got %+v", deepRes)
	}

	// 5. CREDENTIALS_VIA_FORM refusal on raw secrets (while {{secret.KEY}} passes).
	secErr, secRes := callAs("41", nil, "draft_pipeline_init", map[string]any{
		"name":        "BadSecretPipe",
		"description": "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.secretpayload",
	})
	if !secErr || secRes["code"] != ErrCodeCredentialsViaForm {
		t.Fatalf("expected CREDENTIALS_VIA_FORM refusal, got isErr=%v %+v", secErr, secRes)
	}

	// 6. §3a Authorization matrix (owner, viewer, other user, foreign project, unauth, OBO token scopes).
	// Unauthenticated refused:
	if uErr, _ := callAs("", nil, "draft_pipeline_init", map[string]any{"name": "X"}); !uErr {
		t.Fatal("unauthenticated draft_pipeline_init must fail")
	}
	// Foreign project actor (77) refused:
	if fErr, _ := callAs("77", nil, "validate_pipeline_yaml", map[string]any{"yaml": "entry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: ok\n"}); !fErr {
		t.Fatal("foreign actor validate_pipeline_yaml must fail")
	}
	// Viewer (42) allowed validate_pipeline_yaml(yaml), refused draft_pipeline_init & save_pipeline:
	if vErr, vRes := callAs("42", nil, "validate_pipeline_yaml", map[string]any{"yaml": "entry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: ok\n"}); vErr || vRes["ok"] != true {
		t.Fatalf("viewer validate_pipeline_yaml should pass, got isErr=%v %+v", vErr, vRes)
	}
	if vErr, _ := callAs("42", nil, "draft_pipeline_init", map[string]any{"name": "ViewerDraft"}); !vErr {
		t.Fatal("viewer draft_pipeline_init must be refused")
	}
	// Other user (43) in same project CANNOT access/mutate owner (41)'s draft (uniform 404):
	if oErr, oRes := callAs("43", nil, "add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": rev,
		"nodes": []any{map[string]any{"id": "hijack", "type": "state_modifier", "template": "x"}},
	}); !oErr || !strings.Contains(fmt.Sprint(oRes), "not found") {
		t.Fatalf("other user must get uniform not found on owner's draft, got isErr=%v %+v", oErr, oRes)
	}
	// OBO Read-only token allows validate_pipeline_yaml, refuses draft_pipeline_init & run_pipeline:
	if roErr, _ := callAs("41", []string{OBOOpRead}, "validate_pipeline_yaml", map[string]any{"draft_id": draftID}); roErr {
		t.Fatal("OBO read token should allow validate_pipeline_yaml")
	}
	if roErr, _ := callAs("41", []string{OBOOpRead}, "draft_pipeline_init", map[string]any{"name": "X"}); !roErr {
		t.Fatal("OBO read token must refuse draft_pipeline_init")
	}
	// OBO Build token refuses run_pipeline (needs run):
	if bErr, _ := callAs("41", []string{OBOOpBuild}, "run_pipeline", map[string]any{"application_id": 501, "task": "go"}); !bErr {
		t.Fatal("OBO build-only token must refuse run_pipeline")
	}
	// OBO Run-only token refuses save_pipeline (needs build):
	if rErr, _ := callAs("41", []string{OBOOpRun}, "save_pipeline", map[string]any{"draft_id": draftID, "expected_revision": rev, "mode": "create"}); !rErr {
		t.Fatal("OBO run-only token must refuse save_pipeline")
	}
}
