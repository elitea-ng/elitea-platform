package llmproxy

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
)

func TestGatewayHandler_LogsNarrativeDispatchWithSupportRefAndNoSecrets(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}), nil))

	router := &fakeRouter{
		chatResp: &schemas.BifrostChatResponse{
			ID:    "chatcmpl-1",
			Model: "gpt-4o",
		},
	}
	h := newTestHandler(router, logger, nil)
	srv := newTestRouter(h)
	logBuf.Reset()

	const secretPrompt = "TOP_SECRET_GATEWAY_PROMPT"
	const secretBearer = "Bearer sk-gateway-secret-token"
	req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
		strings.NewReader(`{"model":"openai/gpt-4o","messages":[{"role":"user","content":"`+secretPrompt+`"}],"stream":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", secretBearer)
	req.Header.Set("X-Elitea-Project-Id", "00000000-0000-0000-0000-000000000042")
	req = req.WithContext(faults.WithSupportRef(req.Context(), "exec-gw-narrative-01"))

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	raw := logBuf.String()
	for _, forbidden := range []string{secretPrompt, secretBearer, "sk-gateway-secret-token"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("gateway log leaked secret %q: %s", forbidden, raw)
		}
	}

	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &line); err != nil {
		t.Fatalf("unmarshal log %q: %v", raw, err)
	}
	if line["msg"] != "Forwarding chat model completion request to provider" {
		t.Fatalf("msg = %v", line["msg"])
	}
	if line["support_ref"] != "exec-gw-narrative-01" {
		t.Fatalf("support_ref = %v, want exec-gw-narrative-01", line["support_ref"])
	}
	if line["provider"] != "openai" || line["model"] != "gpt-4o" || line["stream"] != false {
		t.Fatalf("unexpected dispatch fields: %v", line)
	}
}
