package mcp

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

func TestGetPipelineDocsAndBuilderRefRegistration(t *testing.T) {
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {"models.applications.applications.list"},
		"00000000-0000-0000-0000-000000000042": {"models.applications.applications.list"},
	}}
	h := NewHandler(nil, nil, nil, perms)

	makeRouter := func(userID string, oboOps []string) chi.Router {
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if userID != "" {
					ctx := auth.ContextWithUser(r.Context(), auth.User{ID: userID, UserID: userID})
					if len(oboOps) > 0 {
						ctx = ContextWithInternalOBOClaims(ctx, InternalOBOClaims{
							Version:           1,
							Ctx:               "ctx-docs-1",
							ActorUserID:       objectids.UserIDFromTestNumber(41),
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

	r := makeRouter("00000000-0000-0000-0000-000000000041", []string{OBOOpRead})

	// 1. overview covers all 16 admitted types, marks printer deprecated, lists refused types, and stays concise.
	ovRes := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_pipeline_docs","arguments":{"topic":"overview"}}}`))
	isErr, ovMap := decodeBuilderResultText(t, ovRes)
	if isErr {
		t.Fatalf("get_pipeline_docs overview failed: %+v", ovMap)
	}
	ovBody, _ := ovMap["body"].(string)
	if len(ovBody) > 2400 {
		t.Fatalf("overview doc bloated (%d bytes)", len(ovBody))
	}
	for _, nt := range pipelinelimits.AdmittedNodeTypes() {
		if !strings.Contains(ovBody, nt) {
			t.Fatalf("overview missing admitted node type %q", nt)
		}
	}
	if !strings.Contains(ovBody, "printer (deprecated)") {
		t.Fatalf("overview must mark printer deprecated: %s", ovBody)
	}
	for _, ref := range pipelinelimits.RefusedNodeTypes() {
		if !strings.Contains(ovBody, ref) {
			t.Fatalf("overview missing refused legacy type %q", ref)
		}
	}

	// 2. state_and_mappings covers state types, reducers, and input_mapping forms.
	smRes := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_pipeline_docs","arguments":{"topic":"state_and_mappings"}}}`))
	isErr, smMap := decodeBuilderResultText(t, smRes)
	if isErr {
		t.Fatalf("state_and_mappings failed: %+v", smMap)
	}
	smBody, _ := smMap["body"].(string)
	for _, kw := range []string{"append", "sum_int", "merge", "input_mapping", "fstring", "node_errors"} {
		if !strings.Contains(smBody, kw) {
			t.Fatalf("state_and_mappings missing %q", kw)
		}
	}

	// 3. Every admitted node:<type> doc is served concisely via both get_pipeline_docs and builder_ref (RegisterBuilderRefDoc).
	settingsFamilies := pipelinelimits.SettingsFamilies()
	for _, nt := range pipelinelimits.AdmittedNodeTypes() {
		res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_pipeline_docs","arguments":{"topic":"node:`+nt+`"}}}`))
		isErr, docMap := decodeBuilderResultText(t, res)
		if isErr {
			t.Fatalf("node:%s failed: %+v", nt, docMap)
		}
		body, _ := docMap["body"].(string)
		if len(body) == 0 || len(body) > 2000 {
			t.Fatalf("node:%s doc size out of concise bounds: %d", nt, len(body))
		}
		if !strings.Contains(body, "type: "+nt) {
			t.Fatalf("node:%s YAML example missing type: %s", nt, body)
		}
		for _, settingKey := range settingsFamilies[nt] {
			if !strings.Contains(body, settingKey) {
				t.Fatalf("node:%s missing settings key %q from pipeline-node-settings-v1.json", nt, settingKey)
			}
		}

		// Verify RegisterBuilderRefDoc wiring for builder_ref("pipeline:node:<type>").
		refRes := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"builder_ref","arguments":{"topic":"pipeline:node:`+nt+`"}}}`))
		isErrRef, refMap := decodeBuilderResultText(t, refRes)
		if isErrRef || refMap["body"] != body {
			t.Fatalf("builder_ref pipeline:node:%s mismatch: isErr=%v ref=%+v", nt, isErrRef, refMap)
		}
	}

	// 4. Refused legacy node types return 404 with available_topics.
	for _, refused := range pipelinelimits.RefusedNodeTypes() {
		res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_pipeline_docs","arguments":{"topic":"node:`+refused+`"}}}`))
		if res["isError"] != true {
			t.Fatalf("expected refused node type %q to fail doc lookup", refused)
		}
	}

	// 5. example:etl is served cleanly and itself passes ValidatePipelineYAML!
	etlRes := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_pipeline_docs","arguments":{"topic":"example:etl"}}}`))
	isErrETL, etlMap := decodeBuilderResultText(t, etlRes)
	if isErrETL {
		t.Fatalf("example:etl failed: %+v", etlMap)
	}
	etlBody, _ := etlMap["body"].(string)
	valReport := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, "etl-sample", "chat", etlBody)
	if !valReport.OK {
		t.Fatalf("example:etl must pass ValidatePipelineYAML, got errors: %+v", valReport.Errors)
	}
	if strings.Contains(etlBody, "prompt:") || !strings.Contains(etlBody, "task:") {
		t.Fatalf("example:etl llm node must use task: rather than prompt:, got:\n%s", etlBody)
	}

	// Ensure node:llm uses task: (not prompt:) and node:printer uses printer: (not text:).
	llmDoc, okLLM := lookupPipelineDoc("node:llm")
	if !okLLM || strings.Contains(llmDoc.Body, "prompt:") || !strings.Contains(llmDoc.Body, "task:") {
		t.Fatalf("node:llm doc must show task: rather than prompt:, got:\n%s", llmDoc.Body)
	}
	printerDoc, okPrinter := lookupPipelineDoc("node:printer")
	if !okPrinter || strings.Contains(printerDoc.Body, "text:") || !strings.Contains(printerDoc.Body, "printer:") {
		t.Fatalf("node:printer doc must show printer: rather than text:, got:\n%s", printerDoc.Body)
	}
	codeDoc, okCode := lookupPipelineDoc("node:code")
	if !okCode || !strings.Contains(codeDoc.Body, "elitea_state") || strings.Contains(codeDoc.Body, "return {") || !strings.Contains(codeDoc.Body, "structured_output: true") {
		t.Fatalf("node:code doc must use elitea_state, structured_output: true, and no top-level return, got:\n%s", codeDoc.Body)
	}
	if !strings.Contains(etlBody, "elitea_state") || strings.Contains(etlBody, "return {") || !strings.Contains(etlBody, "structured_output: true") {
		t.Fatalf("example:etl code node must use elitea_state, structured_output: true, and no top-level return, got:\n%s", etlBody)
	}

	// 6. Zero pipeline schema injected on non-pipeline turns (builder_find playbook & overview).
	if overview, _, ok := lookupBuilderRef("overview"); !ok || strings.Contains(overview.Body, "input_mapping") || strings.Contains(overview.Body, "split_out") {
		t.Fatalf("non-pipeline overview playbook leaked pipeline schema")
	}

	// 7. Authz: unauthenticated & foreign project actor refused.
	unauth := resultOf(t, post(t, makeRouter("", nil), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_pipeline_docs","arguments":{"topic":"overview"}}}`))
	if unauth["isError"] != true {
		t.Fatalf("expected unauthenticated get_pipeline_docs refused")
	}
	foreign := resultOf(t, post(t, makeRouter("00000000-0000-0000-0000-000000000077", nil), "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_pipeline_docs","arguments":{"topic":"overview"}}}`))
	if foreign["isError"] != true {
		t.Fatalf("expected foreign-project get_pipeline_docs refused")
	}
}
