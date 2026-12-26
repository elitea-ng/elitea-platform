package credentialadapters

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
)

func TestGovernedRegistryAddsOnlyTheReadOperationsOfAWaitForCI(t *testing.T) {
	registry, err := NewGovernedRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []credentialgrant.OperationID{GitHubChecksRead, GitHubAppChecksRead} {
		if !registry.Known(id) || registry.Class(id) != OperationRead {
			t.Fatalf("%s: known %v class %q", id, registry.Known(id), registry.Class(id))
		}
	}
	for _, d := range []AdapterDescriptor{GitHub(), GitHubApp()} {
		for _, spec := range d.Operations {
			if spec.Class != OperationRead {
				t.Fatalf("%s serves a %s operation", d.ProviderType, spec.Class)
			}
		}
	}
	if got := registry.MaterialKeys("github", credentialgrant.ClassStaticSecret); !slices.Equal(got, []string{"token"}) {
		t.Fatalf("github keys %v", got)
	}
	if got := registry.MaterialKeys("github_app", credentialgrant.ClassStaticSecret); !slices.Equal(got, []string{"app_id", "app_private_key"}) {
		t.Fatalf("github_app keys %v", got)
	}
}

func TestTheSharedCatalogueStaysWithoutGitHub(t *testing.T) {
	for _, d := range Builtin() {
		if d.ProviderType == "github" || d.ProviderType == "github_app" {
			t.Fatalf("%s is in Builtin, which the Rust tool mapping is tested against", d.ProviderType)
		}
	}
}
