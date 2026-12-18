package toolkits

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Issue #4088 (and #2131): a header typed into a Remote MCP is moved into the
// project vault on save, the row keeps a `{{secret.NAME}}` reference, a read
// serves that reference, and the next save keeps it. Before, the save stored
// the token as typed, every read hid it, and the next save of what the form
// read wrote the headers back without it. The values are placeholders.
const (
	mcpHeaderTokenTestValue = "Bearer test-header-token-value"
	mcpHeaderPlainTestValue = "test-plain-header-value"
)

func mcpHeaderSettings() map[string]any {
	return map[string]any{
		"url": "https://mcp.example.test/mcp",
		"headers": map[string]any{
			"Authorization": mcpHeaderTokenTestValue,
			"X-Test":        mcpHeaderPlainTestValue,
			"X-Ref":         "Bearer {{secret.user_named}}",
			"X-Empty":       "",
		},
	}
}

func TestARemoteMCPSaveMovesTypedHeaderValuesIntoTheVault(t *testing.T) {
	t.Parallel()
	sealed, mutations, failure := sealingHandler().sealToolkitSettings(context.Background(), remoteMCPToolkitType, mcpHeaderSettings())
	if failure != nil {
		t.Fatalf("failure=%+v", failure)
	}
	moved := map[string]string{}
	for _, mutation := range mutations {
		moved[strings.Join(mutation.Path, ".")] = mutation.Value
	}
	if len(moved) != 2 || moved["headers.Authorization"] != mcpHeaderTokenTestValue || moved["headers.X-Test"] != mcpHeaderPlainTestValue {
		t.Fatalf("moved %d header values, want Authorization and X-Test", len(moved))
	}
	headers, _ := sealed["headers"].(map[string]any)
	for _, name := range []string{"Authorization", "X-Test"} {
		if reference, _ := headers[name].(string); !mcpClientSecretReference.MatchString(reference) {
			t.Fatalf("stored %s is not a vault reference", name)
		}
	}
	if headers["X-Ref"] != "Bearer {{secret.user_named}}" || headers["X-Empty"] != "" {
		t.Fatalf("a reference or an empty header was changed: %v", headers)
	}
	encoded, _ := json.Marshal(sealed)
	if strings.Contains(string(encoded), "test-header-token-value") || strings.Contains(string(encoded), mcpHeaderPlainTestValue) {
		t.Fatal("the stored settings still hold a typed header value")
	}
}

// The round trip that lost the token (#2131): the read serves the references,
// the form sends back what it read, and the save keeps every header.
func TestRemoteMCPHeadersSurviveTheNextSettingsSave(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	stored, _, failure := handler.sealToolkitSettings(context.Background(), remoteMCPToolkitType, mcpHeaderSettings())
	if failure != nil {
		t.Fatalf("failure=%+v", failure)
	}
	served, _ := redactSettings(stored).(map[string]any)
	servedHeaders, _ := served["headers"].(map[string]any)
	storedHeaders, _ := stored["headers"].(map[string]any)
	if len(servedHeaders) != len(storedHeaders) {
		t.Fatalf("the read served %d headers, want %d", len(servedHeaders), len(storedHeaders))
	}
	served["timeout"] = 120 // the user edits another field
	resaved, mutations, failure := handler.sealToolkitSettings(context.Background(), remoteMCPToolkitType, served)
	if failure != nil || len(mutations) != 0 {
		t.Fatalf("failure=%+v mutations=%d, want the references kept", failure, len(mutations))
	}
	resavedHeaders, _ := resaved["headers"].(map[string]any)
	for name, value := range storedHeaders {
		if resavedHeaders[name] != value {
			t.Fatalf("header %s after the second save = %v, want %v", name, resavedHeaders[name], value)
		}
	}
}

