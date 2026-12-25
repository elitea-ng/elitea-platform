package main

// Issue #4088 over a REAL Postgres database and a REAL project vault: the
// start-up move puts the typed header values of every MCP toolkit row into
// the project vault and leaves references, two replicas at once move each
// value once, a second pass changes nothing, empty and missing headers and
// references are left alone, and the logs hold counts only. Skips with no
// ELITEA_TEST_DATABASE_URL, like every _postgres_integration_test.go here.

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

func TestStartupMoveSealsMCPHeaderValuesOnce(t *testing.T) {
	pool := newSealTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// 1: a Remote MCP with a typed token and a typed plain header, beside a
	// user-named reference and an empty value. 2: a pre-built server. 3: the
	// legacy mcp_config. 4: null headers. 5: no headers. 6: empty headers.
	// 7: another toolkit type, which this pass never reads.
	insertMCPSecretTestToolkit(t, ctx, pool, 1, "mcp", map[string]any{"url": "https://mcp.example.test/mcp", "headers": map[string]any{
		"Authorization": plaintextMCPTestHeader, "X-Test": "plain", "X-Ref": "Bearer {{secret.user_named}}", "X-Empty": "",
	}})
	insertMCPSecretTestToolkit(t, ctx, pool, 2, "mcp_release_intelligence", map[string]any{"headers": map[string]any{"X-Api-Key": plaintextMCPTestHeader}})
	insertMCPSecretTestToolkit(t, ctx, pool, 3, "mcp_config", map[string]any{"server_name": "release_intelligence", "headers": map[string]any{"Authorization": plaintextMCPTestHeader}})
	insertMCPSecretTestToolkit(t, ctx, pool, 4, "mcp", map[string]any{"url": "https://mcp.example.test/mcp", "headers": nil})
	insertMCPSecretTestToolkit(t, ctx, pool, 5, "mcp", map[string]any{"url": "https://mcp.example.test/mcp"})
	insertMCPSecretTestToolkit(t, ctx, pool, 6, "mcp", map[string]any{"url": "https://mcp.example.test/mcp", "headers": map[string]any{}})
	insertMCPSecretTestToolkit(t, ctx, pool, 7, "openapi", map[string]any{"headers": map[string]any{"Authorization": plaintextMCPTestHeader}})

	env := func(name string) (string, bool) {
		if name == v2secrets.AllowUnwrappedEnvVar {
			return "true", true
		}
		return "", false
	}
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	rowIDs := []int{1, 2, 3, 4, 5, 6, 7}
	original := map[int]string{}
	for _, id := range rowIDs {
		encoded, _ := json.Marshal(readMCPSecretTestToolkit(t, pool, id))
		original[id] = string(encoded)
	}

	var replicas sync.WaitGroup
	for range 2 {
		replicas.Add(1)
		go func() {
			defer replicas.Done()
			sealMCPCredentialsOnStart(ctx, pool, env, logger)
		}()
	}
	replicas.Wait()

	moved := map[int][]string{1: {"Authorization", "X-Test"}, 2: {"X-Api-Key"}, 3: {"Authorization"}}
	references := map[string]bool{}
	vault := v2secrets.NewHandler(pool)
	for id, names := range moved {
		headers, _ := readMCPSecretTestToolkit(t, pool, id)["headers"].(map[string]any)
		for _, name := range names {
			reference, _ := headers[name].(string)
			if !sealTestReference.MatchString(reference) {
				t.Fatalf("row %d header %s = %q, want a {{secret.NAME}} reference", id, name, reference)
			}
			references[reference] = true
			want := plaintextMCPTestHeader
			if name == "X-Test" {
				want = "plain"
			}
			if got, err := vault.ResolveSecretValue(ctx, sealProject1.String(), reference); err != nil || got != want {
				t.Fatalf("row %d header %s: the vault does not give back the original value (%v)", id, name, err)
			}
		}
	}
	if len(references) != 4 {
		t.Fatalf("the moved headers share references: %d distinct, want 4", len(references))
	}
	first, _ := readMCPSecretTestToolkit(t, pool, 1)["headers"].(map[string]any)
	if first["X-Ref"] != "Bearer {{secret.user_named}}" || first["X-Empty"] != "" {
		t.Fatalf("a reference or an empty header changed: %v", first)
	}
	for _, id := range []int{4, 5, 6, 7} {
		encoded, _ := json.Marshal(readMCPSecretTestToolkit(t, pool, id))
		if string(encoded) != original[id] {
			t.Fatalf("row %d changed: %s", id, encoded)
		}
	}

	// A second pass is a no-op: same rows, same vault bytes.
	before := map[int]string{}
	for _, id := range rowIDs {
		encoded, _ := json.Marshal(readMCPSecretTestToolkit(t, pool, id))
		before[id] = string(encoded)
	}
	vaultBefore := vaultDigest(t, pool)
	sealMCPCredentialsOnStart(ctx, pool, env, logger)
	for _, id := range rowIDs {
		encoded, _ := json.Marshal(readMCPSecretTestToolkit(t, pool, id))
		if string(encoded) != before[id] {
			t.Fatalf("row %d changed on the second pass", id)
		}
	}
	if vaultDigest(t, pool) != vaultBefore {
		t.Fatal("the second pass wrote to the vault")
	}
	text := logText(&logs)
	if strings.Contains(text, "test-header-token-value") || strings.Contains(text, "X-Test") {
		t.Fatalf("a log line holds a header value or name:\n%s", text)
	}
	if !strings.Contains(text, "sealed_fields=4 left_fields=0") {
		t.Fatalf("the move's counts are not the four header values:\n%s", text)
	}
}
