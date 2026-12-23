package toolkits

import (
	"context"
	"errors"
	"testing"
)

// typeSchemas answers one dynamic catalogue, or fails.
type typeSchemas struct {
	types map[string]map[string]any
	err   error
}

func (s typeSchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return s.types, s.err
}

func importCheckHandler(dynamic ToolkitTypeSchemaSource, projections ...ToolkitTypeProjection) *Handler {
	handler := NewHandlerWithRepo(nil)
	handler.dynamicTypeSchemas = dynamic
	handler.projections = projections
	return handler
}

// The import judges a type as a save does (#4510): these are the same sources
// writeSchemaFor reads, one case per source.
func TestImportTypeCheckerJudgesATypeAsASaveDoes(t *testing.T) {
	dynamic := typeSchemas{types: map[string]map[string]any{"mcp_docs": {"properties": map[string]any{}}}}
	provider := &stubProjection{name: "provider", projected: []ProjectedToolkitType{{Type: "acme_Acme", Schema: map[string]any{"properties": map[string]any{}}}}}
	cases := []struct {
		name        string
		toolkitType string
		handler     *Handler
		want        error
	}{
		{"unknown", "no_such_type", importCheckHandler(dynamic, provider), ErrUnknownToolkitType},
		{"empty", "", importCheckHandler(dynamic, provider), ErrUnknownToolkitType},
		{"built-in", "github", importCheckHandler(dynamic, provider), nil},
		{"application", "application", importCheckHandler(nil), nil},
		{"custom", "custom", importCheckHandler(nil), nil},
		{"dynamic catalogue", "mcp_docs", importCheckHandler(dynamic), nil},
		{"provider projection", "acme_Acme", importCheckHandler(nil, provider), nil},
		{"unreadable dynamic catalogue", "no_such_type", importCheckHandler(typeSchemas{err: errors.New("down")}), ErrToolkitTypesUnavailable},
		{"unreadable projection", "no_such_type", importCheckHandler(nil, &stubProjection{name: "down", err: errors.New("down")}), ErrToolkitTypesUnavailable},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := testCase.handler.ImportTypeChecker()(t.Context(), testCase.toolkitType)
			if !errors.Is(got, testCase.want) {
				t.Errorf("check(%q) = %v, want %v", testCase.toolkitType, got, testCase.want)
			}
		})
	}
}

// An unreadable source is not "unknown": the type may exist.
func TestImportTypeCheckerDoesNotCallAnUnreadableTypeUnknown(t *testing.T) {
	got := importCheckHandler(typeSchemas{err: errors.New("down")}).ImportTypeChecker()(t.Context(), "no_such_type")
	if errors.Is(got, ErrUnknownToolkitType) {
		t.Fatalf("check = %v, must not be the unknown-type error", got)
	}
}

// One request reads each source once, however many toolkits it holds.
func TestImportTypeCheckerReadsEachSourceOnce(t *testing.T) {
	source := &countingSchemas{}
	check := importCheckHandler(source).ImportTypeChecker()
	for range 3 {
		if err := check(t.Context(), "mcp_docs"); err != nil {
			t.Fatalf("check = %v", err)
		}
	}
	if source.reads != 1 {
		t.Errorf("the schemas were read %d times, want once", source.reads)
	}
}
