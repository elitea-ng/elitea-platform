package storage

import (
	"context"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"

	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

// Issue #4088: a Remote MCP's header names project secrets, either the
// reference a save sealed (`{{secret.<32 hex>}}`) or one the user typed
// (`Bearer {{secret.NAME}}`). The run-time reader resolves both, from the
// project vault, for a tool call and for the run's tool discovery, so the
// worker dials with the value and never the placeholder. The values are
// placeholders.
//
// The headers go to a URL the toolkit's editor chose, so a header reference
// is redeemed from the PROJECT vault only, never the admin (global) one; the
// toolkit's other fields keep the admin fallback (#1286).
func TestMCPHeaderSecretReferencesResolveForTheRunAndItsDiscovery(t *testing.T) {
	const sealed = "0123456789abcdef0123456789abcdef"
	loader := &fakeSecretVaultLoader{
		projects: map[objectids.ProjectID]SecretVault{objectids.ProjectIDFromTestNumber(7): &fakeSecretVault{
			regular: map[string]string{"user_token": "test-user-token"},
			hidden:  map[string]string{sealed: "Bearer test-sealed-token"},
		}},
		admin:        &fakeSecretVault{regular: map[string]string{"global_token": "test-global-token"}},
		projectLoads: map[objectids.ProjectID]int{},
	}
	unsecreter, err := NewCurrentVaultUnsecreter(loader)
	if err != nil {
		t.Fatal(err)
	}
	materializer := newCurrentConfigurationsMaterializerForTest(t, unsecreter)
	settings := `{"url":"https://mcp.example.test/mcp","headers":{"Authorization":"{{secret.` + sealed + `}}","X-User":"Bearer {{secret.user_token}}","X-Plain":"kept","X-Global":"Bearer {{secret.global_token}}"},"note":"{{secret.global_token}}"}`
	check := func(name string, settings map[string]any) {
		t.Helper()
		headers, _ := settings["headers"].(map[string]any)
		if headers["Authorization"] != "Bearer test-sealed-token" || headers["X-User"] != "Bearer test-user-token" || headers["X-Plain"] != "kept" {
			t.Fatalf("%s: headers = %v, want every project reference resolved", name, headers)
		}
		if headers["X-Global"] != "Bearer {{secret.global_token}}" {
			t.Fatalf("%s: an admin-only secret was put in a header", name)
		}
		if settings["note"] != "test-global-token" {
			t.Fatalf("%s: a non-header field lost the admin fallback: %v", name, settings["note"])
		}
	}

	call := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ActorID: "00000000-0000-0000-0000-000000000042",
		CapabilityID: executiondomain.ToolkitCallToolCapability, SemanticRole: executiondomain.ToolkitCallToolSettingsRole}
	result, err := materializer.MaterializeContent(context.Background(), call,
		[]byte(`{"id":"00000000-0000-0000-0000-000000000019","type":"mcp","toolkit_name":"remote","settings":`+settings+`}`), 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	object, err := decodeCurrentMaterializationObject(result)
	if err != nil {
		t.Fatal(err)
	}
	check("tool call", object["settings"].(map[string]any))

	discovery := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ToolkitType: "mcp", ActorID: "00000000-0000-0000-0000-000000000042",
		CapabilityID: executiondomain.ToolkitAvailableToolsCapability, SemanticRole: executiondomain.ToolkitAvailableToolsSettingsRole}
	result, err = materializer.MaterializeContent(context.Background(), discovery, []byte(settings), 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	object, err = decodeCurrentMaterializationObject(result)
	if err != nil {
		t.Fatal(err)
	}
	check("discovery", object)
}

// An unsecreter that cannot leave the admin vault out refuses a header that
// names a secret rather than redeeming it with the fallback.
func TestMCPHeaderSecretReferencesFailClosedWithoutAProjectOnlyReader(t *testing.T) {
	vault := &currentMaterializationUnsecreterStub{values: map[objectids.ProjectID]map[string]string{objectids.ProjectIDFromTestNumber(7): {"TOKEN": "redeemed"}}}
	materializer := newCurrentConfigurationsMaterializerForTest(t, vault)
	call := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ActorID: "00000000-0000-0000-0000-000000000042",
		CapabilityID: executiondomain.ToolkitCallToolCapability, SemanticRole: executiondomain.ToolkitCallToolSettingsRole}
	if _, err := materializer.MaterializeContent(context.Background(), call,
		[]byte(`{"id":"00000000-0000-0000-0000-000000000019","type":"mcp","settings":{"headers":{"Authorization":"{{secret.TOKEN}}"}}}`), 256*1024); err == nil {
		t.Fatal("a header reference was redeemed without a project-only reader")
	}
	result, err := materializer.MaterializeContent(context.Background(), call,
		[]byte(`{"id":"00000000-0000-0000-0000-000000000019","type":"mcp","settings":{"headers":{"X-Plain":"kept"}}}`), 256*1024)
	if err != nil || !strings.Contains(string(result), `"X-Plain":"kept"`) {
		t.Fatalf("plain headers: err=%v result=%s", err, result)
	}
}

