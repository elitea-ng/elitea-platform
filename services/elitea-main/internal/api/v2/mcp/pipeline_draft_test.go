package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type stubPipelineToolkitExecutor struct {
	toolkits []map[string]any
	err      error
	status   int
}

func (s *stubPipelineToolkitExecutor) Execute(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, _ internalToolkitOperation, args map[string]any) (internalApplicationExecution, error) {
	if s.err != nil {
		return internalApplicationExecution{}, s.err
	}
	if s.status >= http.StatusBadRequest {
		return jsonExecution(s.status, map[string]any{"error": "toolkit list failed"})
	}
	offset := 0
	if off, ok := integerArg(args["offset"]); ok && off > 0 {
		offset = int(off)
	}
	limit := len(s.toolkits)
	if lim, ok := integerArg(args["limit"]); ok && lim > 0 {
		limit = int(lim)
	}
	if offset >= len(s.toolkits) {
		return jsonExecution(http.StatusOK, map[string]any{"rows": []map[string]any{}})
	}
	end := offset + limit
	if end > len(s.toolkits) {
		end = len(s.toolkits)
	}
	return jsonExecution(http.StatusOK, map[string]any{"rows": s.toolkits[offset:end]})
}

type stubPipelineAppExecutor struct {
	mu           sync.Mutex
	apps         []map[string]any
	created      []map[string]any
	patched      []map[string]any
	newVersions  []map[string]any
	relations    []map[string]any
	instructions string
	agentTypes   map[string]string
}

