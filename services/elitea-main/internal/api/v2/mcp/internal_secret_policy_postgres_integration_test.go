package mcp

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	secretsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

func TestInternalSecretPolicyUsesSharedVaultHandler(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	ctx := context.Background()
	handler := secretsapi.NewHandler(pool, secretsapi.WithPlatformDefaultSecretPolicy(pool))
	executor := newHandlerInternalSecretExecutor(handler)
	created, err := invokeInternalHandler(ctx, http.MethodPost, nil,
		map[string]any{"name": "protected", "value": "private-marker"}, map[string]string{"projectID": homeProjectText}, handler.Create)
	if err != nil || created.status != http.StatusCreated {
		t.Fatalf("seed status=%d error=%v", created.status, err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO centry.platform_config(section,key,value, updated_at) VALUES ('default_secrets','default_secret_keys','["protected"]', now() AT TIME ZONE 'UTC'),('default_secrets','ignore_default_secret_api','true', now() AT TIME ZONE 'UTC')`)
	if err != nil {
		t.Fatal(err)
	}
	before := readProjectVault(ctx, t, pool)
	listed, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalListSecrets, nil)
	if err != nil || listed.status != http.StatusOK || string(listed.body) != "[]" {
		t.Fatalf("list status=%d error=%v body=%s", listed.status, err, listed.body)
	}
	// The policy is enforced where the value is entered (the form's vault
	// handler); the MCP tool stores nothing, with or without a value.
	changed, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalUpdateSecret, map[string]any{"secret": "protected", "value": "replacement"})
	if err != nil || changed.status != http.StatusForbidden {
		t.Fatalf("update status=%d error=%v", changed.status, err)
	}
	if !bytes.Equal(before, readProjectVault(ctx, t, pool)) {
		t.Fatal("MCP refusal changed encrypted vault bytes")
	}
}
