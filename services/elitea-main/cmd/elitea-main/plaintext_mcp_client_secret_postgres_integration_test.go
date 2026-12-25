package main

// Issue #4043 over a REAL Postgres database and a REAL project vault: the
// start-up move puts the plain-text client secret of every MCP toolkit row
// into the project vault and leaves a reference, a second pass changes
// nothing, and rows of other toolkit types are not read. Skips with no
// ELITEA_TEST_DATABASE_URL, like every _postgres_integration_test.go here.

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5/pgxpool"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

func insertMCPSecretTestToolkit(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int, toolkitType string, settings map[string]any) {
	t.Helper()
	encoded, _ := json.Marshal(settings)
	if _, err := pool.Exec(ctx, `INSERT INTO `+sealSchema1+`.elitea_tools (id, name, type, description, owner_id, author_id, meta, settings, created_at)
		VALUES ($1, $2, $3, '', $5, '00000000-0000-0000-0000-000000000001', '{}'::jsonb, $4::jsonb, now() AT TIME ZONE 'UTC')`,
		objectids.ToolkitIDFromTestNumber(uint64(id)), toolkitType, toolkitType, string(encoded), sealProject1); err != nil {
		t.Fatal(err)
	}
}

func readMCPSecretTestToolkit(t *testing.T, pool *pgxpool.Pool, id int) map[string]any {
	t.Helper()
	var raw string
	if err := pool.QueryRow(context.Background(), `SELECT settings::text FROM `+sealSchema1+`.elitea_tools WHERE id = $1`, objectids.ToolkitIDFromTestNumber(uint64(id))).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestStartupMoveSealsMCPClientSecretsOnce(t *testing.T) {
	pool := newSealTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const existing = "{{secret.00000000000000000000000000000001}}"
	// 1: a Remote MCP with its client secret in plain text. 2: already a
	// reference. 3: a pre-built server. 4: the legacy mcp_config. 5: no
	// client secret. 6: another toolkit type, which this pass never reads.
	insertMCPSecretTestToolkit(t, ctx, pool, 1, "mcp", map[string]any{
		"url": "https://mcp.example.test/mcp", "client_id": "app", "client_secret": plaintextMCPTestSecret})
	insertMCPSecretTestToolkit(t, ctx, pool, 2, "mcp", map[string]any{"url": "https://mcp.example.test/mcp", "client_secret": existing})
	insertMCPSecretTestToolkit(t, ctx, pool, 3, "mcp_release_intelligence", map[string]any{"client_secret": plaintextMCPTestSecret})
	insertMCPSecretTestToolkit(t, ctx, pool, 4, "mcp_config", map[string]any{"server_name": "release_intelligence", "client_secret": plaintextMCPTestSecret})
	insertMCPSecretTestToolkit(t, ctx, pool, 5, "mcp", map[string]any{"url": "https://mcp.example.test/mcp"})
	insertMCPSecretTestToolkit(t, ctx, pool, 6, "kubernetes", map[string]any{"url": "https://k8s.example.test", "token": plaintextMCPTestSecret})
	// 8, 9: an empty and a null client secret, which are left alone.
	insertMCPSecretTestToolkit(t, ctx, pool, 8, "mcp", map[string]any{"url": "https://mcp.example.test/mcp", "client_secret": ""})
	insertMCPSecretTestToolkit(t, ctx, pool, 9, "mcp", map[string]any{"url": "https://mcp.example.test/mcp", "client_secret": nil})

	env := func(name string) (string, bool) {
		if name == v2secrets.AllowUnwrappedEnvVar {
			return "true", true
		}
		return "", false
	}
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	vaultEmpty := vaultDigest(t, pool)

	// Two replicas starting at once: one takes the lock and moves the rows,
	// the other skips; each secret lands in the vault once.
	var replicas sync.WaitGroup
	for range 2 {
		replicas.Add(1)
		go func() {
			defer replicas.Done()
			sealMCPCredentialsOnStart(ctx, pool, env, logger)
		}()
	}
	replicas.Wait()
	if vaultDigest(t, pool) == vaultEmpty {
		t.Fatal("nothing reached the vault")
	}
	references := map[any]bool{}
	for _, id := range []int{1, 3, 4} {
		references[readMCPSecretTestToolkit(t, pool, id)["client_secret"]] = true
	}
	if len(references) != 3 {
		t.Fatalf("the moved rows share references: %v", references)
	}

	for _, id := range []int{1, 3, 4} {
		settings := readMCPSecretTestToolkit(t, pool, id)
		reference, _ := settings["client_secret"].(string)
		if !sealTestReference.MatchString(reference) {
			t.Fatalf("row %d client_secret = %q, want a {{secret.NAME}} reference", id, reference)
		}
		// Still works: the vault gives back the value the row held.
		if got, err := v2secrets.NewHandler(pool).ResolveSecretValue(ctx, sealProject1.String(), reference); err != nil || got != plaintextMCPTestSecret {
			t.Fatalf("row %d: the vault does not give back the original value (%v)", id, err)
		}
	}
	if first := readMCPSecretTestToolkit(t, pool, 1); first["client_id"] != "app" || first["url"] != "https://mcp.example.test/mcp" {
		t.Fatalf("other settings changed: %v", first)
	}
	if got := readMCPSecretTestToolkit(t, pool, 2); got["client_secret"] != existing {
		t.Fatalf("a reference was rewritten: %v", got["client_secret"])
	}
	if got := readMCPSecretTestToolkit(t, pool, 5); len(got) != 1 {
		t.Fatalf("a row with no client secret changed: %v", got)
	}
	if got := readMCPSecretTestToolkit(t, pool, 6); got["token"] != plaintextMCPTestSecret {
		t.Fatal("a toolkit of another type was sealed by the MCP move")
	}
	if got := readMCPSecretTestToolkit(t, pool, 8); got["client_secret"] != "" {
		t.Fatalf("an empty client secret changed: %v", got["client_secret"])
	}
	if got, present := readMCPSecretTestToolkit(t, pool, 9)["client_secret"]; !present || got != nil {
		t.Fatalf("a null client secret changed: %v", got)
	}

	// A second pass is a no-op: same rows, same vault bytes.
	before := map[int]string{}
	rowIDs := []int{1, 2, 3, 4, 5, 6, 8, 9}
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

	// The switch off moves nothing.
	insertMCPSecretTestToolkit(t, ctx, pool, 7, "mcp", map[string]any{"client_secret": plaintextMCPTestSecret})
	off := func(name string) (string, bool) {
		if name == sealPlaintextOnStartEnv {
			return "false", true
		}
		return env(name)
	}
	sealMCPCredentialsOnStart(ctx, pool, off, logger)
	if got := readMCPSecretTestToolkit(t, pool, 7); got["client_secret"] != plaintextMCPTestSecret {
		t.Fatal("the move ran with ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START=false")
	}
	// Switched off, it says how many wait and that their runs are refused.
	if !strings.Contains(logText(&logs), "unmoved_fields=1") || !strings.Contains(logText(&logs), "secret_not_sealed") {
		t.Fatalf("no warning for the unmoved secret:\n%s", logText(&logs))
	}
	// Counts only: the logs never hold the value. The kubernetes token and
	// the MCP row's other fields were never this pass's to count.
	if strings.Contains(logText(&logs), plaintextMCPTestSecret) {
		t.Fatal("a log line holds the secret value")
	}
	if !strings.Contains(logText(&logs), "sealed_fields=3 left_fields=0") {
		t.Fatalf("the move's counts are not the client secrets alone:\n%s", logText(&logs))
	}
}

// logText reads a syncBuffer (readiness_checks_test.go) as text.
func logText(b *syncBuffer) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
