package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// builderDefinitionsFile is the checked-in copy of the builder definitions
// that elitea-main lists under elitea_core/builder. The worker's size test of
// the whole tool surface reads the same file (ADR-0073, story 2), so a longer
// description or a new tool here is seen there. Regenerate it with
//
//	UPDATE_GOLDEN=1 go test ./internal/api/v2/mcp -run TestBuilderDefinitionsFile
//
// and review the diff.
const builderDefinitionsFile = "libs/proto/contracts/builder-tool-definitions-v1.json"

func builderDefinitionsPath() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..", "..", filepath.FromSlash(builderDefinitionsFile))
}

// renderedBuilderDefinitions is the listing as the platform serves it
// ({"tools": [{name, description, inputSchema}]}), written the same way every
// time: keys in sorted order, two spaces, no HTML escaping.
func renderedBuilderDefinitions(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(struct {
		Tools []Tool `json:"tools"`
	}{Tools: internalBuilderTools()}); err != nil {
		t.Fatalf("encode the builder definitions: %v", err)
	}
	return out.Bytes()
}

func TestBuilderDefinitionsFileIsCurrent(t *testing.T) {
	rendered := renderedBuilderDefinitions(t)
	path := builderDefinitionsPath()
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, rendered, 0o644); err != nil {
			t.Fatalf("write %s: %v", builderDefinitionsFile, err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate with UPDATE_GOLDEN=1)", builderDefinitionsFile, err)
	}
	if !bytes.Equal(want, rendered) {
		t.Fatalf("%s no longer matches internalBuilderTools(): the worker's size test reads the file, "+
			"so regenerate it with UPDATE_GOLDEN=1 go test ./internal/api/v2/mcp -run TestBuilderDefinitionsFile and review the change",
			builderDefinitionsFile)
	}
}

// The file is a listing a client could read: every tool has a name, a
// description and an object schema, and no name is listed twice.
func TestBuilderDefinitionsFileIsAWellFormedListing(t *testing.T) {
	raw, err := os.ReadFile(builderDefinitionsPath())
	if err != nil {
		t.Fatalf("read %s: %v", builderDefinitionsFile, err)
	}
	var listing struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &listing); err != nil {
		t.Fatalf("parse %s: %v", builderDefinitionsFile, err)
	}
	if len(listing.Tools) == 0 {
		t.Fatalf("%s lists no tool", builderDefinitionsFile)
	}
	seen := map[string]bool{}
	for _, tool := range listing.Tools {
		if tool.Name == "" || tool.Description == "" || tool.InputSchema["type"] != "object" {
			t.Errorf("tool %q is not a complete definition", tool.Name)
		}
		if seen[tool.Name] {
			t.Errorf("tool %q is listed twice", tool.Name)
		}
		seen[tool.Name] = true
	}
	if len(listing.Tools) != len(internalBuilderTools()) {
		t.Errorf("the file lists %d tools, the catalogue %d", len(listing.Tools), len(internalBuilderTools()))
	}
}
