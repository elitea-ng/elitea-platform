package toolkits

// #3982: provider (projected) toolkit types meet the worker-capability verdict.
//
// The gap this pins: the projected half of the catalogue was merged AFTER the
// built-in half got its verdict, so DeepWiki's and Inventory's agent toolkits
// were offered as healthy while the Rust worker skipped them. These tests drive
// the SHIPPED descriptors through the real projection and the real handler,
// with a capability that answers from an allow list the way the Rust snapshot
// does, so adding a type to the list is the whole change that lifts the mark.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/facade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhub"
)

// allowListCapability answers like the Rust worker's snapshot: a type is
// supported only when it is listed.
type allowListCapability struct{ supported []string }

func (c allowListCapability) SupportsToolkitType(toolkitType, _ string) (bool, string) {
	if slices.Contains(c.supported, toolkitType) {
		return true, ""
	}
	return false, "This deployment's agent worker does not support the " + toolkitType + " toolkit."
}

// shippedProviderProjection projects the two descriptors this repository ships.
func shippedProviderProjection(t *testing.T) *providerHubProjection {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..", "..", "elitea-subapp-host", "internal", "apps")
	manifests := make([]providerhub.AdmittedManifest, 0, 2)
	for _, app := range []string{"deepwiki", "inventory"} {
		manifest, err := os.ReadFile(filepath.Join(root, app, "descriptor.json"))
		if err != nil {
			t.Fatalf("read the shipped %s descriptor: %v", app, err)
		}
		manifests = append(manifests, providerhub.AdmittedManifest{
			ProviderID: app, Status: "active", Origin: "https://" + app + ".example", Manifest: manifest,
		})
	}
	return &providerHubProjection{manifests: stubManifests{manifests: manifests}, posture: facade.AdmissionRecord}
}

func serveCatalogue(t *testing.T, handler *Handler) map[string]map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ListTypeSchemas(response, httptest.NewRequest(http.MethodGet, "/toolkits/prompt_lib/00000000-0000-0000-0000-000000000001", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d: %s", response.Code, response.Body.String())
	}
	var body map[string]map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the catalogue: %v", err)
	}
	return body
}

// agentProviderTypes are the provider toolkits agents and chats attach.
var agentProviderTypes = []string{"wikis_query", "wiki_query", "inventory_search"}

func TestProviderToolkitTypesMeetTheWorkerVerdict(t *testing.T) {
	cases := []struct {
		name            string
		supported       []string
		wantUnavailable map[string]bool
	}{
		{
			name:      "absent from the worker capability means unavailable",
			supported: []string{"github"},
			wantUnavailable: map[string]bool{
				"wikis_query": true, "wiki_query": true, "inventory_search": true,
			},
		},
		{
			name:      "listed in the worker capability means available",
			supported: []string{"github", "inventory_search", "wiki_query", "wikis_query"},
			wantUnavailable: map[string]bool{
				"wikis_query": false, "wiki_query": false, "inventory_search": false,
			},
		},
		{
			name:      "the verdict is per type",
			supported: []string{"wikis_query"},
			wantUnavailable: map[string]bool{
				"wikis_query": false, "wiki_query": true, "inventory_search": true,
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			handler := NewHandlerWithRepo(nil,
				WithToolkitTypeProjections(shippedProviderProjection(t)),
				WithWorkerCapability(allowListCapability{supported: testCase.supported}),
			)
			catalogue := serveCatalogue(t, handler)
			for _, toolkitType := range agentProviderTypes {
				schema, found := catalogue[toolkitType]
				if !found {
					t.Fatalf("the catalogue does not serve %s", toolkitType)
				}
				metadata, _ := schema[metadataKey].(map[string]any)
				unavailable, _ := metadata[metadataUnavailableKey].(bool)
				hidden, _ := metadata[metadataHiddenKey].(bool)
				reason, _ := metadata[metadataUnavailableReason].(string)
				want := testCase.wantUnavailable[toolkitType]
				if unavailable != want || hidden != want {
					t.Errorf("%s: unavailable=%v hidden=%v, want %v", toolkitType, unavailable, hidden, want)
				}
				if want && reason == "" {
					t.Errorf("%s is unavailable with no reason", toolkitType)
				}
				if !want && reason != "" {
					t.Errorf("%s is available but carries a reason %q", toolkitType, reason)
				}
			}
		})
	}
}

// The DeepWiki and Inventory APPS are not gated: they never go through the
// worker, and hiding them would take their create tiles away.
func TestProviderApplicationTypesAreNotGated(t *testing.T) {
	handler := NewHandlerWithRepo(nil,
		WithToolkitTypeProjections(shippedProviderProjection(t)),
		WithWorkerCapability(allowListCapability{supported: []string{"github"}}),
	)
	catalogue := serveCatalogue(t, handler)
	applications := 0
	for toolkitType, schema := range catalogue {
		metadata, _ := schema[metadataKey].(map[string]any)
		if _, provided := metadata[providerNameMetadataKey]; !provided {
			continue
		}
		if application, _ := metadata["application"].(bool); !application {
			continue
		}
		applications++
		if unavailable, _ := metadata[metadataUnavailableKey].(bool); unavailable {
			t.Errorf("the application type %s is marked unavailable", toolkitType)
		}
	}
	if applications == 0 {
		t.Fatal("the shipped descriptors projected no application type; the test proves nothing")
	}
}

// A deployment that states no worker keeps today's rule for a type no worker
// list names: offered.
func TestProviderToolkitTypesWithoutAWorkerCapabilityAreOffered(t *testing.T) {
	handler := NewHandlerWithRepo(nil, WithToolkitTypeProjections(shippedProviderProjection(t)))
	catalogue := serveCatalogue(t, handler)
	for _, toolkitType := range agentProviderTypes {
		metadata, _ := catalogue[toolkitType][metadataKey].(map[string]any)
		if unavailable, _ := metadata[metadataUnavailableKey].(bool); unavailable {
			t.Errorf("%s is unavailable with no worker capability stated", toolkitType)
		}
	}
}

// The gate is not a list of DeepWiki and Inventory names: the agent worker has
// no route to ANY provider (the bridge, #3992, is the first), so every
// agent-facing provider toolkit is skipped the same way and is marked the same
// way, until the capability snapshot lists it.
func TestAnyProviderAgentToolkitMeetsTheWorkerVerdict(t *testing.T) {
	projection := &providerHubProjection{
		manifests: stubManifests{manifests: []providerhub.AdmittedManifest{
			manifestOf(t, "active", oneToolkitDescriptor("acme", "search", nil)),
		}},
		posture: facade.AdmissionRecord,
	}
	for _, testCase := range []struct {
		supported       []string
		wantUnavailable bool
	}{
		{supported: []string{"github"}, wantUnavailable: true},
		{supported: []string{"acme_search", "github"}, wantUnavailable: false},
	} {
		handler := NewHandlerWithRepo(nil,
			WithToolkitTypeProjections(projection),
			WithWorkerCapability(allowListCapability{supported: testCase.supported}),
		)
		metadata, _ := serveCatalogue(t, handler)["acme_search"][metadataKey].(map[string]any)
		if unavailable, _ := metadata[metadataUnavailableKey].(bool); unavailable != testCase.wantUnavailable {
			t.Errorf("supported=%v: acme_search unavailable=%v, want %v", testCase.supported, unavailable, testCase.wantUnavailable)
		}
	}
}
