package configurations

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
)

type imageCatalogStub struct {
	response CurrentModelCatalogResponse
	err      error
	queries  []CurrentModelCatalogQuery
}

func (s *imageCatalogStub) Get(_ context.Context, query CurrentModelCatalogQuery) (CurrentModelCatalogResponse, error) {
	s.queries = append(s.queries, query)
	return s.response, s.err
}

func strPtr(value string) *string { return &value }

// Issue 4233: the project's image model is read from the catalogue the
// settings page reads, for the image section, with the shared models the
// project holds a grant for included, and is the default that catalogue names.
func TestProjectImageModelIsTheCataloguesDefaultForTheImageSection(t *testing.T) {
	t.Parallel()

	catalog := &imageCatalogStub{response: CurrentModelCatalogResponse{
		Items:            []CurrentModelCatalogItem{{Name: "team-images", ProjectID: objectids.ProjectIDFromTestNumber(7)}},
		DefaultModelName: strPtr(" team-images "),
	}}
	models, err := NewProjectImageModels(catalog, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	got, err := models.ProjectImageModel(context.Background(), objectids.ProjectIDFromTestNumber(7))
	if err != nil || got != "team-images" {
		t.Fatalf("model=%q err=%v, want team-images", got, err)
	}
	query := catalog.queries[0]
	if query.Section != CurrentModelSectionImageGeneration || query.ProjectID != objectids.ProjectIDFromTestNumber(7) ||
		query.PublicProjectID != objectids.ProjectIDFromTestNumber(1) || !query.IncludeShared {
		t.Errorf("query=%+v, want the image section of project 7 with shared models", query)
	}
}

func TestProjectImageModelIsEmptyWhenTheProjectHasNone(t *testing.T) {
	t.Parallel()

	for name, response := range map[string]CurrentModelCatalogResponse{
		"no items":   {},
		"no default": {Items: []CurrentModelCatalogItem{{Name: "x"}}},
	} {
		models, err := NewProjectImageModels(&imageCatalogStub{response: response}, objectids.ProjectIDFromTestNumber(1))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := models.ProjectImageModel(context.Background(), objectids.ProjectIDFromTestNumber(7)); err != nil || got != "" {
			t.Errorf("%s: model=%q err=%v, want none", name, got, err)
		}
	}
	var none *ProjectImageModels
	if got, err := none.ProjectImageModel(context.Background(), objectids.ProjectIDFromTestNumber(7)); err != nil || got != "" {
		t.Errorf("a nil resolver: model=%q err=%v, want none", got, err)
	}
	models, _ := NewProjectImageModels(&imageCatalogStub{err: errors.New("down")}, objectids.ProjectIDFromTestNumber(1))
	if _, err := models.ProjectImageModel(context.Background(), objectids.ProjectIDFromTestNumber(7)); err == nil {
		t.Error("a catalogue error must reach the caller, who decides what it means")
	}
	if _, err := NewProjectImageModels(nil, objectids.ProjectIDFromTestNumber(1)); err == nil {
		t.Error("the resolver needs a catalogue")
	}
}
