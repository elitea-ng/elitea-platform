package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5/pgxpool"

	secretsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

// The vault is written only by the Secrets settings form (#3798): the MCP
// create and update tools answer with the form's link and leave the
// encrypted vault exactly as it was, even when an old caller sends a value.
func TestInternalSecretToolsLeaveEncryptedVaultToTheForm(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	handler := secretsapi.NewHandler(pool)
	executor := newHandlerInternalSecretExecutor(handler)
	ctx := context.Background()
	const (
		name      = "MCP_TEST_TOKEN"
		formValue = "internal-mcp-private-marker-form"
		toolValue = "internal-mcp-private-marker-tool"
	)

	list, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalListSecrets, nil)
	if err != nil || list.status != http.StatusOK || string(list.body) != "[]" {
		t.Fatalf("initial list: status=%d error=%v body=%s", list.status, err, list.body)
	}

	created, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalCreateSecret, map[string]any{"name": name})
	if err != nil || created.status != http.StatusOK {
		t.Fatalf("create: status=%d error=%v body=%s", created.status, err, created.body)
	}
	if after, _ := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalListSecrets, nil); string(after.body) != "[]" {
		t.Fatalf("create_secret stored a secret: %s", after.body)
	}

	// The person saves the value in the form (the same vault handler).
	seeded, err := invokeInternalHandler(ctx, http.MethodPost, nil,
		map[string]any{"name": name, "value": formValue}, map[string]string{"projectID": homeProjectText}, handler.Create)
	if err != nil || seeded.status != http.StatusCreated {
		t.Fatalf("form create: status=%d error=%v body=%s", seeded.status, err, seeded.body)
	}
	listed, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalListSecrets, nil)
	var items []map[string]any
	if err != nil || json.Unmarshal(listed.body, &items) != nil || len(items) != 1 || items[0]["name"] != name ||
		bytes.Contains(listed.body, []byte(formValue)) {
		t.Fatalf("list after form create: error=%v body=%s", err, listed.body)
	}

	before := readProjectVault(ctx, t, pool)
	for _, call := range []struct {
		operation internalSecretOperation
		arguments map[string]any
		status    int
	}{
		{internalUpdateSecret, map[string]any{"secret": name}, http.StatusOK},
		{internalUpdateSecret, map[string]any{"secret": name, "value": toolValue}, http.StatusForbidden},
		{internalCreateSecret, map[string]any{"name": "OTHER", "value": toolValue}, http.StatusForbidden},
	} {
		result, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), call.operation, call.arguments)
		if err != nil || result.status != call.status || bytes.Contains(result.body, []byte(toolValue)) {
			t.Fatalf("%s: status=%d error=%v body=%s", call.operation, result.status, err, result.body)
		}
	}
	if !bytes.Equal(before, readProjectVault(ctx, t, pool)) {
		t.Fatal("an MCP secret tool changed the encrypted vault")
	}

	plain, err := invokeInternalHandler(ctx, http.MethodGet, nil, nil,
		map[string]string{"projectID": homeProjectText, "name": name}, handler.Get)
	if err != nil || plain.status != http.StatusOK || !bytes.Contains(plain.body, []byte(formValue)) {
		t.Fatalf("direct vault verification: status=%d error=%v body=%s", plain.status, err, plain.body)
	}
	if bytes.Contains(before, []byte(formValue)) {
		t.Fatal("encrypted vault contains plaintext")
	}
}

func readProjectVault(ctx context.Context, t *testing.T, pool *pgxpool.Pool) []byte {
	t.Helper()
	var encrypted []byte
	if err := pool.QueryRow(ctx, `SELECT data FROM centry.secrets_data WHERE id = $1`, "project-"+homeProjectText).Scan(&encrypted); err != nil {
		t.Fatalf("read encrypted vault: %v", err)
	}
	return encrypted
}
