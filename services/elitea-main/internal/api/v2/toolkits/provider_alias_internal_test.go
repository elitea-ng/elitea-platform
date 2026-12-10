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

// deepWikiDescriptor is the real DeepWiki descriptor the registrar posts.
func deepWikiDescriptor(t *testing.T) []byte {
	t.Helper()
	manifest, err := os.ReadFile("../../../../../elitea-subapp-host/internal/apps/deepwiki/descriptor.json")
	if err != nil {
		t.Fatalf("read the DeepWiki descriptor: %v", err)
	}
	return manifest
}

// wikiHandlerFor is a handler whose provider hub governs `wikis` with the
// given revisions (none: the provider was never admitted) under a posture.
func wikiHandlerFor(posture facade.AdmissionPosture, revisions ...providerhub.AdmittedManifest) *Handler {
	handler := sealingHandler()
	handler.projections = []ToolkitTypeProjection{&providerHubProjection{
		manifests: stubManifests{manifests: revisions},
		posture:   posture,
	}}
	return handler
}

func wikiRevision(status string, manifest []byte) providerhub.AdmittedManifest {
	return providerhub.AdmittedManifest{
		ProviderID: "wikis", RevisionID: "1:wikis:3abf94af1bc823ce", Status: status,
		Origin: "grpcs://elitea-deepwiki:9443", Manifest: manifest,
	}
}

// deepWikiHandler is the registrar's own record: the real descriptor,
// status inactive, posture record (what the standalone and E2E stacks run).
func deepWikiHandler(t *testing.T) *Handler {
	t.Helper()
	return wikiHandlerFor(facade.AdmissionRecord, wikiRevision("inactive", deepWikiDescriptor(t)))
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

// Every admission state the wiki provider can be in. Projected (active under
// either posture, inactive under record): the settings are judged against the
// descriptor's schema. Not projected (revoked; inactive under enforce;
// re-admitted with a descriptor that lists no toolkit, as DWIKI-013b leaves
// the deepwiki-stack; never admitted): the stored toolkit stays editable,
// because admission gates its use rather than its row. In every state a
// plaintext credential is refused, naming the field.
func TestAWikiToolkitSavesInEveryAdmissionState(t *testing.T) {
	t.Parallel()
	descriptor := deepWikiDescriptor(t)
	readmitted := []byte(`{"name":"wikis","readmitted_by":"DWIKI-013b","at":"2026-12-10T18:55:00Z"}`)
	cases := map[string]*Handler{
		"active, enforce":          wikiHandlerFor(facade.AdmissionEnforce, wikiRevision("active", descriptor)),
		"active, record":           wikiHandlerFor(facade.AdmissionRecord, wikiRevision("active", descriptor)),
		"inactive, record":         wikiHandlerFor(facade.AdmissionRecord, wikiRevision("inactive", descriptor)),
		"inactive, enforce":        wikiHandlerFor(facade.AdmissionEnforce, wikiRevision("inactive", descriptor)),
		"revoked, record":          wikiHandlerFor(facade.AdmissionRecord, wikiRevision("revoked", descriptor)),
		"re-admitted, no toolkits": wikiHandlerFor(facade.AdmissionRecord, wikiRevision("inactive", readmitted)),
		"never admitted":           wikiHandlerFor(facade.AdmissionRecord),
	}
	settings := map[string]any{
		"repository": "acme/e2e-generated", "branch": "main", "llm_model": "gpt-4o-mini",
		"code_toolkit": float64(9010), "planner_type": "cluster",
	}
	credential := map[string]any{"repository": "acme/x", "github_token": "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"}
	for name, handler := range cases {
		for _, stored := range []string{"wikis", "deepwiki", "deepwiki_Deepwiki", "wikis_Wikis"} {
			sealed, mutations, failure := handler.sealToolkitSettings(context.Background(), stored, settings)
			if failure != nil || len(mutations) != 0 || sealed["repository"] != "acme/e2e-generated" {
				t.Errorf("%s, %s: failure=%+v mutations=%d sealed=%v", name, stored, failure, len(mutations), sealed)
			}
			_, _, failure = handler.sealToolkitSettings(context.Background(), stored, credential)
			if failure == nil || failure.status != 400 || failure.field != "github_token" {
				t.Errorf("%s, %s: a plaintext credential: failure=%+v", name, stored, failure)
			}
		}
	}
}

// The fallback is the platform's own wiki spellings only: any other type the
// deployment does not describe is still refused as unknown.
func TestAnUndescribedTypeIsStillUnknownBesideTheWikiFallback(t *testing.T) {
	t.Parallel()
	handler := wikiHandlerFor(facade.AdmissionRecord)
	_, _, failure := handler.sealToolkitSettings(context.Background(), "wikis_Other", map[string]any{"repository": "acme/x"})
	if failure == nil || failure.status != 400 || failure.message != errUnknownToolkitType {
		t.Fatalf("an undescribed type: failure=%+v", failure)
	}
}
