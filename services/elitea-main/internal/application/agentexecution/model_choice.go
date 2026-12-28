package agentexecution

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// CatalogModelByName answers the model of the catalogue that the start of an
// agent version names with `model_name` and no `model_project_id`: the project's
// own first, then the public project's, and only a model the project may use.
// It is the lookup resolveCurrentAgentModel makes, for a caller that must know
// the answer before it starts anything.
func CatalogModelByName(
	catalog configurationapp.CurrentModelCatalogResponse,
	name string,
	projectID, publicProjectID objectids.ProjectID,
) (configurationapp.CurrentModelCatalogItem, bool) {
	return selectCurrentAgentModel(catalog.Items, name, objectids.ProjectID{}, false, projectID, publicProjectID)
}

// CatalogDefaultModel answers the model a version that names none runs on, or a
// version whose model is gone: the default the start falls back to (the
// project's or the platform's configured default, then the catalogue's default
// items). False means the start would refuse with model_unavailable.
func CatalogDefaultModel(
	catalog configurationapp.CurrentModelCatalogResponse,
	projectID, publicProjectID objectids.ProjectID,
) (configurationapp.CurrentModelCatalogItem, bool) {
	return fallbackTaskCatalogModel(catalog, projectID, publicProjectID)
}