// A pre-built server's catalogue schema declares no headers. A typed token
// there was refused as an undeclared credential; it is sealed now, like the
// Remote MCP's, and the catalogue's map is not written to.
func TestAPrebuiltMCPSaveSealsTypedHeaders(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	handler.dynamicTypeSchemas = prebuiltClientSecretTypeSchemas{}
	sealed, mutations, failure := handler.sealToolkitSettings(context.Background(), "mcp_release", map[string]any{
		"org":     "eng",
		"headers": map[string]any{"Authorization": "Bearer ghp_" + strings.Repeat("a", 36)},
	})
	if failure != nil || len(mutations) != 1 {
		t.Fatalf("failure=%+v mutations=%d", failure, len(mutations))
	}
	headers, _ := sealed["headers"].(map[string]any)
	if reference, _ := headers["Authorization"].(string); !mcpClientSecretReference.MatchString(reference) {
		t.Fatal("the pre-built server's header was not sealed")
	}
	catalogue, _ := prebuiltClientSecretTypeSchemas{}.ListToolkitTypeSchemas(context.Background())
	if _, leaked := catalogue["mcp_release"]["properties"].(map[string]any)["headers"]; leaked {
		t.Fatal("the catalogue's schema map was written to")
	}
}

// No header, null headers, empty values and references need no vault.
func TestAnMCPSaveWithoutTypedHeadersNeedsNoVault(t *testing.T) {
	t.Parallel()
	for _, settings := range []map[string]any{
		{"url": "https://mcp.example.test/mcp", "headers": nil},
		{"url": "https://mcp.example.test/mcp", "headers": map[string]any{}},
		{"url": "https://mcp.example.test/mcp", "headers": map[string]any{"X-A": "", "X-B": "  "}},
		{"url": "https://mcp.example.test/mcp", "headers": map[string]any{"Authorization": "{{secret.token}}"}},
	} {
		sealed, mutations, failure := NewHandlerWithRepo(nil).sealToolkitSettings(context.Background(), remoteMCPToolkitType, settings)
		if failure != nil || len(mutations) != 0 || len(sealed) != len(settings) {
			t.Fatalf("settings %v: failure=%+v mutations=%d", settings, failure, len(mutations))
		}
	}
}

// Another toolkit type's headers are not this rule's.
func TestANonMCPToolkitsHeadersAreNotSealed(t *testing.T) {
	t.Parallel()
	sealing := withMCPHeadersSealed("openapi", map[string]any{}, mcpHeaderSettings())
	if _, sealed := sealing["headers"]; sealed {
		t.Fatal("an openapi toolkit's headers were planned for the vault")
	}
}

// A header that mixes a typed token with a reference is refused, naming the
// header: neither sealed whole (its reference would stop resolving) nor
// stored as typed. A template of references and a scheme word is kept.
func TestAnMCPHeaderMixingATokenWithAReferenceIsRefused(t *testing.T) {
	t.Parallel()
	_, _, failure := sealingHandler().sealToolkitSettings(context.Background(), remoteMCPToolkitType, map[string]any{
		"url":     "https://mcp.example.test/mcp",
		"headers": map[string]any{"Authorization": "Bearer ghp_" + strings.Repeat("a", 36) + " {{secret.suffix}}"},
	})
	if failure == nil || failure.field != "headers.Authorization" {
		t.Fatalf("failure = %+v, want the header refused", failure)
	}
	for _, template := range []string{"{{secret.a}}:{{secret.b}}", "token={{secret.a}}", "Bearer {{secret.a}}"} {
		sealed, mutations, failure := NewHandlerWithRepo(nil).sealToolkitSettings(context.Background(), remoteMCPToolkitType,
			map[string]any{"url": "https://mcp.example.test/mcp", "headers": map[string]any{"X": template}})
		if failure != nil || len(mutations) != 0 || sealed["headers"].(map[string]any)["X"] != template {
			t.Fatalf("template %q: failure=%+v mutations=%d", template, failure, len(mutations))
		}
	}
}
