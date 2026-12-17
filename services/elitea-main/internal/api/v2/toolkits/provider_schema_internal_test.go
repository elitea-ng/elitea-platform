package toolkits

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/facade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhub"
)

func TestProviderToolkitTypePropertiesFollowTheCatalogueProjection(t *testing.T) {
	manifests := []providerhub.AdmittedManifest{
		manifestOf(t, "inactive", oneToolkitDescriptor("alpha", "Alpha", nil)),
		manifestOf(t, "revoked", oneToolkitDescriptor("gamma", "Gamma", nil)),
	}
	recorded := &providerHubProjection{manifests: stubManifests{manifests: manifests}, posture: facade.AdmissionRecord}

	properties, found, err := projectedProperties(context.Background(), recorded, "alpha_Alpha")
	if err != nil || !found {
		t.Fatalf("an admitted provider's type must resolve: found=%v err=%v", found, err)
	}
	if _, ok := properties["selected_tools"]; !ok {
		t.Errorf("the run must see the same properties the catalogue serves: %v", properties)
	}

	// A revoked provider's type is not projected, so a run cannot resolve it.
	if _, found, _ := projectedProperties(context.Background(), recorded, "gamma_Gamma"); found {
		t.Error("a revoked provider's type must not resolve")
	}
	// Under enforce an inactive provider is not projected either.
	enforced := &providerHubProjection{manifests: stubManifests{manifests: manifests}, posture: facade.AdmissionEnforce}
	if _, found, _ := projectedProperties(context.Background(), enforced, "alpha_Alpha"); found {
		t.Error("under enforce an inactive provider's type must not resolve")
	}
	// No pool: the plane is absent, nothing resolves, and that is not an error.
	if _, found, err := ProviderToolkitTypeProperties(context.Background(), nil, "alpha_Alpha"); found || err != nil {
		t.Errorf("no pool: found=%v err=%v", found, err)
	}
}