func (s *stubPipelineAppExecutor) Execute(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, op internalApplicationOperation, args map[string]any) (internalApplicationExecution, error) {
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
		appID := guidText(501)
		if given, ok := args["application_id"].(string); ok && given != "" {
			appID = given
		}
		agentType := "pipeline"
		if s.agentTypes != nil {
			if at, ok := s.agentTypes[appID]; ok {
				agentType = at
			}
		}
		return jsonExecution(http.StatusOK, map[string]any{
			"id":          appID,
			"name":        "ExistingPipe",
			"description": "Existing pipeline",
			"version_details": map[string]any{
				"id":                  guidText(601),
				"name":                "base",
				"agent_type":          agentType,
				"instructions":        instr,
				"instructions_sha256": instructionsSHA256(instr),
			},
		})
	case internalCreateApplication:
		s.created = append(s.created, args)
		return jsonExecution(http.StatusCreated, map[string]any{
			"id":                 guidText(701),
			"default_version_id": guidText(801),
			"name":               args["name"],
			"version_details": map[string]any{
				"id":         guidText(801),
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
			"backup_version_id": guidText(602),
			"instructions":      s.instructions,
		})
	case internalCreateVersion:
		s.newVersions = append(s.newVersions, args)
		return jsonExecution(http.StatusCreated, map[string]any{
			"id":         guidText(802),
			"name":       args["name"],
			"agent_type": "pipeline",
		})
	case internalUpdateAgentRelation:
		s.relations = append(s.relations, args)
		return jsonExecution(http.StatusCreated, map[string]any{
			"application_id": args["application_id"],
			"version_id":     args["version_id"],
			"has_relation":   args["has_relation"],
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
			{"id": guidText(501), "name": "ExistingPipe", "description": "helper", "default_version_id": guidText(601)},
		},
	}
	toolkits := &stubPipelineToolkitExecutor{
		toolkits: []map[string]any{
			{"id": guidText(11), "name": "orders_toolkit", "type": "openapi"},
		},
	}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.versions.create",
			"models.applications.version.update",
			"models.chat.messages.create",
		},
	}}

	startStub := &stubPipelineStartUseCase{}
	h := NewHandler(nil, nil, startStub, perms,
		WithPipelineDraftStore(draftStore),
		WithBuilderChangesetStore(csStore),
		WithBuilderAuditRecorder(auditRec),
	)
	h.internalApplications = apps
	h.internalToolkits = toolkits

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})))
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
		return decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", string(payload))))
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
					"value": "{'items': [1, 2], 'has_more': False}",
				},
				"input":             []any{"raw_page"},
				"output":            []any{"items", "has_more"},
				"structured_output": true,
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
					"task": map[string]any{"type": "fstring", "value": "Process {item}"},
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

	// 6. save_pipeline (create) -> links builder_changesets, persists application_id/version_id on draft, & emits audit.Event
	isErr, saveRes := call("save_pipeline", map[string]any{
		"draft_id":          draftID,
		"expected_revision": 4,
		"mode":              "create",
	})
	if isErr || saveRes["status"] != "saved" || saveRes["application_id"] != guidText(701) || saveRes["version_id"] != guidText(801) {
		t.Fatalf("save_pipeline create failed: isErr=%v res=%+v", isErr, saveRes)
	}
	savedSess, err := draftStore.Get(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), draftID, time.Now().UTC())
	if err != nil || savedSess.ApplicationID == nil || *savedSess.ApplicationID != objectids.ApplicationIDFromTestNumber(701) || savedSess.VersionID == nil || *savedSess.VersionID != objectids.ApplicationVersionIDFromTestNumber(801) {
		t.Fatalf("expected saved application_id=701 & version_id=801 persisted on draft session, got sess=%+v err=%v", savedSess, err)
	}
	csID, _ := saveRes["changeset_id"].(string)
	cs, _ := csStore.Get(context.Background(), objectids.ProjectIDFromTestNumber(7), csID)
	if cs == nil || !cs.Applied || cs.EntityType != "pipeline" {
		t.Fatalf("expected applied pipeline changeset, got %+v", cs)
	}
	if len(auditRec.events) != 1 || auditRec.events[0].Action != "builder_apply:pipeline:save_create" {
		t.Fatalf("expected builder_apply audit event, got %+v", auditRec.events)
	}

	// 6b. run_pipeline(draft_id=...) without explicit application_id resolves persisted target IDs!
	var observedTool Tool
	h.pipelineRunHook = func(_ context.Context, _ string, _ objectids.ProjectID, _ objectids.UserID, tool Tool, _ string) map[string]any {
		observedTool = tool
		return map[string]any{
			"isError": false,
			"content": []map[string]any{{"type": "text", "text": "ETL batch completed"}},
		}
	}
	isErrDraftRun, draftRunRes := call("run_pipeline", map[string]any{
		"draft_id": draftID,
		"task":     "Run created draft",
	})
	if isErrDraftRun || draftRunRes["application_id"] != guidText(701) || draftRunRes["version_id"] != guidText(801) || draftRunRes["output"] != "ETL batch completed" {
		t.Fatalf("expected run_pipeline(draft_id) to resolve (701, 801) and return output, got isErr=%v res=%+v", isErrDraftRun, draftRunRes)
	}
	if observedTool.applicationID != objectids.ApplicationIDFromTestNumber(701) || observedTool.applicationVersionID != objectids.ApplicationVersionIDFromTestNumber(801) {
		t.Fatalf("expected runner to receive (701, 801), got (%s, %s)", observedTool.applicationID, observedTool.applicationVersionID)
	}
	h.pipelineRunHook = nil

	// 7. Clone existing pipeline into a draft -> modify -> save_pipeline update_draft (creates backup version)
	isErr, cloneRes := call("draft_pipeline_init", map[string]any{
		"application_id": guidText(501),
		"version_id":     guidText(601),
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
	if isErr || updSave["backup_version_id"] != guidText(602) {
		t.Fatalf("save_pipeline update_draft failed: isErr=%v res=%+v", isErr, updSave)
	}

	// 8. run_pipeline dispatches via StartCurrentApplication (here stub returns ErrUnsupportedCurrentAgentStart -> error status)
	isErrRun, runRes := call("run_pipeline", map[string]any{
		"application_id": guidText(501),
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
		apps:       []map[string]any{{"id": guidText(501), "name": "RealAgent"}},
		agentTypes: map[string]string{guidText(901): "classic"},
	}
	toolkits := &stubPipelineToolkitExecutor{
		toolkits: []map[string]any{{"id": guidText(11), "name": "real_jira"}},
	}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.versions.create",
			"models.applications.version.update",
			"models.chat.messages.create",
		},
		"00000000-0000-0000-0000-000000000042": { // Viewer (read-only)
			"models.applications.applications.list",
			"models.applications.application.details",
		},
		"00000000-0000-0000-0000-000000000043": { // Other project member with write rights (cannot touch 41's drafts!)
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
						uid := objectids.UserIDFromTestNumber(41)
						if userID == "00000000-0000-0000-0000-000000000042" {
							uid = objectids.UserIDFromTestNumber(42)
						}
						ctx = ContextWithInternalOBOClaims(ctx, InternalOBOClaims{
							Version:           1,
							Ctx:               "ctx-matrix",
							ActorUserID:       uid,
							ProjectID:         objectids.ProjectIDFromTestNumber(7),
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
		return decodeBuilderResultText(t, resultOf(t, post(t, makeRouter(userID, oboOps), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", string(payload))))
	}

	// Owner creates a draft.
	isErr, initRes := callAs("00000000-0000-0000-0000-000000000041", nil, "draft_pipeline_init", map[string]any{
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
		{"jinja_filter_arg_undeclared_var", map[string]any{"id": "n1", "type": "state_modifier", "template": "{{ query | default(undeclared_fallback) }}", "output": []any{"query"}}},
		{"jinja_filter_trailing_clause_undeclared_var", map[string]any{"id": "n1", "type": "router", "condition": "{% if query | length > undeclared_limit %}END{% else %}END{% endif %}", "routes": []any{}}},
		{"fstring_undeclared_var", map[string]any{"id": "n1", "type": "llm", "input_mapping": map[string]any{"task": map[string]any{"type": "fstring", "value": "Hi {ghost_var}"}}}},
		{"code_unbalanced_brace", map[string]any{"id": "n1", "type": "code", "language": "python", "code": map[string]any{"type": "fixed", "value": "def f():\n  x = (1 + 2"}}},
		{"hallucinated_toolkit", map[string]any{"id": "n1", "type": "toolkit", "toolkit_name": "fake_github", "tool": "list_issues"}},
		{"hallucinated_agent", map[string]any{"id": "n1", "type": "agent", "tool": "NonExistentAgent", "input_mapping": map[string]any{"task": map[string]any{"type": "variable", "value": "query"}}}},
	}
	for _, tc := range badBatches {
		t.Run(tc.name, func(t *testing.T) {
			badErr, badMap := callAs("00000000-0000-0000-0000-000000000041", nil, "add_or_update_nodes", map[string]any{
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
			sess, err := draftStore.Get(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), draftID, time.Now().UTC())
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
	if err17, _ := callAs("00000000-0000-0000-0000-000000000041", nil, "add_or_update_nodes", map[string]any{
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
		bErr, bRes := callAs("00000000-0000-0000-0000-000000000041", nil, "add_or_update_nodes", map[string]any{
			"draft_id": draftID, "expected_revision": rev, "nodes": batch,
		})
		if bErr {
			t.Fatalf("batch %d failed: %+v", b, bRes)
		}
		rev++
	}
	if over128Err, _ := callAs("00000000-0000-0000-0000-000000000041", nil, "add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": rev,
		"nodes": []any{map[string]any{"id": "node_129", "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}}},
	}); !over128Err {
		t.Fatal("expected 129th total node to be refused")
	}

	// 3. Stale expected_revision CAS returns conflict.
	staleErr, staleRes := callAs("00000000-0000-0000-0000-000000000041", nil, "connect_edges", map[string]any{
		"draft_id": draftID, "expected_revision": 1, "entry_point": "node_000", "edges": []any{},
	})
	if !staleErr || staleRes["status"] != "conflict" {
		t.Fatalf("expected 409 conflict on stale expected_revision, got isErr=%v %+v", staleErr, staleRes)
	}

	// 4. YAML alias/anchor bomb & deep nesting amplification checks in validate_pipeline_yaml.
	aliasBomb := "entry_point: n1\nnodes:\n  - id: n1\n    type: state_modifier\n    template: ok\nstate:\n  a: &a [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]\n  b: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]\n  c: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b, *b]\n  d: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c, *c]\n  e: &e [*d, *d, *d, *d, *d, *d, *d, *d, *d, *d]\n"
	_, bombRes := callAs("00000000-0000-0000-0000-000000000041", nil, "validate_pipeline_yaml", map[string]any{"yaml": aliasBomb})
	if bombRes["ok"] != false {
		t.Fatalf("expected YAML alias bomb to fail validation, got %+v", bombRes)
	}
	deepYAML := "entry_point: n1\nnodes:\n  - id: n1\n    type: state_modifier\n    template: ok\nstate:\n  x: " + strings.Repeat("[", 70) + "1" + strings.Repeat("]", 70) + "\n"
	_, deepRes := callAs("00000000-0000-0000-0000-000000000041", nil, "validate_pipeline_yaml", map[string]any{"yaml": deepYAML})
	if deepRes["ok"] != false {
		t.Fatalf("expected >64 depth YAML to fail validation, got %+v", deepRes)
	}

	// 5. CREDENTIALS_VIA_FORM refusal on raw secrets (while {{secret.KEY}} passes).
	secErr, secRes := callAs("00000000-0000-0000-0000-000000000041", nil, "draft_pipeline_init", map[string]any{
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
	if fErr, _ := callAs("00000000-0000-0000-0000-000000000077", nil, "validate_pipeline_yaml", map[string]any{"yaml": "entry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: ok\n"}); !fErr {
		t.Fatal("foreign actor validate_pipeline_yaml must fail")
	}
	// Viewer (42) allowed validate_pipeline_yaml(yaml), refused draft_pipeline_init & save_pipeline:
	if vErr, vRes := callAs("00000000-0000-0000-0000-000000000042", nil, "validate_pipeline_yaml", map[string]any{"yaml": "entry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: ok\n"}); vErr || vRes["ok"] != true {
		t.Fatalf("viewer validate_pipeline_yaml should pass, got isErr=%v %+v", vErr, vRes)
	}
	if vErr, _ := callAs("00000000-0000-0000-0000-000000000042", nil, "draft_pipeline_init", map[string]any{"name": "ViewerDraft"}); !vErr {
		t.Fatal("viewer draft_pipeline_init must be refused")
	}
	// Other user (43) in same project CANNOT access/mutate owner (41)'s draft (uniform 404):
	if oErr, oRes := callAs("00000000-0000-0000-0000-000000000043", nil, "add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": rev,
		"nodes": []any{map[string]any{"id": "hijack", "type": "state_modifier", "template": "x"}},
	}); !oErr || !strings.Contains(fmt.Sprint(oRes), "not found") {
		t.Fatalf("other user must get uniform not found on owner's draft, got isErr=%v %+v", oErr, oRes)
	}
	// OBO Read-only token allows validate_pipeline_yaml, refuses draft_pipeline_init & run_pipeline:
	if roErr, _ := callAs("00000000-0000-0000-0000-000000000041", []string{OBOOpRead}, "validate_pipeline_yaml", map[string]any{"draft_id": draftID}); roErr {
		t.Fatal("OBO read token should allow validate_pipeline_yaml")
	}
	if roErr, _ := callAs("00000000-0000-0000-0000-000000000041", []string{OBOOpRead}, "draft_pipeline_init", map[string]any{"name": "X"}); !roErr {
		t.Fatal("OBO read token must refuse draft_pipeline_init")
	}
	// OBO Build token refuses run_pipeline (needs run):
	if bErr, _ := callAs("00000000-0000-0000-0000-000000000041", []string{OBOOpBuild}, "run_pipeline", map[string]any{"application_id": guidText(501), "task": "go"}); !bErr {
		t.Fatal("OBO build-only token must refuse run_pipeline")
	}
	// OBO Run-only token refuses save_pipeline (needs build):
	if rErr, _ := callAs("00000000-0000-0000-0000-000000000041", []string{OBOOpRun}, "save_pipeline", map[string]any{"draft_id": draftID, "expected_revision": rev, "mode": "create"}); !rErr {
		t.Fatal("OBO run-only token must refuse save_pipeline")
	}

	// 7. SEC-W4C-02: Jinja {# comment #} ignored cleanly while Python triple-quoted code strings succeed.
	validCommentAndTripleQuote := `entry_point: mod
state:
  query: str
nodes:
  - id: mod
    type: state_modifier
    template: "{# {{ hidden_comment_var }} #}{{ query | trim }}"
    output: [query]
    transition: py
  - id: py
    type: code
    language: python
    code:
      type: fixed
      value: |
        doc = """docstring with "quotes" and (unclosed [delims"""
        alt = '''single triple with (unclosed'''
        {"query": elitea_state["query"]}
    output: [query]
    transition: END
`
	if _, comRes := callAs("00000000-0000-0000-0000-000000000041", nil, "validate_pipeline_yaml", map[string]any{"yaml": validCommentAndTripleQuote}); comRes["ok"] != true {
		t.Fatalf("Jinja comment + Python triple-quoted strings should validate cleanly, got %+v", comRes)
	}

	// 8. W4C-03: save_pipeline refuses overwriting a classic agent in update_draft & new_version modes.
	_, cInit := callAs("00000000-0000-0000-0000-000000000041", nil, "draft_pipeline_init", map[string]any{
		"name":  "ClassicOverwriteAttempt",
		"state": map[string]any{"query": "str"},
	})
	cDraftID := cInit["draft_id"].(string)
	_, _ = callAs("00000000-0000-0000-0000-000000000041", nil, "add_or_update_nodes", map[string]any{
		"draft_id": cDraftID, "expected_revision": 1,
		"nodes": []any{map[string]any{"id": "step1", "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}, "transition": "END"}},
	})
	_, _ = callAs("00000000-0000-0000-0000-000000000041", nil, "connect_edges", map[string]any{
		"draft_id": cDraftID, "expected_revision": 2, "entry_point": "step1", "edges": []any{},
	})
	for _, saveMode := range []string{"update_draft", "new_version"} {
		clErr, clRes := callAs("00000000-0000-0000-0000-000000000041", nil, "save_pipeline", map[string]any{
			"draft_id": cDraftID, "expected_revision": 3, "mode": saveMode, "application_id": guidText(901), "version_id": guidText(601),
		})
		if !clErr || clRes["status"] != "invalid" || !strings.Contains(fmt.Sprint(clRes["message"]), "not pipeline") {
			t.Fatalf("expected save_pipeline(%s) on classic agent 901 to be refused, got isErr=%v %+v", saveMode, clErr, clRes)
		}
	}

	// 9. W4C-04: connect_edges refuses raw credential material.
	ceErr, ceRes := callAs("00000000-0000-0000-0000-000000000041", nil, "connect_edges", map[string]any{
		"draft_id": cDraftID, "expected_revision": 3, "entry_point": "step1",
		"edges": []any{map[string]any{"from": "step1", "to": "END", "kind": "transition", "route_key": "Authorization: Bearer sk-secret1234567890"}},
	})
	if !ceErr || ceRes["code"] != ErrCodeCredentialsViaForm {
		t.Fatalf("expected connect_edges secret refusal, got isErr=%v %+v", ceErr, ceRes)
	}
}

func TestSavePipelineConcurrentRaceAndW4C04BoundsAndPagination(t *testing.T) {
	draftStore := NewMemoryPipelineDraftStore()
	csStore := NewMemoryBuilderChangesetStore()
	apps := &stubPipelineAppExecutor{
		apps: []map[string]any{{"id": guidText(501), "name": "RealAgent"}},
	}
	// Create 150 toolkits so target toolkit #145 sits beyond limit=100!
	manyToolkits := make([]map[string]any, 150)
	for i := range manyToolkits {
		manyToolkits[i] = map[string]any{"id": i + 1, "name": fmt.Sprintf("tk_%03d", i)}
	}
	toolkits := &stubPipelineToolkitExecutor{toolkits: manyToolkits}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.versions.create",
			"models.applications.version.update",
			"models.chat.messages.create",
		},
	}}
	oversizedOutput := strings.Repeat("A", maxRunPipelineOutputRunes+250)
	startStub := &stubPipelineStartUseCase{}

	h := NewHandler(nil, nil, startStub, perms,
		WithPipelineDraftStore(draftStore),
		WithBuilderChangesetStore(csStore),
	)
	h.internalApplications = apps
	h.internalToolkits = toolkits
	h.pipelineRunHook = func(_ context.Context, _ string, _ objectids.ProjectID, _ objectids.UserID, _ Tool, _ string) map[string]any {
		return map[string]any{
			"isError": false,
			"content": []map[string]any{{"type": "text", "text": oversizedOutput}},
		}
	}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})))
		})
	})
	r.Post("/app/{projectID}/mcp/*", h.Endpoint)

	call := func(toolName string, args map[string]any) (bool, map[string]any) {
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": toolName, "arguments": args},
		})
		return decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", string(payload))))
	}

	_, initRes := call("draft_pipeline_init", map[string]any{"name": "RacePipe", "state": map[string]any{"query": "str"}})
	draftID := initRes["draft_id"].(string)

	// Paginated toolkit lookup beyond limit=100 accepts tk_145 cleanly.
	bErr, bRes := call("add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": 1,
		"nodes": []any{map[string]any{
			"id": "call_tk", "type": "toolkit", "toolkit_name": "tk_145", "tool": "fetch", "transition": "END",
		}},
	})
	if bErr || bRes["revision"] != float64(2) {
		t.Fatalf("expected paginated toolkit tk_145 beyond 100 to succeed, got isErr=%v %+v", bErr, bRes)
	}
	_, _ = call("connect_edges", map[string]any{"draft_id": draftID, "expected_revision": 2, "entry_point": "call_tk", "edges": []any{}})

	// Fail closed when toolkit executor errors (instead of silently passing).
	toolkits.status = http.StatusInternalServerError
	failErr, _ := call("add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": 3,
		"nodes": []any{map[string]any{
			"id": "call_tk2", "type": "toolkit", "toolkit_name": "tk_145", "tool": "fetch", "transition": "END",
		}},
	})
	if !failErr {
		t.Fatal("expected toolkit lookup error to fail closed")
	}
	toolkits.status = 0

	// SEC-W4C-01: Concurrent 8-goroutine save_pipeline at expected_revision=3 -> exactly 1 created, 7 conflicts!
	var wins atomic.Int32
	var conflicts atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			isErr, res := call("save_pipeline", map[string]any{
				"draft_id": draftID, "expected_revision": 3, "mode": "create",
			})
			if !isErr && res["status"] == "saved" {
				wins.Add(1)
			} else if isErr && res["status"] == "conflict" {
				conflicts.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != 7 || len(apps.created) != 1 {
		t.Fatalf("expected exactly 1 save win, 7 conflicts, 1 created app; got wins=%d conflicts=%d created=%d", wins.Load(), conflicts.Load(), len(apps.created))
	}

	// W4C-04: run_pipeline output truncation bound on draft_id run.
	runErr, runRes := call("run_pipeline", map[string]any{"draft_id": draftID, "task": "run oversized"})
	if runErr || runRes["status"] != "completed" || runRes["truncated"] != true {
		t.Fatalf("expected completed truncated run_pipeline response, got isErr=%v %+v", runErr, runRes)
	}
	outStr, _ := runRes["output"].(string)
	if len([]rune(outStr)) > maxRunPipelineOutputRunes {
		t.Fatalf("run_pipeline output exceeded %d runes: %d", maxRunPipelineOutputRunes, len([]rune(outStr)))
	}

	// SEC-W4C-01: post-save CAS failure is explicitly surfaced (never discarded).
	h.pipelineDrafts = &failingTargetCASStore{PipelineDraftStore: draftStore}
	_, initRes2 := call("draft_pipeline_init", map[string]any{"name": "CASFailPipe", "state": map[string]any{"query": "str"}})
	d2 := initRes2["draft_id"].(string)
	_, _ = call("add_or_update_nodes", map[string]any{
		"draft_id": d2, "expected_revision": 1,
		"nodes": []any{map[string]any{"id": "step1", "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}, "transition": "END"}},
	})
	_, _ = call("connect_edges", map[string]any{"draft_id": d2, "expected_revision": 2, "entry_point": "step1", "edges": []any{}})
	casFailErr, casFailRes := call("save_pipeline", map[string]any{"draft_id": d2, "expected_revision": 3, "mode": "create"})
	if !casFailErr || casFailRes["status"] != "conflict" {
		t.Fatalf("expected post-save CAS error to surface explicitly as conflict, got isErr=%v %+v", casFailErr, casFailRes)
	}
}

type failingTargetCASStore struct {
	PipelineDraftStore
}

func (f *failingTargetCASStore) CompareAndSwapWithTarget(
	ctx context.Context,
	projectID objectids.ProjectID, userID objectids.UserID,
	draftID string,
	expectedRevision int,
	nextDoc json.RawMessage,
	applicationID *objectids.ApplicationID, versionID *objectids.ApplicationVersionID,
	now time.Time,
) (*PipelineDraftSession, error) {
	if applicationID != nil || versionID != nil {
		return nil, ErrDraftRevisionConflict
	}
	return f.PipelineDraftStore.CompareAndSwapWithTarget(ctx, projectID, userID, draftID, expectedRevision, nextDoc, applicationID, versionID, now)
}

func TestSavePipelineParsesStringApplicationAndVersionIDs(t *testing.T) {
	draftStore := NewMemoryPipelineDraftStore()
	csStore := NewMemoryBuilderChangesetStore()
	apps := &stubPipelineAppExecutor{}
	toolkits := &stubPipelineToolkitExecutor{}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.versions.create",
			"models.applications.version.update",
		},
	}}
	// Simulate applications.Handler.Create returning JSON string IDs.
	stringIDApps := &stringIDPipelineAppExecutor{stubPipelineAppExecutor: apps}
	h := NewHandler(nil, nil, &stubPipelineStartUseCase{}, perms,
		WithPipelineDraftStore(draftStore),
		WithBuilderChangesetStore(csStore),
	)
	h.internalApplications = stringIDApps
	h.internalToolkits = toolkits

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})))
		})
	})
	r.Post("/app/{projectID}/mcp/*", h.Endpoint)

	call := func(name string, args map[string]any) (bool, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": name, "arguments": args},
		})
		return decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", string(b))))
	}

	_, initRes := call("draft_pipeline_init", map[string]any{"name": "StringIDPipe", "state": map[string]any{"query": "str"}})
	draftID := initRes["draft_id"].(string)
	_, _ = call("add_or_update_nodes", map[string]any{
		"draft_id": draftID, "expected_revision": 1,
		"nodes": []any{map[string]any{"id": "step1", "type": "state_modifier", "template": "{{ query }}", "output": []any{"query"}, "transition": "END"}},
	})
	_, _ = call("connect_edges", map[string]any{"draft_id": draftID, "expected_revision": 2, "entry_point": "step1", "edges": []any{}})
	isErr, saveRes := call("save_pipeline", map[string]any{"draft_id": draftID, "expected_revision": 3, "mode": "create"})
	if isErr || saveRes["status"] != "saved" {
		t.Fatalf("save_pipeline failed: isErr=%v res=%+v", isErr, saveRes)
	}
	if saveRes["application_id"] != guidText(701) || saveRes["version_id"] != guidText(801) {
		t.Fatalf("expected numeric application_id=701 and version_id=801 from string IDs, got %+v", saveRes)
	}
}

