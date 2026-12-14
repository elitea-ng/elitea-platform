package auditexport

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// azureProjectedTokenPath is where Azure Workload Identity's webhook projects
// the federated token (AZURE_FEDERATED_TOKEN_FILE) into a pod labelled
// azure.workload.identity/use: "true" (the chart's main.podLabels, #3623).
const azureProjectedTokenPath = "/var/run/secrets/azure/tokens/azure-identity-token"

// projectTokenVolume lays out dir the way the kubelet writes a projected
// volume: the file is a symlink through ..data to a timestamped directory,
// and a rotation swaps ..data atomically. It answers the token file's path.
func projectTokenVolume(t *testing.T, dir, generation, token string) string {
	t.Helper()
	data := filepath.Join(dir, "..2026_12_13_"+generation)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "azure-identity-token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(dir, "..data_tmp")
	if err := os.Symlink(filepath.Base(data), next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "azure-identity-token")
	if _, err := os.Lstat(file); os.IsNotExist(err) {
		if err := os.Symlink(filepath.Join("..data", "azure-identity-token"), file); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

// TestOAuth2ReadsTheAzureProjectedTokenAndNeverLogsIt pins #3623: an operator
// sink's clientAssertionFile may name the Azure Workload Identity projected
// token path, the sink reads the token through the projected volume's
// symlinks (and again after a rotation), and the token reaches neither the
// logs nor a dead letter, on success or on a refusal.
func TestOAuth2ReadsTheAzureProjectedTokenAndNeverLogsIt(t *testing.T) {
	options := map[string]any{
		OptionOAuth2TokenURL:      "https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/oauth2/v2.0/token",
		OptionOAuth2ClientID:      testOAuthClientID,
		OptionOAuth2Scope:         "https://monitor.azure.com//.default",
		OptionOAuth2ClientAuth:    OAuth2ClientAssertionFile,
		OptionOAuth2AssertionFile: azureProjectedTokenPath,
		// A Logs Ingestion API target needs both ids (logs_ingestion.go).
		OptionDataCollectionRuleID: "dcr-0123456789abcdef0123456789abcdef",
		OptionEntraTenantID:        "00000000-0000-0000-0000-000000000000",
	}
	def := SinkDefinition{Name: "sentinel", Type: SinkTypeWebhook,
		Target:   "https://acme-dce-1a2b.westeurope-1.ingest.monitor.azure.com/dataCollectionRules/dcr-0123456789abcdef0123456789abcdef/streams/Custom-EliteaAudit",
		AuthMode: AuthModeOAuth2, Options: options}
	if err := checkDefinitionFor(SinkOriginOperator, &def); err != nil {
		t.Fatalf("the Azure projected token path on an operator sink = %v", err)
	}
	parsed, err := oauth2Options(options)
	if err != nil || parsed.AssertionFile != azureProjectedTokenPath {
		t.Fatalf("the projected token path was not kept: %q, %v", parsed.AssertionFile, err)
	}

	dir := filepath.Join(t.TempDir(), "azure", "tokens")
	first := "eyJhbGciOiJSUzI1NiJ9.first-projected-azure-token.sig"
	second := "eyJhbGciOiJSUzI1NiJ9.second-projected-azure-token.sig"
	file := projectTokenVolume(t, dir, "1", first)

	h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientAssertionFile, AssertionFile: file}, OAuth2Credentials{})
	h.endpoint.SetExpiresIn(1)
	h.endpoint.TrustFederatedToken(first)
	h.endpoint.TrustFederatedToken(second)
	ctx := context.Background()
	if err := h.sink.Send(ctx, testEvents(1, 1)); err != nil {
		t.Fatalf("send with the projected token: %v", err)
	}
	projectTokenVolume(t, dir, "2", second)
	if err := h.sink.Send(ctx, testEvents(1, 2)); err != nil {
		t.Fatalf("send after the token rotated: %v", err)
	}
	a := h.endpoint.Assertions()
	if len(a) != 2 || a[0] != first || a[1] != second {
		t.Fatalf("the projected token was not read through the volume and again after rotation (%d assertions)", len(a))
	}

	// A token the endpoint does not trust is a refusal; its text names no token.
	untrusted := "eyJhbGciOiJSUzI1NiJ9.untrusted-projected-azure-token.sig"
	projectTokenVolume(t, dir, "3", untrusted)
	sendErr := h.sink.Send(ctx, testEvents(1, 3))
	if sendErr == nil {
		t.Fatal("an untrusted projected token was accepted")
	}

	h.letters.mu.Lock()
	letters := strings.Join(h.letters.rows, "\n")
	h.letters.mu.Unlock()
	for _, token := range []string{first, second, untrusted} {
		assertNoCredential(t, "the logs", []string{token}, h.logs.String())
		assertNoCredential(t, "the dead letters", []string{token}, letters)
		assertNoCredential(t, "the send error", []string{token}, sendErr.Error())
		assertNoCredential(t, "the authenticator", []string{token}, h.auth.String())
	}
}
