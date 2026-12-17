package toolkits

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// Issue #4043: the Remote MCP `client_secret` is a secret field. A save moves
// it into the project vault, a read serves only the reference, and a save of
// what the read served keeps it. The value is a placeholder, never a real
// credential.
const mcpClientSecretTestValue = "test-client-secret-value"

var mcpClientSecretReference = regexp.MustCompile(`^\{\{secret\.[0-9a-f]{32}\}\}$`)

// The served `mcp` schema says so itself: the hand-written entry wins over
// the projection property by property, so its own marker is what the save
// reads.
func TestTheServedRemoteMCPSchemaMarksTheClientSecretSecret(t *testing.T) {
	t.Parallel()
	schema, err := sealingHandler().writeSchemaFor(context.Background(), remoteMCPToolkitType)
	if err != nil {
		t.Fatalf("failure=%+v", err)
	}
	property, _ := schema.properties["client_secret"].(map[string]any)
	if secret, _ := property["secret"].(bool); !secret {
		t.Fatalf("client_secret = %v, want secret: true", property)
	}
}

func TestARemoteMCPSaveMovesTheClientSecretIntoTheVault(t *testing.T) {
	t.Parallel()
	settings := map[string]any{
		"url": "https://mcp.example.test/mcp", "client_id": "app",
		"client_secret": mcpClientSecretTestValue,
	}
	sealed, mutations, failure := sealingHandler().sealToolkitSettings(context.Background(), remoteMCPToolkitType, settings)
	if failure != nil {
		t.Fatalf("failure=%+v", failure)
	}
	if len(mutations) != 1 || mutations[0].Value != mcpClientSecretTestValue {
		t.Fatalf("mutations=%d, want the client secret moved into the vault", len(mutations))
	}
	reference, _ := sealed["client_secret"].(string)
	if !mcpClientSecretReference.MatchString(reference) || reference != "{{secret."+mutations[0].Name+"}}" {
		t.Fatalf("stored client_secret = %q, want the reference of the vault entry", reference)
	}
	if sealed["client_id"] != "app" || sealed["url"] != "https://mcp.example.test/mcp" {
		t.Fatalf("other settings changed: %v", sealed)
	}
	encoded, _ := json.Marshal(sealed)
	if strings.Contains(string(encoded), mcpClientSecretTestValue) {
		t.Fatal("the stored settings still hold the secret")
	}
}

// The round trip that used to lose the secret: the read serves the
// reference (never the value), the edit form sends back what it read, and
// the next save keeps the reference without writing the vault again.
func TestARemoteMCPClientSecretSurvivesTheNextSettingsSave(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	stored, _, failure := handler.sealToolkitSettings(context.Background(), remoteMCPToolkitType, map[string]any{
		"url": "https://mcp.example.test/mcp", "client_secret": mcpClientSecretTestValue,
	})
	if failure != nil {
		t.Fatalf("failure=%+v", failure)
	}
	served, _ := redactSettings(stored).(map[string]any)
	if served["client_secret"] != stored["client_secret"] {
		t.Fatalf("the read served %v, want the reference", served["client_secret"])
	}
	encoded, _ := json.Marshal(served)
	if strings.Contains(string(encoded), mcpClientSecretTestValue) {
		t.Fatal("the read returned the secret")
	}
	served["timeout"] = 120 // the user edits another field
	resaved, mutations, failure := handler.sealToolkitSettings(context.Background(), remoteMCPToolkitType, served)
	if failure != nil || len(mutations) != 0 {
		t.Fatalf("failure=%+v mutations=%d, want the reference kept as it is", failure, len(mutations))
	}
	if resaved["client_secret"] != stored["client_secret"] {
		t.Fatalf("client_secret after the second save = %v, want %v", resaved["client_secret"], stored["client_secret"])
	}
}

// A read never returns a plain-text client secret, as before.
func TestAReadNeverServesAPlainMCPClientSecret(t *testing.T) {
	t.Parallel()
	served, _ := redactSettings(map[string]any{
		"url": "https://mcp.example.test/mcp", "client_secret": mcpClientSecretTestValue,
	}).(map[string]any)
	if _, present := served["client_secret"]; present {
		t.Fatal("a plain-text client secret was served")
	}
}

// prebuiltClientSecretTypeSchemas is the dynamic catalogue of one pre-built
// server, as mcpregistry.PrebuiltStore lists it: the operator's parameters,
// where client_secret is a reserved name and never appears.
type prebuiltClientSecretTypeSchemas struct{}

func (prebuiltClientSecretTypeSchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return map[string]map[string]any{
		"mcp_release": {"properties": map[string]any{"org": map[string]any{"type": "string"}}},
	}, nil
}

// No MCP-family save stores a client secret in plain text. A pre-built
// server's catalogue schema does not declare the field, and before the save
// stored it as typed (the value is not credential-shaped), which a run then
// refused. Now it is sealed, as for the Remote MCP.
func TestAPrebuiltMCPSaveSealsTheClientSecret(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	handler.dynamicTypeSchemas = prebuiltClientSecretTypeSchemas{}
	catalogue, _ := prebuiltClientSecretTypeSchemas{}.ListToolkitTypeSchemas(context.Background())
	sealed, mutations, failure := handler.sealToolkitSettings(context.Background(), "mcp_release",
		map[string]any{"org": "eng", "client_secret": mcpClientSecretTestValue})
	if failure != nil || len(mutations) != 1 || mutations[0].Value != mcpClientSecretTestValue {
		t.Fatalf("failure=%+v mutations=%d", failure, len(mutations))
	}
	if reference, _ := sealed["client_secret"].(string); !mcpClientSecretReference.MatchString(reference) || sealed["org"] != "eng" {
		t.Fatalf("sealed = %v", sealed)
	}
	if _, leaked := catalogue["mcp_release"]["properties"].(map[string]any)["client_secret"]; leaked {
		t.Fatal("the catalogue's schema map was written to")
	}
}

// A row with no client secret, or an empty one, is stored as sent.
func TestAnMCPSaveWithoutAClientSecretNeedsNoVault(t *testing.T) {
	t.Parallel()
	for _, settings := range []map[string]any{
		{"url": "https://mcp.example.test/mcp"},
		{"url": "https://mcp.example.test/mcp", "client_secret": ""},
		{"url": "https://mcp.example.test/mcp", "client_secret": nil},
	} {
		sealed, mutations, failure := NewHandlerWithRepo(nil).sealToolkitSettings(context.Background(), remoteMCPToolkitType, settings)
		if failure != nil || len(mutations) != 0 || len(sealed) != len(settings) {
			t.Fatalf("settings %v: failure=%+v mutations=%d sealed=%v", settings, failure, len(mutations), sealed)
		}
	}
}
