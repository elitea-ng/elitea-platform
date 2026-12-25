package main

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Issue #4088: the seal reads an MCP toolkit's typed header values as secret
// fields, for the generic type, the legacy mcp_config and a pre-built server,
// as a save does. References, empty values and other types' rows are left
// alone. The values are placeholders.
const plaintextMCPTestHeader = "Bearer test-header-token-value"

func TestPinnedPlaintextSchemasSealTheMCPHeaders(t *testing.T) {
	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	id := func() (string, error) {
		next++
		return strings.Repeat("0", 31) + string(rune('0'+next)), nil
	}
	for _, toolkitType := range []string{"mcp", "mcp_config", "mcp_release_intelligence"} {
		next = 0
		data := map[string]any{"url": "https://mcp.example.test/mcp", "headers": map[string]any{
			"Authorization": plaintextMCPTestHeader, "X-Test": "plain", "X-Ref": "Bearer {{secret.user_named}}", "X-Empty": "",
		}}
		got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableToolkit, plaintextRowID("1"), toolkitType, data, schemas))
		if got["headers.Authorization"] != reasonSecretNotSealed || got["headers.X-Test"] != reasonSecretNotSealed || len(got) != 2 {
			t.Fatalf("%s findings = %v, want the two typed headers as secret_field_not_sealed only", toolkitType, got)
		}
		sealed, mutations, err := sealPlaintextRow(plaintextTableToolkit, toolkitType, data, schemas, id)
		if err != nil || len(mutations) != 2 {
			t.Fatalf("%s: mutations=%d err=%v", toolkitType, len(mutations), err)
		}
		headers, _ := sealed["headers"].(map[string]any)
		for _, name := range []string{"Authorization", "X-Test"} {
			if !sealTestReference.MatchString(headers[name].(string)) {
				t.Fatalf("%s header %s = %v, want a reference", toolkitType, name, headers[name])
			}
		}
		if headers["X-Ref"] != "Bearer {{secret.user_named}}" || headers["X-Empty"] != "" || sealed["url"] != "https://mcp.example.test/mcp" {
			t.Fatalf("%s sealed row = %v", toolkitType, sealed)
		}
		if _, again, err := sealPlaintextRow(plaintextTableToolkit, toolkitType, sealed, schemas, id); err != nil || len(again) != 0 {
			t.Fatalf("%s second seal: mutations=%d err=%v, want none", toolkitType, len(again), err)
		}
	}
}

// Another type's `headers` are that type's own: not sealed by the MCP rule.
func TestPinnedPlaintextSchemasLeaveOtherTypesHeadersAlone(t *testing.T) {
	sealing := sealingProperties(plaintextTableToolkit, "openapi", map[string]any{"headers": map[string]any{}},
		map[string]any{"headers": map[string]any{"Authorization": plaintextMCPTestHeader}})
	if property, _ := sealing["headers"].(map[string]any); len(property) != 0 {
		t.Fatalf("openapi headers planned for the vault: %v", sealing["headers"])
	}
}

// A credential the seal does not move stays in the report: a header that
// mixes a typed token with a reference is listed for a manual fix beside the
// headers the seal moves, never hidden by them.
func TestPlaintextReportKeepsAnUnmovedHeaderCredential(t *testing.T) {
	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"url": "https://mcp.example.test/mcp", "headers": map[string]any{
		"Authorization": "Bearer ghp_" + strings.Repeat("a", 36) + " {{secret.suffix}}",
		"X-Test":        "plain",
	}}
	got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableToolkit, plaintextRowID("1"), "mcp", data, schemas))
	if got["headers.X-Test"] != reasonSecretNotSealed || got["headers.Authorization"] != reasonDeclaredNotSecret {
		t.Fatalf("findings = %v, want X-Test moved and Authorization left for a manual fix", got)
	}
}
