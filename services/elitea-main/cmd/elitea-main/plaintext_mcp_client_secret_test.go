package main

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Issue #4043: the pinned schemas the seal reads know that an MCP toolkit's
// client_secret is a secret, for the generic type, the legacy mcp_config and
// a pre-built server this binary has no catalogue row for. The value is a
// placeholder, never a real credential.
const plaintextMCPTestSecret = "test-client-secret-value"

func TestPinnedPlaintextSchemasSealTheMCPClientSecret(t *testing.T) {
	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		t.Fatal(err)
	}
	id := func() (string, error) { return "0123456789abcdef0123456789abcdef", nil }
	for _, toolkitType := range []string{"mcp", "mcp_config", "mcp_release_intelligence"} {
		data := map[string]any{"url": "https://mcp.example.test/mcp", "client_id": "app", "client_secret": plaintextMCPTestSecret}
		got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableToolkit, plaintextRowID("1"), toolkitType, data, schemas))
		if got["client_secret"] != reasonSecretNotSealed {
			t.Fatalf("%s client_secret = %v, want secret_field_not_sealed", toolkitType, got)
		}
		sealed, mutations, err := sealPlaintextRow(plaintextTableToolkit, toolkitType, data, schemas, id)
		if err != nil || len(mutations) != 1 || mutations[0].Value != plaintextMCPTestSecret {
			t.Fatalf("%s: mutations=%d err=%v", toolkitType, len(mutations), err)
		}
		if sealed["client_secret"] != "{{secret.0123456789abcdef0123456789abcdef}}" ||
			sealed["client_id"] != "app" || sealed["url"] != "https://mcp.example.test/mcp" {
			t.Fatalf("%s sealed row = %v", toolkitType, sealed)
		}
		// Twice is harmless: a reference is not sealed again.
		if _, again, err := sealPlaintextRow(plaintextTableToolkit, toolkitType, sealed, schemas, id); err != nil || len(again) != 0 {
			t.Fatalf("%s second seal: mutations=%d err=%v, want none", toolkitType, len(again), err)
		}
	}
}

// Another toolkit type's fields are not judged as MCP ones.
func TestPinnedPlaintextSchemasLeaveOtherTypesAlone(t *testing.T) {
	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		t.Fatal(err)
	}
	if _, known := schemas.toolkitProperties("not_a_toolkit_type"); known {
		t.Fatal("an unknown type became known")
	}
}
