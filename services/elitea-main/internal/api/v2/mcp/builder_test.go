package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type recordingBuilderAudit struct {
	mu     sync.Mutex
	events []audit.Event
}

func (r *recordingBuilderAudit) Record(_ context.Context, event audit.Event) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

type stubBuilderAppExecutor struct {
	mu          sync.Mutex
	calls       []internalApplicationOperation
	createCount atomic.Int32
	updateCount atomic.Int32
	appState    map[string]any
}

func (s *stubBuilderAppExecutor) Execute(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, op internalApplicationOperation, args map[string]any) (internalApplicationExecution, error) {
	s.mu.Lock()
	s.calls = append(s.calls, op)
	app := map[string]any{
		"id":          guidText(101),
		"name":        "Test Agent",
		"description": "Helpful agent",
		"version_details": map[string]any{
			"id":                    guidText(202),
			"name":                  "base",
			"agent_type":            "react",
			"instructions":          "You are helpful.",
			"instructions_sha256":   instructionsSHA256("You are helpful."),
			"llm_settings":          map[string]any{"model_name": "gpt-4o", "max_tokens": 512},
			"conversation_starters": []any{"Hello"},
		},
	}
	if s.appState != nil {
		for k, v := range s.appState {
			app[k] = v
		}
	}
	s.mu.Unlock()

	switch op {
	case internalListApplications:
		return jsonExecution(http.StatusOK, map[string]any{
			"rows": []any{map[string]any{"id": guidText(101), "name": app["name"], "description": app["description"], "default_version_id": guidText(202)}},
		})
	case internalGetApplication:
		return jsonExecution(http.StatusOK, app)
	case internalCreateApplication:
		s.createCount.Add(1)
		return jsonExecution(http.StatusCreated, map[string]any{"id": guidText(102), "name": args["name"], "description": args["description"]})
	case internalPatchInstructions:
		s.updateCount.Add(1)
		return jsonExecution(http.StatusCreated, map[string]any{"id": guidText(202), "backup_version_id": guidText(203), "instructions": args["replacement"]})
	case internalUpdateVersion:
		s.updateCount.Add(1)
		return jsonExecution(http.StatusOK, map[string]any{"id": guidText(202), "backup_version_id": guidText(204)})
	default:
		return jsonExecution(http.StatusOK, map[string]any{"ok": true})
	}
}

type rolePermissionResolver struct {
	permsByUser map[string][]string
}

func (r *rolePermissionResolver) ResolvePermissions(_ context.Context, user auth.User, _ string, projectID string) (auth.PermissionResolution, error) {
	if projectID != guidText(7) && user.ID != "00000000-0000-0000-0000-000000000077" {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(99), Permissions: nil}, nil
	}
	var uid objectids.UserID = objectids.UserIDFromTestNumber(41)
	switch user.ID {
	case "42":
		uid = objectids.UserIDFromTestNumber(42)
	case "43":
		uid = objectids.UserIDFromTestNumber(43)
	case "77":
		uid = objectids.UserIDFromTestNumber(77)
	}
	return auth.PermissionResolution{
		UserID:      uid,
		Permissions: r.permsByUser[user.ID],
	}, nil
}

func decodeBuilderResultText(t *testing.T, result map[string]any) (bool, map[string]any) {
	t.Helper()
	isErr := result["isError"] == true
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("empty MCP content: %+v", result)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return isErr, map[string]any{"raw": text}
	}
	return isErr, decoded
}

