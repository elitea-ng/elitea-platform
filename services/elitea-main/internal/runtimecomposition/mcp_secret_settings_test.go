package runtimecomposition

import (
	"context"
	"errors"

	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	toolkitexecution "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
)

// Issue #4043. An MCP toolkit's client_secret is sealed into the project vault
// on save; the readers that hand it on must redeem it. These tests run the
// REAL resolver over the REAL pinned snapshot (and the pre-built server
// source), with only the vault, nested-toolkit, configuration and model
// collaborators faked. Every one fails on the old schema, which planned no
// secret field for an MCP type.

// The test values are placeholders, never a real credential.
const (
	mcpSecretTestReference = "{{secret.0123456789abcdef0123456789abcdef}}"
	mcpSecretTestValue     = "test-client-secret-value"
)

// mcpSecretVaultStub redeems the one test reference and records what it was
// asked for.
type mcpSecretVaultStub struct{ asked []map[string]any }

func (v *mcpSecretVaultStub) Unsecret(_ context.Context, _ objectids.ProjectID, data map[string]any) (map[string]any, error) {
	v.asked = append(v.asked, data)
	out := make(map[string]any, len(data))
	for key, value := range data {
		if value == mcpSecretTestReference {
			value = mcpSecretTestValue
		}
		out[key] = value
	}
	return out, nil
}

type mcpSecretNoNestedToolkits struct{}