func TestValidatePipelineYAML_RejectsDisallowedInputMappingKeys(t *testing.T) {
	badLLM := `
state:
  input: str
  out: str
entry_point: step1
nodes:
  - id: step1
    type: llm
    input_mapping:
      prompt: { type: fstring, value: "Classify {input}" }
    input: [input]
    output: [out]
    transition: END
`
	rLLM := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "bad-llm", "chat", badLLM)
	if rLLM.OK || len(rLLM.Errors) == 0 || rLLM.Errors[0].Rule != "R_LLM_INPUT_MAPPING_KEY" {
		t.Fatalf("expected R_LLM_INPUT_MAPPING_KEY for llm prompt key, got %+v", rLLM)
	}

	goodLLM := `
state:
  input: str
  out: str
entry_point: step1
nodes:
  - id: step1
    type: llm
    input_mapping:
      system: { type: fixed, value: "sys" }
      task: { type: fstring, value: "Classify {input}" }
    input: [input]
    output: [out]
    transition: END
`
	if rGood := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "good-llm", "chat", goodLLM); !rGood.OK {
		t.Fatalf("expected allowed llm input_mapping keys to pass, got %+v", rGood.Errors)
	}

	badPrinter := `
state:
  summary: str
entry_point: show
nodes:
  - id: show
    type: printer
    input_mapping:
      text: { type: variable, value: summary }
    transition: END
`
	rPrinter := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "bad-printer", "chat", badPrinter)
	if rPrinter.OK || len(rPrinter.Errors) == 0 || rPrinter.Errors[0].Rule != "R_PRINTER_INPUT_MAPPING_KEY" {
		t.Fatalf("expected R_PRINTER_INPUT_MAPPING_KEY for printer text key, got %+v", rPrinter)
	}

	goodPrinter := `
state:
  summary: str
entry_point: show
nodes:
  - id: show
    type: printer
    input_mapping:
      printer: { type: variable, value: summary }
    transition: END
`
	if rGoodP := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "good-printer", "chat", goodPrinter); !rGoodP.OK {
		t.Fatalf("expected printer key to pass, got %+v", rGoodP.Errors)
	}
}

