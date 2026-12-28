package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/go-chi/chi/v5"
)

type stubChatTraceReader struct {
	rows []map[string]any
	err  error
}

func (s stubChatTraceReader) ReadTraceSteps(_ context.Context, projectID objectids.ProjectID, query chatTraceStepQuery) ([]map[string]any, error) {
	if s.err != nil {
		return nil, s.err
	}
	if len(s.rows) == 0 {
		return []map[string]any{}, nil
	}
	return s.rows, nil
}

type recordingChatTraceReader struct {
	rows  []map[string]any
	err   error
	calls int
	query chatTraceStepQuery
}

func (r *recordingChatTraceReader) ReadTraceSteps(_ context.Context, _ objectids.ProjectID, query chatTraceStepQuery) ([]map[string]any, error) {
	r.calls++
	r.query = query
	if r.err != nil {
		return nil, r.err
	}
	limit := query.Limit
	if limit <= 0 || limit > len(r.rows) {
		limit = len(r.rows)
	}
	return r.rows[:limit], nil
}

type traceVisibilityProbe struct {
	chatHandlerProbe
	statusByConv map[string]int
}

func (p *traceVisibilityProbe) Get(w http.ResponseWriter, r *http.Request) {
	p.calls++
	convID := chi.URLParam(r, "conversationID")
	status := http.StatusOK
	if s, ok := p.statusByConv[convID]; ok {
		status = s
	}
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
		return
	}
	p.serve(w, r)
}

