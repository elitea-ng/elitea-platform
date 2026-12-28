package configurations

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
)

// ProjectImageModels answers which image generation model one project runs the
// `image_generation` internal tool on (issue 4233).
//
// The deployment names one model for every project
// (ELITEA_IMAGE_GENERATION_MODEL). A project can also have an image model of
// its own, added to the project or shared by the platform and granted to it,
// and that is the model the project's Image Generation default names in
// Settings › AI configuration. This reads the same catalogue the settings page
// reads (CurrentModelCatalogService), so the project's own model, a shared
// model the project holds a grant for and the project's default among them
// are exactly what the picker shows, and a model the project cannot address
// is never named.
type ProjectImageModels struct {
	catalog         ProjectImageCatalog
	publicProjectID objectids.ProjectID
}

// ProjectImageCatalog is the model catalogue read the resolver needs
// (*CurrentModelCatalogService).
type ProjectImageCatalog interface {
	Get(context.Context, CurrentModelCatalogQuery) (CurrentModelCatalogResponse, error)
}

// NewProjectImageModels builds the resolver. publicProjectID is the platform's
// shared project.
func NewProjectImageModels(catalog ProjectImageCatalog, publicProjectID objectids.ProjectID) (*ProjectImageModels, error) {
	if catalog == nil || !publicProjectID.Valid() {
		return nil, errors.New("project image models need the model catalogue and the public project")
	}
	return &ProjectImageModels{catalog: catalog, publicProjectID: publicProjectID}, nil
}

// ProjectImageModel is the registry name of the image model the project
// runs, "" when the project has none. The name is the one the gateway
// addresses from the project: the project's default when it has one, else the
// platform default, else the first model of the catalogue.
func (m *ProjectImageModels) ProjectImageModel(ctx context.Context, projectID objectids.ProjectID) (string, error) {
	if m == nil || !projectID.Valid() {
		return "", nil
	}
	response, err := m.catalog.Get(ctx, CurrentModelCatalogQuery{
		Section:         CurrentModelSectionImageGeneration,
		ProjectID:       projectID,
		PublicProjectID: m.publicProjectID,
		IncludeShared:   true,
	})
	if err != nil {
		return "", err
	}
	if len(response.Items) == 0 || response.DefaultModelName == nil {
		return "", nil
	}
	return strings.TrimSpace(*response.DefaultModelName), nil
}