func TestValidatePipelineYAML_PythonCodeTopLevelReturnPolicy(t *testing.T) {
	badPy := `
state:
  input: str
  resolution: str
entry_point: format_standard
nodes:
  - id: format_standard
    type: code
    language: python
    code:
      type: fixed
      value: |
        ticket = elitea_state.get("input", "")
        return {"resolution": ticket}
    input: [input]
    output: [resolution]
    transition: END
`
	rBad := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "bad-py", "chat", badPy)
	if rBad.OK || len(rBad.Errors) == 0 || rBad.Errors[0].Rule != "R_CODE_SYNTAX" {
		t.Fatalf("expected R_CODE_SYNTAX for top-level return in Python code node, got %+v", rBad)
	}

	goodExpr := `
state:
  input: str
  resolution: str
entry_point: format_standard
nodes:
  - id: format_standard
    type: code
    language: python
    code:
      type: fixed
      value: |
        def build(val):
            return "ok:" + str(val)
        {"resolution": build(elitea_state.get("input", ""))}
    input: [input]
    output: [resolution]
    transition: END
`
	if rGood := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "good-py", "chat", goodExpr); !rGood.OK {
		t.Fatalf("expected expression + helper return Python code node to pass, got %+v", rGood.Errors)
	}

	multiOut := `
state:
  input: str
  a: str
  b: str
entry_point: split_code
nodes:
  - id: split_code
    type: code
    language: python
    code:
      type: fixed
      value: '{"a": elitea_state.get("input", ""), "b": "ok"}'
    input: [input]
    output: [a, b]
    transition: END
`
	rWarn := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "warn-py", "chat", multiOut)
	if !rWarn.OK || len(rWarn.Warnings) == 0 || rWarn.Warnings[0].Rule != "W_CODE_STRUCTURED_OUTPUT" {
		t.Fatalf("expected W_CODE_STRUCTURED_OUTPUT warning for multi-output code without structured_output: true, got %+v", rWarn)
	}
}

