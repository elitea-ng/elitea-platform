package agentexecution

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

func TestTheCatalogChoiceIsTheOneTheStartMakes(t *testing.T) {
	project, public := objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2)
	name := "platform-model"
	catalog := configurationapp.CurrentModelCatalogResponse{
		Items:                 []configurationapp.CurrentModelCatalogItem{{Name: name, ProjectID: public, Shared: true}},
		DefaultModelName:      &name,
		DefaultModelProjectID: &public,
	}
	if item, ok := CatalogDefaultModel(catalog, project, public); !ok || item.Name != name {
		t.Fatalf("the platform default was not found: %v %v", item, ok)
	}
	if _, ok := CatalogModelByName(catalog, name, project, public); !ok {
		t.Fatal("a shared platform model is not found by name")
	}
	if _, ok := CatalogModelByName(catalog, "retired", project, public); ok {
		t.Fatal("a model that is not in the catalogue was found")
	}
	if _, ok := CatalogModelByName(catalog, "", project, public); ok {
		t.Fatal("an empty name was found")
	}
	// A model the public project does not share is not the project's to use.
	catalog.Items[0].Shared = false
	if _, ok := CatalogModelByName(catalog, name, project, public); ok {
		t.Fatal("an unshared model of another project was found")
	}
	if _, ok := CatalogDefaultModel(configurationapp.CurrentModelCatalogResponse{}, project, public); ok {
		t.Fatal("an empty catalogue has a default")
	}
}
