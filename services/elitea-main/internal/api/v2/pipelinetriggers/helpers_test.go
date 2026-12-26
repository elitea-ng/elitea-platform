package pipelinetriggers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

func signedGitHubHeaders(secret, body, event string) map[string]string {
	return map[string]string{
		pipelinetriggers.GitHubSignatureHeader: githubSignature(secret, body),
		pipelinetriggers.GitHubEventHeader:     event,
	}
}

// conversationMeta reads one run conversation's meta.
func (h *harness) conversationMeta(t *testing.T, conversationUUID string) map[string]any {
	t.Helper()
	var raw string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT meta::text FROM %s.chat_conversations WHERE id = $1::uuid`, homeSchema),
		conversationUUID).Scan(&raw); err != nil {
		t.Fatalf("read the run conversation meta: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}
