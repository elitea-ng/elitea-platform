package runtimecomposition

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

type fixedSchemaSource struct {
	types map[string]map[string]any
	err   error
	asked *[]string
}

func (s fixedSchemaSource) FindCurrentActorVisibleToolkitSchema(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, toolkitType string) (configurationapp.CurrentToolkitSchema, bool, error) {
	if s.asked != nil {
		*s.asked = append(*s.asked, toolkitType)
	}
	if s.err != nil {
		return configurationapp.CurrentToolkitSchema{}, false, s.err
	}
	properties, found := s.types[toolkitType]
	return configurationapp.CurrentToolkitSchema{Properties: properties}, found, nil
}

// #3992: an agent run dropped `wikis_query` as toolkit_schema_unavailable
// because the run's catalogue had no provider types at all.
func TestTheRunsCatalogueResolvesAProviderToolkitType(t *testing.T) {
	builtIn, err := LoadPinnedCurrentToolkitSchemaSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	providers := currentProviderToolkitSchemas{properties: func(_ context.Context, toolkitType string) (map[string]any, bool, error) {
		if toolkitType == "wikis_query" {
			return map[string]any{"selected_tools": map[string]any{"type": "array"}}, true, nil
		}
		return nil, false, nil
	}}
	var asked []string
	prebuilt := fixedSchemaSource{types: map[string]map[string]any{"mcp_github": {"url": map[string]any{"type": "string"}}}, asked: &asked}
	catalogue, err := NewCurrentCompositeToolkitSchemaCatalog(builtIn, chainedToolkitSchemaSources{prebuilt, providers})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	schema, found, err := catalogue.FindEffectiveToolkitSchema(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3), "wikis_query")
	if err != nil || !found {
		t.Fatalf("wikis_query must resolve: found=%v err=%v", found, err)
	}
	if _, ok := schema.Properties["selected_tools"]; !ok {
		t.Errorf("properties %v", schema.Properties)
	}
	// The pre-built MCP overlay is asked first and keeps its own types.
	if _, found, err := catalogue.FindEffectiveToolkitSchema(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3), "mcp_github"); !found || err != nil {
		t.Errorf("mcp_github: found=%v err=%v", found, err)
	}
	if len(asked) == 0 || asked[0] != "wikis_query" {
		t.Errorf("the pre-built overlay must be asked before the provider hub: %v", asked)
	}
	// A type no source knows is still unknown.
	if _, found, err := catalogue.FindEffectiveToolkitSchema(ctx, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3), "made_up_type"); found || err != nil {
		t.Errorf("made_up_type: found=%v err=%v", found, err)
	}
}

func TestAnUnreadableSchemaSourceStopsTheChain(t *testing.T) {
	broken := errors.New("plane unreadable")
	called := false
	chain := chainedToolkitSchemaSources{
		fixedSchemaSource{err: broken},
		currentProviderToolkitSchemas{properties: func(context.Context, string) (map[string]any, bool, error) {
			called = true
			return map[string]any{}, true, nil
		}},
	}
	if _, _, err := chain.FindCurrentActorVisibleToolkitSchema(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3), "wikis_query"); !errors.Is(err, broken) {
		t.Fatalf("err %v", err)
	}
	if called {
		t.Error("a later source must not answer for one that could not be read")
	}
	if _, _, err := (currentProviderToolkitSchemas{}).FindCurrentActorVisibleToolkitSchema(context.Background(), objectids.ProjectID{}, objectids.UserIDFromTestNumber(3), "wikis_query"); !errors.Is(err, ErrCurrentToolkitSchemaLookupInvalid) {
		t.Errorf("invalid project: %v", err)
	}
}