func TestGetChatTraceStepsRedactsSecretsAndEnforcesBounds(t *testing.T) {
	manyRows := make([]map[string]any, 60)
	for i := range manyRows {
		manyRows[i] = map[string]any{
			"id":               int64(i + 1),
			"message_group_id": int64(10),
			"kind":             "tool_call",
			"tool_name":        "http_request",
			"attrs": map[string]any{
				"api_key":    "sk-live-secret-123",
				"max_tokens": 512,
				"ref":        "{{secret.MY_KEY}}",
				"cmd":        `curl -H "Authorization: Bearer inline-jwt-1" "https://svc:pw99@host.example?k=gho_inline007"`,
			},
			"tool_inputs": map[string]any{
				"raw": "elmrt_run987 and -----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAK\n-----END RSA PRIVATE KEY-----",
				"headers": map[string]any{
					"Authorization": "Bearer secret-jwt-xyz",
				},
				"password": "hunter2",
			},
			"tool_output": "token leaked \"eio1.abc.def\" and sk-98765 plus xoxb-slack99",
		}
	}

	probe := &traceVisibilityProbe{statusByConv: map[string]int{guidText(12): http.StatusOK}}
	reader := &recordingChatTraceReader{rows: manyRows}
	executor := &handlerInternalChatExecutor{
		conversations: probe,
		folders:       probe,
		traces:        reader,
	}

	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041", AuthType: "token"})
	res, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalChatTraceSteps, map[string]any{
		"conversation_id": guidText(12),
		"include_details": true,
	})
	if err != nil {
		t.Fatalf("execute error: %v", err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", res.status, res.body)
	}
	if len(res.body) > maxChatTracePayloadBytes {
		t.Fatalf("response exceeded 32 KiB: %d bytes", len(res.body))
	}
	if reader.query.Limit != maxChatTraceSteps {
		t.Fatalf("expected default limit %d, got %d", maxChatTraceSteps, reader.query.Limit)
	}
	var decoded struct {
		Count     int              `json:"count"`
		Truncated bool             `json:"truncated"`
		Rows      []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(res.body, &decoded); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if decoded.Count == 0 || decoded.Count > maxChatTraceSteps {
		t.Fatalf("unexpected row count %d", decoded.Count)
	}
	bodyText := string(res.body)
	for _, secret := range []string{"sk-live-secret-123", "secret-jwt-xyz", "hunter2", "eio1.abc.def", "sk-98765", "inline-jwt-1", "pw99", "gho_inline007", "elmrt_run987", "MIIEowIBAAK", "xoxb-slack99"} {
		if strings.Contains(bodyText, secret) {
			t.Fatalf("unredacted secret %q in trace output: %s", secret, bodyText)
		}
	}
	if !strings.Contains(bodyText, "{{secret.MY_KEY}}") {
		t.Fatalf("vault reference {{secret.MY_KEY}} should be preserved: %s", bodyText)
	}
	if !strings.Contains(bodyText, "512") {
		t.Fatalf("non-secret max_tokens should be preserved: %s", bodyText)
	}

	// Oversized 32 KiB payload boundary test: 50 steps of ~1.5 KiB must stop <= 32 KiB.
	heavyRows := make([]map[string]any, 50)
	chunk := strings.Repeat("a", 1500)
	for i := range heavyRows {
		heavyRows[i] = map[string]any{
			"id":               int64(i + 1),
			"message_group_id": int64(20),
			"kind":             "tool_call",
			"tool_output":      chunk,
		}
	}
	reader.rows = heavyRows
	res, err = executor.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalChatTraceSteps, map[string]any{
		"conversation_id": guidText(12),
		"limit":           50,
		"include_details": true,
	})
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("heavy execute: %v %d", err, res.status)
	}
	if len(res.body) > maxChatTracePayloadBytes {
		t.Fatalf("heavy response exceeded 32 KiB: %d", len(res.body))
	}
	if err := json.Unmarshal(res.body, &decoded); err != nil {
		t.Fatalf("decode heavy: %v", err)
	}
	if !decoded.Truncated || decoded.Count >= 50 {
		t.Fatalf("expected truncated < 50 rows, got truncated=%v count=%d", decoded.Truncated, decoded.Count)
	}

	// UTF-8 multi-byte boundary + invalid kind + deep nesting fail-closed tests.
	badKindRes, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalChatTraceSteps, map[string]any{
		"conversation_id": guidText(12),
		"kind":            "unknown_kind",
	})
	if err != nil || badKindRes.status != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid trace kind, got status=%d err=%v", badKindRes.status, err)
	}

	utf8Long := strings.Repeat("🚀", (maxChatTraceFieldBytes/4)+20)
	step := sanitizeTraceStep(map[string]any{"tool_output": utf8Long})
	truncated, ok := step["tool_output"].(string)
	if !ok || !utf8.ValidString(truncated) {
		t.Fatalf("truncated tool_output must remain valid UTF-8, valid=%v", utf8.ValidString(truncated))
	}

	deep := any(map[string]any{"raw": "sk-deep-secret-999"})
	for range maxSecretScanDepth + 3 {
		deep = map[string]any{"nested": deep}
	}
	if _, flagged := ContainsCredentialMaterial(deep); !flagged {
		t.Fatal("ContainsCredentialMaterial must fail closed past maxSecretScanDepth")
	}
	redactedDeep := RedactSecretFields(deep)
	deepBytes, _ := json.Marshal(redactedDeep)
	if strings.Contains(string(deepBytes), "sk-deep-secret-999") {
		t.Fatalf("RedactSecretFields leaked value past maxSecretScanDepth: %s", deepBytes)
	}

	prose := "Basic authentication overview for bearer token flow; use Basic usage guide and Authorization: Bearer {{secret.OK}}"
	if got := RedactCredentialString(prose); got != prose {
		t.Fatalf("RedactCredentialString altered ordinary prose: got %q want %q", got, prose)
	}
	if _, flagged := ContainsCredentialMaterial(map[string]any{"instructions": prose}); flagged {
		t.Fatalf("ContainsCredentialMaterial flagged ordinary prose")
	}
	mixed := "Authorization: Bearer raw-tok and Basic dXNlcjpwYXNz and bearer eio1.a.b"
	redactedMixed := RedactCredentialString(mixed)
	if strings.Contains(redactedMixed, "raw-tok") || strings.Contains(redactedMixed, "dXNlcjpwYXNz") || strings.Contains(redactedMixed, "eio1.a.b") {
		t.Fatalf("RedactCredentialString failed to redact credential payloads: %q", redactedMixed)
	}
}