func TestUnifiedBuilderSchemasAndCatalog(t *testing.T) {
	tools, err := (postgresToolSource{}).tools(context.Background(), `"p_00000000000000000000000000000007"`, scope{kind: scopeCategory, category: internalBuilderCategory})
	if err != nil {
		t.Fatalf("list builder tools: %v", err)
	}
	if len(tools) != 12 {
		t.Fatalf("expected 12 builder tools, got %d", len(tools))
	}
	propNamePattern := regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
	wantNames := map[string]bool{
		"builder_find": true, "builder_read": true, "builder_propose": true, "builder_apply": true, "builder_ref": true,
		"get_pipeline_docs": true, "draft_pipeline_init": true, "add_or_update_nodes": true,
		"connect_edges": true, "validate_pipeline_yaml": true, "save_pipeline": true, "run_pipeline": true,
	}
	for _, tool := range tools {
		if !wantNames[tool.Name] {
			t.Fatalf("unexpected builder tool %q", tool.Name)
		}
		if tool.InputSchema["additionalProperties"] != false {
			t.Fatalf("tool %s schema must set additionalProperties=false", tool.Name)
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		for k := range props {
			if !propNamePattern.MatchString(k) {
				t.Fatalf("invalid property name %q in %s", k, tool.Name)
			}
		}
		endpointTool := withEndpointProjectSchema(tool)
		endpointProps, _ := endpointTool.InputSchema["properties"].(map[string]any)
		if _, hasProjectID := endpointProps["project_id"]; hasProjectID {
			t.Fatalf("withEndpointProjectSchema did not strip project_id from %s", tool.Name)
		}
	}

	// RegisterBuilderRefDoc hook works for PR 3-D pipeline docs.
	RegisterBuilderRefDoc(BuilderRefDoc{
		Topic:   "pipeline_nodes_test",
		Title:   "Pipeline Nodes",
		Summary: "PR 3-D doc hook",
		Body:    "Supports state/tool/agent/router nodes.",
	})
	doc, _, ok := lookupBuilderRef("pipeline_nodes_test")
	if !ok || doc.Title != "Pipeline Nodes" {
		t.Fatalf("RegisterBuilderRefDoc failed: ok=%v doc=%+v", ok, doc)
	}
}

func TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs(t *testing.T) {
	store := NewMemoryBuilderChangesetStore()
	auditRec := &recordingBuilderAudit{}
	apps := &stubBuilderAppExecutor{}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.version.update",
		},
	}}

	h := NewHandler(nil, nil, nil, perms,
		WithBuilderChangesetStore(store),
		WithBuilderAuditRecorder(auditRec),
	)
	h.internalApplications = apps

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})))
		})
	})
	r.Post("/app/{projectID}/mcp/*", h.Endpoint)

	// 1. Raw secret payloads MUST return CREDENTIALS_VIA_FORM and never write a changeset.
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			"api_key_smuggling",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"create","changes":{"name":"SecretAgent","description":"desc","meta":{"api_key":"sk-live-999"}}}}}`,
		},
		{
			"bearer_header_smuggling",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"operation","op":"call","entity_name":"post_elitea_core_tools","changes":{"settings":{"headers":{"Authorization":"Bearer eyJhbGciOiJIUzI1NiJ9.abc"}}}}}}`,
		},
		{
			"material_in_operation",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"operation","op":"call","entity_name":"post_secrets_secrets","changes":{"name":"MY_TOK","value":"raw-secret"}}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", tc.body))
			isErr, decoded := decodeBuilderResultText(t, res)
			if !isErr || decoded["code"] != ErrCodeCredentialsViaForm {
				t.Fatalf("expected CREDENTIALS_VIA_FORM refusal, got isErr=%v body=%+v", isErr, decoded)
			}
			if len(store.rows) != 0 {
				t.Fatalf("secret smuggling must not store changesets, got %d", len(store.rows))
			}
		})
	}

	// 2. Recursive pipeline self-cycle must fail before storing changeset.
	cycleBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"pipeline","op":"create","changes":{"name":"LoopPipe","instructions":"state: {}\nnodes:\n  - id: self\n    type: agent\n    tool: LoopPipe\nentry_point: self\n"}}}}`
	cycleRes := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", cycleBody))
	if cycleErr, cycleBodyMap := decodeBuilderResultText(t, cycleRes); !cycleErr || !strings.Contains(strings.ToLower(cycleBodyMap["message"].(string)), "cycle") {
		t.Fatalf("expected pipeline cycle rejection, got isErr=%v body=%+v", cycleErr, cycleBodyMap)
	}

	// 3. Valid proposal with {{secret.MY_KEY}} and max_tokens=512 succeeds and deduplicates by fingerprint.
	validBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"create","changes":{"name":"SafeAgent","description":"Safe agent","llm_settings":{"max_tokens":512},"meta":{"token_ref":"{{secret.MY_KEY}}"}}}}}`
	p1 := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", validBody))
	isErr1, d1 := decodeBuilderResultText(t, p1)
	if isErr1 || d1["status"] != "ready" {
		t.Fatalf("expected ready changeset, got isErr=%v %+v", isErr1, d1)
	}
	p2 := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", validBody))
	_, d2 := decodeBuilderResultText(t, p2)
	if d1["changeset_id"] != d2["changeset_id"] {
		t.Fatalf("expected fingerprint deduplication to reuse changeset_id (%v != %v)", d1["changeset_id"], d2["changeset_id"])
	}

	// 4. Ordinary prose mentioning "Basic" / "bearer" must pass builder_propose, whereas
	// explicit headers or plausible token payloads must still be rejected.
	proseBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"create","changes":{"name":"DocsAgent","description":"Basic authentication overview for bearer token flow","instructions":"Basic usage guide:\nExplain bearer access and Authorization: Bearer {{secret.API_TOKEN}}."}}}}`
	proseRes := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", proseBody))
	isErrProse, dProse := decodeBuilderResultText(t, proseRes)
	if isErrProse || dProse["status"] != "ready" {
		t.Fatalf("ordinary Bearer/Basic prose must pass builder_propose, got isErr=%v %+v", isErrProse, dProse)
	}
	for _, secretCase := range []struct {
		name string
		body string
	}{
		{
			"inline_authorization_header",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"create","changes":{"name":"BadDoc","instructions":"Authorization: Bearer inline-demo-token"}}}}`,
		},
		{
			"inline_basic_credentials",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"create","changes":{"name":"BadBasic","instructions":"Use Basic dXNlcjpwYXNz to log in"}}}}`,
		},
	} {
		t.Run(secretCase.name, func(t *testing.T) {
			res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", secretCase.body))
			isErr, decoded := decodeBuilderResultText(t, res)
			if !isErr || decoded["code"] != ErrCodeCredentialsViaForm {
				t.Fatalf("expected CREDENTIALS_VIA_FORM for %s, got isErr=%v %+v", secretCase.name, isErr, decoded)
			}
		})
	}
}

func TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix(t *testing.T) {
	store := NewMemoryBuilderChangesetStore()
	auditRec := &recordingBuilderAudit{}
	apps := &stubBuilderAppExecutor{}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		// 41: owner (all builder rights)
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.version.update",
			"models.applications.applications.delete",
		},
		// 42: read-only member / viewer
		"00000000-0000-0000-0000-000000000042": {
			"models.applications.applications.list",
			"models.applications.application.details",
		},
		// 43: other user in same project with build perms (cannot apply 41's changeset!)
		"00000000-0000-0000-0000-000000000043": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.applications.create",
			"models.applications.version.update",
		},
	}}

	h := NewHandler(nil, nil, nil, perms,
		WithBuilderChangesetStore(store),
		WithBuilderAuditRecorder(auditRec),
	)
	h.internalApplications = apps

	makeRouter := func(userID string) chi.Router {
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if userID != "" {
					r = r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: userID, UserID: userID}))
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Post("/app/{projectID}/mcp/*", h.Endpoint)
		return r
	}

	ownerRouter := makeRouter("00000000-0000-0000-0000-000000000041")

	// Authz matrix on builder_find & builder_propose:
	// - unauthenticated refused
	unauthRes := resultOf(t, post(t, makeRouter(""), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_find","arguments":{"entity_type":"agent"}}}`))
	if unauthRes["isError"] != true {
		t.Fatalf("expected unauthenticated builder_find refusal, got %+v", unauthRes)
	}
	// - viewer (42) allowed builder_find, refused builder_propose
	viewerFind := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000042"), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_find","arguments":{"entity_type":"agent"}}}`))
	if viewerFind["isError"] == true {
		t.Fatalf("expected viewer builder_find allowed, got %+v", viewerFind)
	}
	viewerPropose := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000042"), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"create","changes":{"name":"X","description":"Y"}}}}`))
	if viewerPropose["isError"] != true {
		t.Fatalf("expected viewer builder_propose refused, got %+v", viewerPropose)
	}
	// - foreign-project actor (77) refused builder_find on project 7
	foreignFind := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000077"), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_find","arguments":{"entity_type":"agent"}}}`))
	if foreignFind["isError"] != true {
		t.Fatalf("expected foreign actor refusal, got %+v", foreignFind)
	}

	// Owner proposes a creation changeset.
	prop := resultOf(t, post(t, ownerRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"create","changes":{"name":"ConcurrentAgent","description":"Created once"}}}}`))
	isErr, propMap := decodeBuilderResultText(t, prop)
	if isErr {
		t.Fatalf("owner propose failed: %+v", propMap)
	}
	csID := propMap["changeset_id"].(string)

	// Other user (43) CANNOT apply owner's (41) changeset.
	otherApply := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000043"), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+csID+`"}}}`))
	if otherApply["isError"] != true || apps.createCount.Load() != 0 {
		t.Fatalf("other user must not apply owner changeset: %+v", otherApply)
	}

	// Concurrent 16-goroutine double-claim race on builder_apply: EXACTLY ONE succeeds.
	const workers = 16
	var wg sync.WaitGroup
	var successes atomic.Int32
	var failures atomic.Int32
	var applied atomic.Value
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := resultOf(t, post(t, ownerRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+csID+`"}}}`))
			if res["isError"] == true {
				failures.Add(1)
			} else {
				successes.Add(1)
				applied.Store(res)
			}
		}()
	}
	wg.Wait()
	// #3743: the success names the created agent and where to open it.
	if res, _ := applied.Load().(map[string]any); res != nil {
		_, body := decodeBuilderResultText(t, res)
		if body["link"] != "/app/agents/all/"+guidText(102) || body["entity_type"] != "agent" || body["entity_id"] != guidText(102) {
			t.Fatalf("apply result lacks the entity link: %+v", body)
		}
	}

	if successes.Load() != 1 || failures.Load() != workers-1 {
		t.Fatalf("concurrent double-claim invariant violated: successes=%d failures=%d", successes.Load(), failures.Load())
	}
	if apps.createCount.Load() != 1 {
		t.Fatalf("expected underlying createCount=1, got %d", apps.createCount.Load())
	}
	if len(auditRec.events) != 1 || auditRec.events[0].Action != "builder_apply:agent:create" {
		t.Fatalf("expected 1 audit event for builder_apply:agent:create, got %+v", auditRec.events)
	}

	// Destructive changeset requires confirmed_by = actorID before ClaimApply succeeds.
	delProp := resultOf(t, post(t, ownerRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"delete","entity_id":"00000000-0000-0000-0000-000000000101"}}}`))
	_, delMap := decodeBuilderResultText(t, delProp)
	if delMap["status"] != "needs_confirmation" {
		t.Fatalf("expected destructive delete to require confirmation, got %+v", delMap)
	}
	delID := delMap["changeset_id"].(string)
	unconfirmedApply := resultOf(t, post(t, ownerRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+delID+`"}}}`))
	if unconfirmedApply["isError"] != true {
		t.Fatalf("expected unconfirmed destructive changeset to be refused: %+v", unconfirmedApply)
	}

	// Verify memory store ClaimApply acquires lease once ConfirmedBy matches actor,
	// CompleteApply marks applied=true, and respects TTL.
	ok, err := store.Confirm(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), delID, time.Now().UTC())
	if err != nil || !ok {
		t.Fatalf("confirm failed: ok=%v err=%v", ok, err)
	}
	claimed, err := store.ClaimApply(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), delID, time.Now().UTC())
	if err != nil || claimed == nil || claimed.ApplyingLeaseID == "" || claimed.Applied {
		t.Fatalf("expected ClaimApply after confirmation to acquire lease, got err=%v cs=%+v", err, claimed)
	}
	if err := store.CompleteApply(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), delID, claimed.ApplyingLeaseID, time.Now().UTC()); err != nil {
		t.Fatalf("CompleteApply failed: %v", err)
	}
	doneCS, err := store.Get(context.Background(), objectids.ProjectIDFromTestNumber(7), delID)
	if err != nil || doneCS == nil || !doneCS.Applied || doneCS.AppliedAt == nil {
		t.Fatalf("expected Applied=true and AppliedAt set after CompleteApply, got %+v err=%v", doneCS, err)
	}
	_ = httptest.NewRecorder()
}