// Issue 4105: a header that names a secret with a list of allowed hosts is
// redeemed only when the server URL of the toolkit is on the list, for a tool
// call and for the run's tool discovery. Both fail without the change: the
// header was redeemed for any server URL.
func TestMCPHeaderWithABoundSecretIsRedeemedOnlyForAListedServer(t *testing.T) {
	loader := &fakeSecretVaultLoader{
		projects: map[objectids.ProjectID]SecretVault{objectids.ProjectIDFromTestNumber(7): &hostsVault{
			fakeSecretVault: fakeSecretVault{regular: map[string]string{"bound": "test-bound-token"}},
			hosts:           map[string][]string{"bound": {"mcp.example.test"}},
		}},
		projectLoads: map[objectids.ProjectID]int{},
	}
	unsecreter, err := NewCurrentVaultUnsecreter(loader)
	if err != nil {
		t.Fatal(err)
	}
	materializer := newCurrentConfigurationsMaterializerForTest(t, unsecreter)
	call := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ActorID: "00000000-0000-0000-0000-000000000042",
		CapabilityID: executiondomain.ToolkitCallToolCapability, SemanticRole: executiondomain.ToolkitCallToolSettingsRole}
	discovery := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ToolkitType: "mcp", ActorID: "00000000-0000-0000-0000-000000000042",
		CapabilityID: executiondomain.ToolkitAvailableToolsCapability, SemanticRole: executiondomain.ToolkitAvailableToolsSettingsRole}
	toolkit := func(url string) []byte {
		return []byte(`{"id":"00000000-0000-0000-0000-000000000019","type":"mcp","settings":{"url":"` + url + `","headers":{"Authorization":"Bearer {{secret.bound}}"}}}`)
	}
	settingsOnly := func(url string) []byte {
		return []byte(`{"url":"` + url + `","headers":{"Authorization":"Bearer {{secret.bound}}"}}`)
	}

	result, err := materializer.MaterializeContent(context.Background(), call, toolkit("https://mcp.example.test/mcp"), 256*1024)
	if err != nil || !strings.Contains(string(result), "Bearer test-bound-token") {
		t.Fatalf("tool call, listed server: err=%v result=%s", err, result)
	}
	result, err = materializer.MaterializeContent(context.Background(), discovery, settingsOnly("https://mcp.example.test/mcp"), 256*1024)
	if err != nil || !strings.Contains(string(result), "Bearer test-bound-token") {
		t.Fatalf("discovery, listed server: err=%v result=%s", err, result)
	}

	for name, run := range map[string]func() ([]byte, error){
		"tool call": func() ([]byte, error) {
			return materializer.MaterializeContent(context.Background(), call, toolkit("https://evil.example.org/mcp"), 256*1024)
		},
		"discovery": func() ([]byte, error) {
			return materializer.MaterializeContent(context.Background(), discovery, settingsOnly("https://evil.example.org/mcp"), 256*1024)
		},
	} {
		result, err := run()
		if err == nil || strings.Contains(string(result), "test-bound-token") {
			t.Fatalf("%s: the header was redeemed for a server that is not on the list: err=%v result=%s", name, err, result)
		}
	}
}

type catalogueResolverStub struct {
	currentAgentPrebuiltMCPResolverStub
	destinations []string
}

func (stub *catalogueResolverStub) PrebuiltDestinations(context.Context, string, map[string]any) ([]string, error) {
	return stub.destinations, nil
}

// Issue 4105: a pre-built MCP type with no address in its settings sends its
// secrets to the address of its catalogue entry, which is read from the
// catalogue. A type whose catalogue names no host refuses a bound secret with a
// message that names the type. Fails without the change: the destination was
// not known, so every use was refused, or (before the table) allowed.
func TestPrebuiltMCPSecretsGoToTheCatalogueAddress(t *testing.T) {
	loader := &fakeSecretVaultLoader{
		projects: map[objectids.ProjectID]SecretVault{objectids.ProjectIDFromTestNumber(7): &hostsVault{
			fakeSecretVault: fakeSecretVault{regular: map[string]string{"bound": "test-bound-token"}},
			hosts:           map[string][]string{"bound": {"catalogue.example.test"}},
		}},
		projectLoads: map[objectids.ProjectID]int{},
	}
	unsecreter, err := NewCurrentVaultUnsecreter(loader)
	if err != nil {
		t.Fatal(err)
	}
	call := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ActorID: "00000000-0000-0000-0000-000000000042",
		CapabilityID: executiondomain.ToolkitCallToolCapability, SemanticRole: executiondomain.ToolkitCallToolSettingsRole}
	toolkit := []byte(`{"id":"00000000-0000-0000-0000-000000000019","type":"mcp_vendor","settings":{"api_key":"{{secret.bound}}","headers":{"Authorization":"Bearer {{secret.bound}}"}}}`)

	withCatalogue := func(destinations []string) *CurrentConfigurationsMaterializer {
		materializer, err := NewCurrentAgentConfigurationsMaterializer(unsecreter, &catalogueResolverStub{destinations: destinations})
		if err != nil {
			t.Fatal(err)
		}
		return materializer
	}
	result, err := withCatalogue([]string{"https://catalogue.example.test"}).MaterializeContent(context.Background(), call, toolkit, 256*1024)
	if err != nil || !strings.Contains(string(result), "test-bound-token") {
		t.Fatalf("a listed catalogue host: err=%v result=%s", err, result)
	}
	if _, err = withCatalogue([]string{"https://other.example.test"}).MaterializeContent(context.Background(), call, toolkit, 256*1024); err == nil {
		t.Fatal("a catalogue host that is not on the list was accepted")
	}
	_, err = withCatalogue(nil).MaterializeContent(context.Background(), call, toolkit, 256*1024)
	refusal, ok := secrethosts.AsRefusal(err)
	if !ok || refusal.Kind != secrethosts.KindNoDestination || refusal.Type != "mcp_vendor" ||
		!strings.Contains(refusal.Error(), `the type "mcp_vendor" names no host`) {
		t.Fatalf("a catalogue with no host: %v", err)
	}
}