func TestGetChatTraceStepsAuthorizationMatrixAndUniform404(t *testing.T) {
	var traceTool Tool
	for _, tool := range internalChatTools() {
		if tool.internalChatOperation == internalChatTraceSteps {
			traceTool = tool
			break
		}
	}
	if traceTool.Name != "get_chat_trace_steps" {
		t.Fatalf("missing get_chat_trace_steps tool")
	}

	// 1. Missing, foreign-project, and private conversations all yield uniform 404 without calling trace reader.
	for _, tc := range []struct {
		name   string
		convID string
		status int
	}{
		{"missing", guidText(999), http.StatusNotFound},
		{"foreign_or_forbidden", guidText(888), http.StatusForbidden},
	} {
		t.Run("uniform_404_"+tc.name, func(t *testing.T) {
			probe := &traceVisibilityProbe{statusByConv: map[string]int{tc.convID: tc.status}}
			reader := &recordingChatTraceReader{}
			executor := &handlerInternalChatExecutor{conversations: probe, folders: probe, traces: reader}
			ctx := auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})
			res, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalChatTraceSteps, map[string]any{"conversation_id": tc.convID})
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if res.status != http.StatusNotFound || string(res.body) != `{"error":"conversation not found"}` {
				t.Fatalf("expected uniform 404, got %d %s", res.status, res.body)
			}
			if reader.calls != 0 {
				t.Fatalf("trace reader must not run when visibility fails")
			}
		})
	}

	// 2. HTTP endpoint authz matrix: owner/member allowed, viewer/foreign/unauth denied, limit > 50 rejected.
	cases := []struct {
		name       string
		userID     string
		perms      []string
		limit      int
		wantErr    bool
		wantReader int
	}{
		{"owner_allowed", "00000000-0000-0000-0000-000000000041", []string{"models.chat.conversation.details"}, 10, false, 1},
		{"member_with_perm", "00000000-0000-0000-0000-000000000042", []string{"models.chat.conversation.details"}, 50, false, 1},
		{"other_user_no_perm", "00000000-0000-0000-0000-000000000043", []string{"models.chat.conversations.list"}, 10, true, 0},
		{"unauthenticated", "", nil, 10, true, 0},
		{"limit_over_50_rejected", "00000000-0000-0000-0000-000000000041", []string{"models.chat.conversation.details"}, 51, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe := &traceVisibilityProbe{statusByConv: map[string]int{guidText(12): http.StatusOK}}
			reader := &recordingChatTraceReader{rows: []map[string]any{{"id": int64(1), "message_group_id": int64(1), "kind": "tool_call"}}}
			permissions := &recordingInternalPermissionResolver{resolution: auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(41), Permissions: tc.perms}}
			h := NewHandler(nil, nil, nil, permissions)
			h.source = staticSource(traceTool)
			h.internalChat = &handlerInternalChatExecutor{conversations: probe, folders: probe, traces: reader}

			router := chi.NewRouter()
			router.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.userID != "" {
						r = r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: tc.userID, UserID: tc.userID}))
					}
					next.ServeHTTP(w, r)
				})
			})
			router.Post("/app/{projectID}/mcp/*", h.Endpoint)

			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_chat_trace_steps","arguments":{"conversation_id":"`+guidText(12)+`","limit":%d}}}`, tc.limit)
			resp := post(t, router, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/chat", body)
			if resp.Code == http.StatusUnauthorized || resp.Code == http.StatusForbidden {
				if !tc.wantErr || reader.calls != 0 {
					t.Fatalf("unexpected HTTP denial %d for %s", resp.Code, tc.name)
				}
				return
			}
			result := resultOf(t, resp)
			gotErr := result["isError"] == true
			if gotErr != tc.wantErr {
				t.Fatalf("wantErr=%v got %+v", tc.wantErr, result)
			}
			if reader.calls != tc.wantReader {
				t.Fatalf("reader calls=%d want=%d", reader.calls, tc.wantReader)
			}
		})
	}
}
