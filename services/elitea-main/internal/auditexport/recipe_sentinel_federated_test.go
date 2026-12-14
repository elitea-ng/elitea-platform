package auditexport_test

// The Microsoft Sentinel recipe's recommended credential (#3623): the
// federated workload token Azure Workload Identity projects into the
// elitea-main pod. The page's federated `recipe-config` block is loaded as
// the sink entry, checked and built the way boot does, and sends test events
// with a token read from a file at every token request.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
)

const (
	sentinelFederatedBlock = "values.yaml (Microsoft Sentinel, Logs Ingestion API, federated token)"
	// The path Azure Workload Identity's webhook projects the token to
	// (AZURE_FEDERATED_TOKEN_FILE).
	azureFederatedTokenFile = "/var/run/secrets/azure/tokens/azure-identity-token"
)

func TestRecipeSentinelFederatedTokenBlockSendsWithTheProjectedToken(t *testing.T) {
	b := block(t, sentinelPage, sentinelFederatedBlock)
	opts, _ := b.Entry["options"].(map[string]any)
	if opts["clientAuth"] != auditexport.OAuth2ClientAssertionFile {
		t.Fatalf("the federated block's clientAuth is %v, want %s", opts["clientAuth"], auditexport.OAuth2ClientAssertionFile)
	}
	if opts["clientAssertionFile"] != azureFederatedTokenFile {
		t.Fatalf("the federated block reads %v, want the Azure Workload Identity path %s", opts["clientAssertionFile"], azureFederatedTokenFile)
	}
	for _, secret := range []string{"clientKeyFile", "clientSecretFile"} {
		if _, ok := b.Entry[secret]; ok {
			t.Fatalf("the federated block names %s: it needs no secret file", secret)
		}
	}
	url, _ := b.Entry["url"].(string)
	m := dcrPathRe.FindStringSubmatch(url)
	if m == nil {
		t.Fatalf("the recipe url %s is not a data collection rule stream", url)
	}
	clientID, _ := opts["clientId"].(string)
	endpoint := exporttest.NewTokenEndpoint(t, clientID)
	token := "eyJhbGciOiJSUzI1NiJ9.recipe-projected-workload-token.sig"
	endpoint.TrustFederatedToken(token)
	file := filepath.Join(t.TempDir(), "azure-identity-token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dce := exporttest.NewLogsIngestionReceiver(t, endpoint, m[1], m[2], auditexport.LogsIngestionAPIVersion, sentinelColumns(t))
	sink := auditexport.RecipeOAuthSinkForTest(t, b.entryJSON(t), nil, dce.URL(),
		auditexport.RecipeOAuth{TokenURL: endpoint.URL(), TokenClient: endpoint.Client(), Sleep: (&waitLog{}).sleep, AssertionFile: file})

	events := recipeEvents(t, 3)
	sendAll(t, sink.Sink, events)
	if a := endpoint.Assertions(); len(a) != 1 || a[0] != token {
		t.Fatalf("the token request did not carry the projected token (%d assertions)", len(a))
	}
	if got := dce.Events(); len(got) != len(events) {
		t.Fatalf("%d items accepted, want %d (answers %v)", len(got), len(events), dce.Statuses())
	}

	// The page sets the pod label and the client id the webhook needs.
	page := pageText(t, sentinelPage)
	for _, want := range []string{`azure.workload.identity/use: "true"`, "azure.workload.identity/client-id"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Sentinel page does not set %s", want)
		}
	}
}
