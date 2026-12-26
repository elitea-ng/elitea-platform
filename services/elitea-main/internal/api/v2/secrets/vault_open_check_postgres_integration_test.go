package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
)

// A throwaway key on a throwaway vault: the check passes with the key that wrote
// the vaults, fails with another key, and the failure names counts and classes,
// never a vault id.
func TestCheckVaultsOpenBothWays(t *testing.T) {
	ctx := context.Background()
	pool := newSecretsPool(t)
	writer := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	other := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))

	t.Setenv(MasterKeyEnvVar, writer)
	handler := NewHandler(pool)
	for _, id := range []string{"4711", "4712"} {
		if err := handler.writeVaultCtx(ctx, id, vaultData{Secrets: map[string]string{"k": "v"}, HiddenSecrets: map[string]string{}}); err != nil {
			t.Fatal(err)
		}
	}
	report, err := handler.CheckVaultsOpen(ctx)
	if err != nil || !report.OK() || report.Vaults < 2 {
		t.Fatalf("with the key that wrote them: %+v, %v", report, err)
	}

	t.Setenv(MasterKeyEnvVar, other)
	report, err = NewHandler(pool).CheckVaultsOpen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.OK() || report.Failed < 2 {
		t.Fatalf("with another key the vaults must not open: %+v", report)
	}
	if text := report.String(); strings.Contains(text, "4711") || strings.Contains(text, "project-") || !strings.Contains(text, "do not open") {
		t.Fatalf("the refusal names counts and classes only: %q", text)
	}

	// A key row without its data row is old and only reported.
	if _, err := pool.Exec(ctx, `DELETE FROM centry.secrets_data WHERE id = $1`, dbKey("4712")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(MasterKeyEnvVar, writer)
	report, err = NewHandler(pool).CheckVaultsOpen(ctx)
	if err != nil || !report.OK() || report.HalfWritten != 1 || !strings.Contains(report.String(), "not refused") {
		t.Fatalf("one half-written vault is reported and not refused: %+v, %v", report, err)
	}
}