func (mcpSecretNoNestedToolkits) GetCurrentNestedToolkit(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (configurationapp.CurrentNestedToolkit, bool, error) {
	return configurationapp.CurrentNestedToolkit{}, false, nil
}

type mcpSecretNoConfigurations struct{}

func (mcpSecretNoConfigurations) Expand(_ context.Context, request configurationapp.CurrentExpansionRequest) (map[string]any, error) {
	return request.Payload, nil
}

type mcpSecretNoModels struct{}

func (mcpSecretNoModels) IsCurrentModelVisible(context.Context, objectids.ProjectID, string, string) (bool, error) {
	return true, nil
}

// mcpSecretResolver composes the claim/reference resolver production builds:
// the pinned snapshot first, then the pre-built MCP catalogue.
func mcpSecretResolver(t *testing.T, vault *mcpSecretVaultStub) *configurationapp.CurrentToolkitSettingsResolver {
	t.Helper()
	snapshot, err := LoadPinnedCurrentToolkitSchemaSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	prebuilt, err := newCurrentAgentPrebuiltMCP(&currentPrebuiltMCPStoreStub{entry: enabledPrebuiltMCPEntry()})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := NewCurrentCompositeToolkitSchemaCatalog(snapshot, prebuilt)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := configurationapp.NewCurrentToolkitSettingsResolver(
		catalog, mcpSecretNoNestedToolkits{}, mcpSecretNoConfigurations{}, mcpSecretNoModels{}, vault)
	if err != nil {
		t.Fatal(err)
	}
	return resolver
}

// mcpSecretTypes are the MCP family's stored types: the generic Remote MCP,
// a pre-built server, and the legacy mcp_config.
var mcpSecretTypes = []string{"mcp", "mcp_release_intelligence", "mcp_config"}

// Claim mode is what Main's OAuth token exchange reads the client secret
// through (CurrentDelegatedAuthToolkitSettings): it must redeem the sealed
// value from the vault, never pass the reference on.
func TestClaimModeRedeemsASealedMCPClientSecret(t *testing.T) {
	t.Parallel()
	for _, toolkitType := range mcpSecretTypes {
		vault := &mcpSecretVaultStub{}
		resolved, err := mcpSecretResolver(t, vault).Resolve(context.Background(), configurationapp.CurrentToolkitSettingsRequest{
			ToolkitType: toolkitType,
			Settings:    map[string]any{"url": "https://mcp.example.test/mcp", "client_id": "app", "client_secret": mcpSecretTestReference},
			ProjectID:   objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(11),
			Mode: configurationapp.CurrentToolkitSettingsClaimMode,
		})
		if err != nil {
			t.Fatalf("%s: %v", toolkitType, err)
		}
		if resolved["client_secret"] != mcpSecretTestValue {
			t.Fatalf("%s: client_secret = %v, want the vault's value", toolkitType, resolved["client_secret"])
		}
		if resolved["client_id"] != "app" || resolved["url"] != "https://mcp.example.test/mcp" {
			t.Fatalf("%s: other settings changed: %v", toolkitType, resolved)
		}
		if len(vault.asked) != 1 || len(vault.asked[0]) != 1 {
			t.Fatalf("%s: the vault was asked for %v, want the client secret only", toolkitType, vault.asked)
		}
	}
}

// Reference mode (the run's freeze and the save-time check) keeps the
// reference sealed, reads no vault, and refuses a plain-text client secret
// with secret_not_sealed: a row the start-up move has not reached fails
// closed rather than copying the plaintext into a frozen run input.
func TestReferenceModeKeepsTheMCPClientSecretSealed(t *testing.T) {
	t.Parallel()
	for _, toolkitType := range mcpSecretTypes {
		vault := &mcpSecretVaultStub{}
		resolver := mcpSecretResolver(t, vault)
		request := configurationapp.CurrentToolkitSettingsRequest{
			ToolkitType: toolkitType,
			Settings:    map[string]any{"url": "https://mcp.example.test/mcp", "client_secret": mcpSecretTestReference},
			ProjectID:   objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(11),
			Mode: configurationapp.CurrentToolkitSettingsReferenceMode,
		}
		resolved, err := resolver.Resolve(context.Background(), request)
		if err != nil || resolved["client_secret"] != mcpSecretTestReference || len(vault.asked) != 0 {
			t.Fatalf("%s: resolved=%v err=%v vault=%v", toolkitType, resolved, err, vault.asked)
		}

		request.Settings = map[string]any{"url": "https://mcp.example.test/mcp", "client_secret": mcpSecretTestValue}
		_, err = resolver.Resolve(context.Background(), request)
		var validation *configurationapp.CurrentToolkitSettingsValidationError
		if !errors.As(err, &validation) || len(validation.Violations) != 1 ||
			validation.Violations[0].Field != "client_secret" ||
			validation.Violations[0].Code != configurationapp.CurrentToolkitSecretNotSealedCode {
			t.Fatalf("%s: a plain-text client secret was not refused: %v", toolkitType, err)
		}
		if strings.Contains(err.Error(), mcpSecretTestValue) {
			t.Fatalf("%s: the refusal names the secret value", toolkitType)
		}
	}
}

// mcpSecretToolkitReader serves one stored toolkit row.
type mcpSecretToolkitReader struct {
	snapshot toolkitexecution.CurrentMCPToolkitSnapshot
}

func (r mcpSecretToolkitReader) GetCurrentMCPToolkit(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (toolkitexecution.CurrentMCPToolkitSnapshot, bool, error) {
	return r.snapshot, true, nil
}

// The OAuth token exchange's own reader: a stored Remote MCP row whose
// client secret is a vault reference gives the proxy the value, in both the
// ordinary and the project-owned (provenance) resolution.
func TestTheOAuthExchangeReaderReceivesTheMCPClientSecret(t *testing.T) {
	t.Parallel()
	vault := &mcpSecretVaultStub{}
	reader := mcpSecretToolkitReader{snapshot: toolkitexecution.CurrentMCPToolkitSnapshot{
		ID: objectids.ToolkitIDFromTestNumber(5), Type: "mcp", Name: "remote",
		Settings: map[string]any{"url": "https://mcp.example.test/mcp", "client_id": "app", "client_secret": mcpSecretTestReference},
	}}
	settings, err := toolkitexecution.NewCurrentDelegatedAuthToolkitSettings(reader, mcpSecretResolver(t, vault))
	if err != nil {
		t.Fatal(err)
	}
	settings.WithProjectOwnedToolkitSettings(mcpSecretResolver(t, &mcpSecretVaultStub{}))
	resolved, found, err := settings.ResolveDelegatedAuthToolkitSettings(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ToolkitIDFromTestNumber(5))
	if err != nil || !found {
		t.Fatalf("found=%t err=%v", found, err)
	}
	if resolved.Settings["client_secret"] != mcpSecretTestValue ||
		resolved.ProjectOwnedSettings["client_secret"] != mcpSecretTestValue {
		t.Fatalf("the exchange reader got %v / %v, want the vault's value",
			resolved.Settings["client_secret"], resolved.ProjectOwnedSettings["client_secret"])
	}
}

// Only the MCP family gains the field; another type's schema is untouched,
// and an operator's own parameter schema keeps its fields.
func TestOnlyMCPTypesGainTheClientSecretField(t *testing.T) {
	t.Parallel()
	if got := withMCPSecretSettings("github", map[string]any{}); len(got) != 0 {
		t.Fatalf("a non-MCP type gained %v", got)
	}
	got := withMCPSecretSettings("mcp_ado", map[string]any{"org": map[string]any{"type": "string"}})
	property, _ := got["client_secret"].(map[string]any)
	if _, kept := got["org"]; !kept || property["secret"] != true {
		t.Fatalf("pre-built schema = %v", got)
	}
	declared := map[string]any{"client_secret": map[string]any{"title": "Client Secret"}}
	got = withMCPSecretSettings("mcp", declared)
	property, _ = got["client_secret"].(map[string]any)
	if property["title"] != "Client Secret" || property["secret"] != true {
		t.Fatalf("declared property = %v", got)
	}
}