func TestBuilderUpdateOptimisticLockPlaybookAndOBO(t *testing.T) {
	store := NewMemoryBuilderChangesetStore()
	auditRec := &recordingBuilderAudit{}
	apps := &stubBuilderAppExecutor{}
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.version.update",
		},
	}}
	h := NewHandler(nil, nil, nil, perms,
		WithBuilderChangesetStore(store),
		WithBuilderAuditRecorder(auditRec),
	)
	h.internalApplications = apps

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})
			if r.Header.Get("X-Test-OBO-ReadOnly") == "1" {
				ctx = ContextWithInternalOBOClaims(ctx, InternalOBOClaims{
					Version:           1,
					Ctx:               "ctx-ro",
					ActorUserID:       objectids.UserIDFromTestNumber(41),
					ProjectID:         objectids.ProjectIDFromTestNumber(7),
					AllowedOperations: []string{OBOOpRead},
					Epoch:             1,
				})
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	r.Post("/app/{projectID}/mcp/*", h.Endpoint)

	// One-time playbook on first builder_find per session, omitted on second.
	postWithSession := func(body string, extra map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Mcp-Session-Id", "sess-playbook-1")
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	_, f1 := decodeBuilderResultText(t, resultOf(t, postWithSession(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_find","arguments":{"entity_type":"agent"}}}`, nil)))
	if _, hasPlaybook := f1["playbook"]; !hasPlaybook {
		t.Fatalf("expected one-time playbook on first builder_find, got %+v", f1)
	}
	_, f2 := decodeBuilderResultText(t, resultOf(t, postWithSession(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_find","arguments":{"entity_type":"agent"}}}`, nil)))
	if _, hasPlaybook := f2["playbook"]; hasPlaybook {
		t.Fatalf("did not expect playbook on repeat builder_find in same session")
	}

	// Read entity -> obtain SHA-256 revision -> stale base_revision must conflict -> matching revision updates with backup.
	_, readMap := decodeBuilderResultText(t, resultOf(t, postWithSession(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_read","arguments":{"entity_type":"agent","entity_id":"00000000-0000-0000-0000-000000000101"}}}`, nil)))
	rev, _ := readMap["revision"].(string)
	if len(rev) != 64 {
		t.Fatalf("expected 64-hex revision, got %q", rev)
	}

	staleProp := resultOf(t, postWithSession(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"update","entity_id":"00000000-0000-0000-0000-000000000101","base_revision":"`+strings.Repeat("0", 64)+`","changes":{"instructions":"Updated instructions"}}}}`, nil))
	isErrStale, staleMap := decodeBuilderResultText(t, staleProp)
	if !isErrStale || staleMap["status"] != "conflict" {
		t.Fatalf("expected conflict on stale base_revision, got %+v", staleMap)
	}

	// Read-only OBO token allows builder_read/builder_find but blocks builder_propose.
	roProp := resultOf(t, postWithSession(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"update","entity_id":"00000000-0000-0000-0000-000000000101","base_revision":"`+rev+`","changes":{"instructions":"Updated instructions"}}}}`,
		map[string]string{"X-Test-OBO-ReadOnly": "1"}))
	if roProp["isError"] != true {
		t.Fatalf("expected read-only OBO token to block builder_propose, got %+v", roProp)
	}

	goodProp := resultOf(t, postWithSession(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"update","entity_id":"00000000-0000-0000-0000-000000000101","base_revision":"`+rev+`","changes":{"instructions":"Updated instructions"}}}}`, nil))
	isErrProp, goodMap := decodeBuilderResultText(t, goodProp)
	if isErrProp || goodMap["status"] != "ready" {
		t.Fatalf("expected ready update proposal, got %+v", goodMap)
	}
	applyRes := resultOf(t, postWithSession(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+goodMap["changeset_id"].(string)+`"}}}`, nil))
	isErrApply, applyMap := decodeBuilderResultText(t, applyRes)
	if isErrApply || applyMap["backup_version_id"] == nil {
		t.Fatalf("expected apply with backup_version_id, got %+v", applyMap)
	}
}

type failingThenSucceedingSkillExecutor struct {
	mu           sync.Mutex
	failNext     bool
	lastUpdate   map[string]any
	description  string
	instructions string
}

func (s *failingThenSucceedingSkillExecutor) Execute(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, op internalSkillOperation, args map[string]any) (internalApplicationExecution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch op {
	case internalListSkills:
		return jsonExecution(http.StatusOK, map[string]any{
			"rows": []any{map[string]any{"id": guidText(55), "name": "deploy-skill", "description": s.description}},
		})
	case internalGetSkill:
		return jsonExecution(http.StatusOK, map[string]any{
			"id":                 guidText(55),
			"name":               "deploy-skill",
			"description":        s.description,
			"version_id":         66,
			"default_version_id": guidText(66),
			"instructions":       s.instructions,
			"version_details": map[string]any{
				"id":           guidText(66),
				"name":         "base",
				"status":       "draft",
				"instructions": s.instructions,
			},
		})
	case internalListSkillFiles:
		return jsonExecution(http.StatusOK, map[string]any{
			"skill_id":        "55",
			"version_id":      "66",
			"manifest_sha256": "",
			"files":           []any{},
		})
	case internalUpdateSkill:
		if s.failNext {
			s.failNext = false
			return jsonExecution(http.StatusServiceUnavailable, map[string]any{"error": "transient backend"})
		}
		// Enforce the real repository rule: flat version_id + description is forbidden.
		if _, hasFlatVer := args["version_id"]; hasFlatVer {
			if _, hasDesc := args["description"]; hasDesc {
				return jsonExecution(http.StatusBadRequest, map[string]any{"error": "description is not a version field"})
			}
		}
		s.lastUpdate = args
		if d, ok := args["description"].(string); ok {
			s.description = d
		}
		if ver, ok := args["version"].(map[string]any); ok {
			if instr, ok := ver["instructions"].(string); ok {
				s.instructions = instr
			}
		}
		return jsonExecution(http.StatusOK, map[string]any{"id": guidText(55), "description": s.description})
	default:
		return jsonExecution(http.StatusOK, map[string]any{"ok": true})
	}
}

type mutableProjectContextExecutor struct {
	mu      sync.Mutex
	content string
}

func (p *mutableProjectContextExecutor) Execute(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, op internalProjectContextOperation, args map[string]any) (internalApplicationExecution, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch op {
	case internalGetProjectContext:
		return jsonExecution(http.StatusOK, map[string]any{"content": p.content, "enabled": true})
	case internalUpdateProjectContext:
		if c, ok := args["content"].(string); ok {
			p.content = c
		}
		return jsonExecution(http.StatusOK, map[string]any{"content": p.content, "enabled": true})
	case internalDeleteProjectContext:
		p.content = ""
		return jsonExecution(http.StatusOK, map[string]any{"deleted": true})
	default:
		return jsonExecution(http.StatusOK, map[string]any{"ok": true})
	}
}

func TestBuilderTwoPhaseLeaseConfirmSkillUpdateAndProjectContextLock(t *testing.T) {
	store := NewMemoryBuilderChangesetStore()
	auditRec := &recordingBuilderAudit{}
	skills := &failingThenSucceedingSkillExecutor{
		failNext:     true,
		description:  "old skill desc",
		instructions: "old skill instr",
	}
	pc := &mutableProjectContextExecutor{content: "initial context"}
	apps := &stubBuilderAppExecutor{}

	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		// 41: full owner
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.application.update",
			"models.applications.version.update",
			"models.applications.skills.list",
			"models.applications.skills.details",
			"models.applications.skills.update",
			"models.project_context.view",
			"models.project_context.edit",
		},
		// 42: skill-only author (NO models.applications.* permissions!)
		"00000000-0000-0000-0000-000000000042": {
			"models.applications.skills.list",
			"models.applications.skills.details",
			"models.applications.skills.update",
		},
		// 43: version editor WITHOUT application.update
		"00000000-0000-0000-0000-000000000043": {
			"models.applications.applications.list",
			"models.applications.application.details",
			"models.applications.version.update",
		},
	}}

	h := NewHandler(nil, nil, nil, perms,
		WithBuilderChangesetStore(store),
		WithBuilderAuditRecorder(auditRec),
	)
	h.internalSkills = skills
	h.internalProjectContext = pc
	h.internalApplications = apps

	makeRouter := func(userID string, withOBO bool) chi.Router {
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if userID != "" {
					ctx := r.Context()
					u := auth.User{ID: userID, UserID: userID}
					if withOBO {
						u.CredentialKind = auth.CredentialKindRun
						ctx = ContextWithInternalOBOClaims(ctx, InternalOBOClaims{ActorUserID: objectids.UserIDFromTestNumber(41), ProjectID: objectids.ProjectIDFromTestNumber(7)})
					}
					r = r.WithContext(auth.ContextWithUser(ctx, u))
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Post("/app/{projectID}/mcp/*", h.Endpoint)
		r.Post("/api/v2/elitea_core/builder/changesets/{projectID}/{changesetID}/confirm", h.ConfirmChangeset)
		return r
	}

	// 1. Unknown schema field rejected at MCP boundary (jsonschema additionalProperties: false).
	schemaErrRes := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000042", false), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_find","arguments":{"entity_type":"skill","unexpected_extra":true}}}`))
	if schemaErrRes["isError"] != true {
		t.Fatalf("expected schema validation refusal for unknown field, got %+v", schemaErrRes)
	}

	// 2. Unsupported (entity_type, op) rejected upfront in builder_propose instead of failing in builder_apply.
	badOpRes := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000041", false), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"toolkit","op":"update","entity_id":"00000000-0000-0000-0000-000000000001","changes":{"name":"x"}}}}`))
	if badOpRes["isError"] != true {
		t.Fatalf("expected unsupported (toolkit, update) rejected upfront in propose, got %+v", badOpRes)
	}

	// 3. Skill-only author (42) succeeds on skill find/read/propose/apply, updating BOTH description and instructions;
	// pre-mutation 503 releases lease so retry succeeds cleanly (no permanent 409 bricking!).
	skillRouter := makeRouter("00000000-0000-0000-0000-000000000042", false)
	if res := resultOf(t, post(t, skillRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_find","arguments":{"entity_type":"skill"}}}`)); res["isError"] == true {
		t.Fatalf("skill-only author must be allowed builder_find(skill): %+v", res)
	}
	_, skillProp := decodeBuilderResultText(t, resultOf(t, post(t, skillRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000055","changes":{"description":"new skill desc","instructions":"new skill instr"}}}}`)))
	skillCSID, _ := skillProp["changeset_id"].(string)
	if skillCSID == "" {
		t.Fatalf("expected skill changeset_id, got %+v", skillProp)
	}

	firstTry := resultOf(t, post(t, skillRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+skillCSID+`"}}}`))
	if firstTry["isError"] != true {
		t.Fatalf("expected transient 503 failure on first apply, got %+v", firstTry)
	}
	// Lease was released cleanly so retry succeeds and sets Applied=true.
	secondTry := resultOf(t, post(t, skillRouter, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+skillCSID+`"}}}`))
	isErrRetry, _ := decodeBuilderResultText(t, secondTry)
	if isErrRetry || skills.description != "new skill desc" || skills.instructions != "new skill instr" {
		t.Fatalf("expected retryable skill update of both description & instructions to succeed, got isErr=%v desc=%q instr=%q res=%+v",
			isErrRetry, skills.description, skills.instructions, secondTry)
	}

	// 4. Changing agent name/description requires models.applications.application.update.
	appRenameDenied := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000043", false), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"agent","op":"update","entity_id":"00000000-0000-0000-0000-000000000101","changes":{"name":"Renamed"}}}}`))
	if appRenameDenied["isError"] != true {
		t.Fatalf("expected rename without application.update permission to be refused, got %+v", appRenameDenied)
	}

	// 5. project_context optimistic lock inside builder_apply catches concurrent external changes.
	_, pcProp := decodeBuilderResultText(t, resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000041", false), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"project_context","op":"update","changes":{"content":"my new context"}}}}`)))
	pcCSID := pcProp["changeset_id"].(string)
	pc.mu.Lock()
	pc.content = "externally modified context"
	pc.mu.Unlock()
	isErrPC, pcApply := decodeBuilderResultText(t, resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000041", false), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+pcCSID+`"}}}`)))
	if !isErrPC || pcApply["status"] != "conflict" {
		t.Fatalf("expected 409 conflict on modified project_context before apply, got %+v", pcApply)
	}

	// 6. ConfirmChangeset REST route isolation & authorization matrix.
	_, delProp := decodeBuilderResultText(t, resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000041", false), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_propose","arguments":{"entity_type":"project_context","op":"delete"}}}`)))
	delID := delProp["changeset_id"].(string)

	confirmPath := "/api/v2/elitea_core/builder/changesets/00000000-0000-0000-0000-000000000007/" + delID + "/confirm"
	if rec := post(t, makeRouter("", false), confirmPath, `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated confirm must be 401, got %d", rec.Code)
	}
	if rec := post(t, makeRouter("00000000-0000-0000-0000-000000000041", true), confirmPath, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("OBO/run token must not confirm destructive changeset (want 403), got %d", rec.Code)
	}
	if rec := post(t, makeRouter("00000000-0000-0000-0000-000000000042", false), confirmPath, `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign user confirm must return uniform 404, got %d", rec.Code)
	}
	if rec := post(t, makeRouter("00000000-0000-0000-0000-000000000041", false), confirmPath, `{}`); rec.Code != http.StatusOK {
		t.Fatalf("owning user confirm expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	delApply := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000041", false), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_apply","arguments":{"changeset_id":"`+delID+`"}}}`))
	if delApply["isError"] == true {
		t.Fatalf("confirmed destructive delete apply failed: %+v", delApply)
	}
}