func TestSavePipelineAutoLinksReferencedAgentTools(t *testing.T) {
	setup := func(withRelPerm bool) (*stubPipelineAppExecutor, map[string]any, bool) {
		t.Helper()
		draftStore := NewMemoryPipelineDraftStore()
		csStore := NewMemoryBuilderChangesetStore()
		apps := &stubPipelineAppExecutor{
			apps: []map[string]any{{"id": guidText(1), "name": "w3a-saved-analyst", "agent_type": "agent"}},
		}
		actorPerms := []string{
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.versions.create",
			"models.applications.version.update",
		}
		if withRelPerm {
			actorPerms = append(actorPerms, "models.applications.application_relation.patch")
		}
		perms := &rolePermissionResolver{permsByUser: map[string][]string{"00000000-0000-0000-0000-000000000041": actorPerms}}
		h := NewHandler(nil, nil, &stubPipelineStartUseCase{}, perms,
			WithPipelineDraftStore(draftStore),
			WithBuilderChangesetStore(csStore),
		)
		h.internalApplications = apps
		h.pipelineAgentLookup = func(_ context.Context, projectID objectids.ProjectID, parentAppID objectids.ApplicationID, parentVerID objectids.ApplicationVersionID, alias string) (objectids.ApplicationID, objectids.ApplicationVersionID, bool, error) {
			if projectID == objectids.ProjectIDFromTestNumber(7) && parentAppID == objectids.ApplicationIDFromTestNumber(701) && parentVerID == objectids.ApplicationVersionIDFromTestNumber(801) && alias == "w3a-saved-analyst" {
				return objectids.ApplicationIDFromTestNumber(11), objectids.ApplicationVersionIDFromTestNumber(22), false, nil
			}
			return objectids.ApplicationIDFromTestNumber(0), objectids.ApplicationVersionIDFromTestNumber(0), false, nil
		}

		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})))
			})
		})
		r.Post("/app/{projectID}/mcp/*", h.Endpoint)

		call := func(name string, args map[string]any) (bool, map[string]any) {
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "tools/call",
				"params": map[string]any{"name": name, "arguments": args},
			})
			return decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", string(b))))
		}

		_, initRes := call("draft_pipeline_init", map[string]any{
			"name":  "LinkedAgentPipe",
			"state": map[string]any{"input": "str", "out": "str"},
		})
		draftID := initRes["draft_id"].(string)
		if isErrN, resN := call("add_or_update_nodes", map[string]any{
			"draft_id": draftID, "expected_revision": 1,
			"nodes": []any{map[string]any{
				"id": "call_analyst", "type": "agent", "tool": "w3a-saved-analyst",
				"input":         []any{"input"},
				"input_mapping": map[string]any{"task": map[string]any{"type": "variable", "value": "input"}},
				"output":        []any{"out"},
			}},
		}); isErrN {
			t.Fatalf("add_or_update_nodes failed: %+v", resN)
		}
		if isErrC, resC := call("connect_edges", map[string]any{
			"draft_id": draftID, "expected_revision": 2, "entry_point": "call_analyst",
			"edges": []any{map[string]any{"from": "call_analyst", "to": "END", "kind": "transition"}},
		}); isErrC {
			t.Fatalf("connect_edges failed: %+v", resC)
		}
		isErrS, resS := call("save_pipeline", map[string]any{"draft_id": draftID, "expected_revision": 3, "mode": "create"})
		return apps, resS, isErrS
	}

	appsWithPerm, resWithPerm, errWithPerm := setup(true)
	if errWithPerm || resWithPerm["status"] != "saved" {
		t.Fatalf("expected save_pipeline success with perm, got isErr=%v %+v", errWithPerm, resWithPerm)
	}
	if len(appsWithPerm.relations) != 1 {
		t.Fatalf("expected 1 internalUpdateAgentRelation call, got %+v", appsWithPerm.relations)
	}
	rel := appsWithPerm.relations[0]
	if rel["application_id"] != guidText(11) || rel["version_id"] != guidText(22) ||
		rel["entity_id"] != guidText(701) || rel["entity_version_id"] != guidText(801) || rel["has_relation"] != true {
		t.Fatalf("unexpected relation args: %+v", rel)
	}
	linked, _ := resWithPerm["linked_agents"].([]any)
	if len(linked) != 1 || linked[0] != "w3a-saved-analyst" {
		t.Fatalf("expected linked_agents=[w3a-saved-analyst], got %+v", resWithPerm)
	}

	appsNoPerm, resNoPerm, errNoPerm := setup(false)
	if errNoPerm || resNoPerm["status"] != "saved" {
		t.Fatalf("expected save_pipeline success without relation perm, got isErr=%v %+v", errNoPerm, resNoPerm)
	}
	if len(appsNoPerm.relations) != 0 {
		t.Fatalf("expected fail-closed no relation calls when permission missing, got %+v", appsNoPerm.relations)
	}
	warnings, _ := resNoPerm["link_warnings"].([]any)
	if len(warnings) == 0 {
		t.Fatalf("expected link_warnings when relation permission missing, got %+v", resNoPerm)
	}
}

type stringIDPipelineAppExecutor struct {
	*stubPipelineAppExecutor
}

func (s *stringIDPipelineAppExecutor) Execute(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, operation internalApplicationOperation, args map[string]any) (internalApplicationExecution, error) {
	if operation == internalCreateApplication {
		s.created = append(s.created, args)
		return jsonExecution(http.StatusCreated, map[string]any{
			"id":   guidText(701),
			"name": args["name"],
			"version_details": map[string]any{
				"id":         guidText(801),
				"agent_type": "pipeline",
			},
		})
	}
	return s.stubPipelineAppExecutor.Execute(ctx, projectID, userID, operation, args)
}
