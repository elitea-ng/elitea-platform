package toolkits

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/facade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhub"
)

// deepWikiHandler is a handler whose provider hub has admitted the real
// DeepWiki descriptor, as the registrar records it (status inactive, posture
// record: what the standalone and E2E stacks run).
func deepWikiHandler(t *testing.T) *Handler {
	t.Helper()
	manifest, err := os.ReadFile("../../../../../elitea-subapp-host/internal/apps/deepwiki/descriptor.json")
	if err != nil {
		t.Fatalf("read the DeepWiki descriptor: %v", err)
	}
	handler := sealingHandler()
	handler.projections = []ToolkitTypeProjection{&providerHubProjection{
		manifests: stubManifests{manifests: []providerhub.AdmittedManifest{{
			ProviderID: "wikis", RevisionID: "1:wikis:3abf94af1bc823ce", Status: "inactive",
			Origin: "grpcs://elitea-deepwiki:9443", Manifest: manifest,
		}}},
		posture: facade.AdmissionRecord,
	}}
	return handler
}

// #3500 CI (DWIKI-010): a wiki toolkit is stored as `wikis`, while the
// provider hub projects its type as `wikis_Wikis`. Saving its settings (the
// wiki page's settings panel) must be judged against the projected schema,
// not refused as an unknown type; a credential under an undeclared field is
// still refused.
func TestAWikiToolkitStoredUnderItsAliasSaves(t *testing.T) {
	t.Parallel()
	handler := deepWikiHandler(t)
	settings := map[string]any{
		"repository": "acme/e2e-generated", "branch": "main", "llm_model": "gpt-4o-mini",
		"code_toolkit": float64(9010), "planner_type": "cluster",
	}
	for _, stored := range []string{"wikis", "deepwiki", "deepwiki_Deepwiki", "wikis_Wikis"} {
		sealed, mutations, failure := handler.sealToolkitSettings(context.Background(), stored, settings)
		if failure != nil || len(mutations) != 0 || sealed["repository"] != "acme/e2e-generated" {
			t.Fatalf("%s: failure=%+v mutations=%d sealed=%v", stored, failure, len(mutations), sealed)
		}
	}
	_, _, failure := handler.sealToolkitSettings(context.Background(), "wikis", map[string]any{
		"repository": "acme/x", "github_token": "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789",
	})
	if failure == nil || failure.status != 400 || failure.field != "github_token" {
		t.Fatalf("a plaintext credential under an alias: failure=%+v", failure)
	}
}

// The alias table is the one deepwiki admits for stored rows: a spelling the
// wiki routes accept is a spelling a save accepts.
func TestStoredProviderAliasesMatchTheAdmittedWikiTypes(t *testing.T) {
	t.Parallel()
	for _, stored := range deepwiki.AdmittedWikisToolkitTypes {
		if canonical, ok := storedProviderToolkitAliases[stored]; !ok && stored != "wikis_Wikis" {
			t.Errorf("%s is admitted by deepwiki but has no alias", stored)
		} else if ok && !slices.Contains(deepwiki.AdmittedWikisToolkitTypes, canonical) {
			t.Errorf("%s maps to %s, which deepwiki does not admit", stored, canonical)
		}
	}
	for stored := range storedProviderToolkitAliases {
		if !slices.Contains(deepwiki.AdmittedWikisToolkitTypes, stored) {
			t.Errorf("alias %s is not admitted by deepwiki", stored)
		}
	}
}
