package configurations

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"
)

func TestCurrentCRUDListPreservesCurrentAndPublicSharedSemantics(t *testing.T) {
	repository := &currentConfigurationRepositoryStub{
		counts: []int64{2, 1},
		lists: [][]CurrentConfiguration{
			{{ID: objectids.ConfigurationIDFromTestNumber(1), ProjectID: objectids.ProjectIDFromTestNumber(7), Shared: true}},
			{{ID: objectids.ConfigurationIDFromTestNumber(2), ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true}},
		},
	}
	service, err := NewCurrentCRUDService(repository)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.List(context.Background(), CurrentConfigurationListRequest{
		IDs:             []objectids.ConfigurationID{objectids.ConfigurationIDFromTestNumber(1), objectids.ConfigurationIDFromTestNumber(2), objectids.ConfigurationIDFromTestNumber(1)},
		ProjectID:       objectids.ProjectIDFromTestNumber(7),
		PublicProjectID: objectids.ProjectIDFromTestNumber(1),
		Types:           []string{"github", "pgvector"},
		Sections:        []string{"credentials", "vectorstorage"},
		Offset:          4,
		Limit:           25,
		IncludeShared:   true,
		SharedOffset:    3,
		SharedLimit:     10,
		Query:           "team",
		SortBy:          "elitea_title",
		SortOrder:       "ASC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Offset != 0 || result.Total != 2 || result.Shared == nil || result.Shared.Offset != 0 || result.Shared.Total != 1 {
		t.Fatalf("unexpected page result: %#v", result)
	}
	if len(repository.countFilters) != 2 || len(repository.listFilters) != 2 {
		t.Fatalf("repository calls: count=%d list=%d", len(repository.countFilters), len(repository.listFilters))
	}

	for _, filter := range append(repository.countFilters, repository.listFilters...) {
		if !reflect.DeepEqual(filter.IDs, []objectids.ConfigurationID{objectids.ConfigurationIDFromTestNumber(1), objectids.ConfigurationIDFromTestNumber(2)}) {
			t.Fatalf("IDs not forwarded: %v", filter.IDs)
		}
	}
	current := repository.listFilters[0]
	if current.ProjectID != objectids.ProjectIDFromTestNumber(7) || current.SharedOnly || current.LabelQuery != "team" || current.Offset != 0 {
		t.Fatalf("current filter = %#v", current)
	}
	shared := repository.listFilters[1]
	if shared.ProjectID != objectids.ProjectIDFromTestNumber(1) || !shared.SharedOnly || shared.LabelQuery != "" || shared.Offset != 0 {
		t.Fatalf("shared filter = %#v", shared)
	}
	if current.SortOrder != "asc" || shared.SortOrder != "asc" {
		t.Fatalf("sort order was not normalized: current=%q shared=%q", current.SortOrder, shared.SortOrder)
	}
	if !reflect.DeepEqual(current.Types, []string{"github", "pgvector"}) || !reflect.DeepEqual(shared.Sections, []string{"credentials", "vectorstorage"}) {
		t.Fatalf("repeated filters changed: current=%#v shared=%#v", current, shared)
	}
}

func TestCurrentCRUDListRequestsSharedOnlyWhenCurrentAllowsIt(t *testing.T) {
	tests := []struct {
		name            string
		request         CurrentConfigurationListRequest
		wantCountCalls  int
		wantShared      bool
		wantEmptyOffset int
	}{
		{
			name: "not requested",
			request: CurrentConfigurationListRequest{
				ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1), Offset: 99,
			},
			wantCountCalls: 1, wantEmptyOffset: 99,
		},
		{
			name: "already public project",
			request: CurrentConfigurationListRequest{
				ProjectID: objectids.ProjectIDFromTestNumber(1), PublicProjectID: objectids.ProjectIDFromTestNumber(1), IncludeShared: true,
			},
			wantCountCalls: 1,
		},
		{
			name: "separate public project",
			request: CurrentConfigurationListRequest{
				ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1), IncludeShared: true,
			},
			wantCountCalls: 2, wantShared: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repository := &currentConfigurationRepositoryStub{counts: make([]int64, test.wantCountCalls)}
			service, err := NewCurrentCRUDService(repository)
			if err != nil {
				t.Fatal(err)
			}
			result, err := service.List(context.Background(), test.request)
			if err != nil {
				t.Fatal(err)
			}
			if len(repository.countFilters) != test.wantCountCalls || (result.Shared != nil) != test.wantShared {
				t.Fatalf("calls=%d shared=%v", len(repository.countFilters), result.Shared != nil)
			}
			if result.Offset != test.wantEmptyOffset {
				t.Fatalf("empty offset=%d, want %d", result.Offset, test.wantEmptyOffset)
			}
			if result.Items == nil {
				t.Fatal("empty items must encode as [] rather than null")
			}
		})
	}
}

func TestNormalizeCurrentConfigurationListRequestBoundsAndFallbacks(t *testing.T) {
	request, err := normalizeCurrentConfigurationListRequest(CurrentConfigurationListRequest{
		ProjectID:       objectids.ProjectIDFromTestNumber(7),
		PublicProjectID: objectids.ProjectIDFromTestNumber(1),
		Offset:          -1,
		Limit:           MaxCurrentConfigurationListLimit + 1,
		SharedOffset:    -2,
		SharedLimit:     0,
		SortBy:          "not_a_column",
		SortOrder:       "anything_other_than_asc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.Offset != 0 || request.SharedOffset != 0 || request.Limit != MaxCurrentConfigurationListLimit || request.SharedLimit != DefaultCurrentConfigurationListLimit {
		t.Fatalf("pagination was not bounded: %#v", request)
	}
	if request.SortBy != "created_at" || request.SortOrder != "desc" {
		t.Fatalf("sort fallback differs from current behavior: %#v", request)
	}

	tooMany := make([]string, MaxCurrentConfigurationFilterValues+1)
	_, err = normalizeCurrentConfigurationListRequest(CurrentConfigurationListRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), Types: tooMany})
	if !errors.Is(err, ErrInvalidCurrentConfigurationRequest) {
		t.Fatalf("too many filters error = %v", err)
	}
}

func TestCurrentCRUDDelegatesRowOperationsWithoutOwningDeferredBehavior(t *testing.T) {
	repository := &currentConfigurationRepositoryStub{}
	service, err := NewCurrentCRUDService(repository)
	if err != nil {
		t.Fatal(err)
	}

	data := map[string]any{
		"token": "{{secret.github_token}}",
		"nested": map[string]any{
			"models": []any{map[string]any{"name": "first"}},
		},
	}
	created, err := service.Create(context.Background(), CurrentConfigurationCreate{
		ProjectID: objectids.ProjectIDFromTestNumber(7), EliteaTitle: "github", Data: data, Meta: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != objectids.ConfigurationIDFromTestNumber(11) || repository.createInput.EliteaTitle != "github" {
		t.Fatalf("create result=%#v input=%#v", created, repository.createInput)
	}
	data["token"] = "changed after call"
	if repository.createInput.Data["token"] != "{{secret.github_token}}" {
		t.Fatal("create input map aliases caller state")
	}
	data["nested"].(map[string]any)["models"].([]any)[0].(map[string]any)["name"] = "changed after call"
	storedNested := repository.createInput.Data["nested"].(map[string]any)
	storedModels := storedNested["models"].([]any)
	if storedModels[0].(map[string]any)["name"] != "first" {
		t.Fatal("create input nested JSON aliases caller state")
	}

	got, err := service.Get(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.ConfigurationIDFromTestNumber(11))
	if err != nil || got.ID != objectids.ConfigurationIDFromTestNumber(11) {
		t.Fatalf("get result=%#v err=%v", got, err)
	}
	updated, err := service.Replace(context.Background(), CurrentConfigurationReplace{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ConfigurationID: objectids.ConfigurationIDFromTestNumber(11), EliteaTitle: "github", Data: map[string]any{}, Meta: map[string]any{},
	})
	if err != nil || updated.ID != objectids.ConfigurationIDFromTestNumber(11) {
		t.Fatalf("replace result=%#v err=%v", updated, err)
	}
	if err := service.Delete(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.ConfigurationIDFromTestNumber(11)); err != nil {
		t.Fatal(err)
	}
	if repository.getProjectID != objectids.ProjectIDFromTestNumber(7) || repository.getConfigurationID != objectids.ConfigurationIDFromTestNumber(11) || repository.deleteProjectID != objectids.ProjectIDFromTestNumber(7) || repository.deleteConfigurationID != objectids.ConfigurationIDFromTestNumber(11) {
		t.Fatalf("row identity was not preserved: %#v", repository)
	}
}

type currentConfigurationRepositoryStub struct {
	counts []int64
	lists  [][]CurrentConfiguration

	countFilters []CurrentConfigurationListFilter
	listFilters  []CurrentConfigurationListFilter

	getProjectID          objectids.ProjectID
	getConfigurationID    objectids.ConfigurationID
	createInput           CurrentConfigurationCreate
	replaceInput          CurrentConfigurationReplace
	deleteProjectID       objectids.ProjectID
	deleteConfigurationID objectids.ConfigurationID
}

func (s *currentConfigurationRepositoryStub) Count(_ context.Context, filter CurrentConfigurationListFilter) (int64, error) {
	s.countFilters = append(s.countFilters, filter)
	index := len(s.countFilters) - 1
	if index < len(s.counts) {
		return s.counts[index], nil
	}
	return 0, nil
}

func (s *currentConfigurationRepositoryStub) List(_ context.Context, filter CurrentConfigurationListFilter) ([]CurrentConfiguration, error) {
	s.listFilters = append(s.listFilters, filter)
	index := len(s.listFilters) - 1
	if index < len(s.lists) {
		return s.lists[index], nil
	}
	return nil, nil
}

func (s *currentConfigurationRepositoryStub) Get(_ context.Context, projectID objectids.ProjectID, configurationID objectids.ConfigurationID) (CurrentConfiguration, error) {
	s.getProjectID = projectID
	s.getConfigurationID = configurationID
	return CurrentConfiguration{ID: configurationID, ProjectID: projectID}, nil
}

func (s *currentConfigurationRepositoryStub) Create(_ context.Context, input CurrentConfigurationCreate) (CurrentConfiguration, error) {
	s.createInput = input
	return CurrentConfiguration{ID: objectids.ConfigurationIDFromTestNumber(11), ProjectID: input.ProjectID, EliteaTitle: input.EliteaTitle}, nil
}

func (s *currentConfigurationRepositoryStub) Replace(_ context.Context, input CurrentConfigurationReplace) (CurrentConfiguration, error) {
	s.replaceInput = input
	return CurrentConfiguration{ID: input.ConfigurationID, ProjectID: input.ProjectID, EliteaTitle: input.EliteaTitle}, nil
}

func (s *currentConfigurationRepositoryStub) Delete(_ context.Context, projectID objectids.ProjectID, configurationID objectids.ConfigurationID) error {
	s.deleteProjectID = projectID
	s.deleteConfigurationID = configurationID
	return nil
}

// TestCurrentCRUDListCarriesTheViewerOntoTheProjectPageOnly is the service
// half of #922. The project page is the one page that can hold another
// member's unshared row, so it is the page that takes the viewer; the public
// shared page is `shared = true` by construction and must stay unrestricted,
// or a viewer id would start narrowing rows the whole platform publishes.
func TestCurrentCRUDListCarriesTheViewerOntoTheProjectPageOnly(t *testing.T) {
	viewer := objectids.UserIDFromTestNumber(11)
	repository := &currentConfigurationRepositoryStub{counts: []int64{0, 0}}
	service, err := NewCurrentCRUDService(repository)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.List(context.Background(), CurrentConfigurationListRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1), IncludeShared: true, ViewerID: &viewer,
	}); err != nil {
		t.Fatal(err)
	}
	if len(repository.listFilters) != 2 {
		t.Fatalf("list calls = %d, want 2", len(repository.listFilters))
	}
	current, shared := repository.listFilters[0], repository.listFilters[1]
	if current.ViewerID == nil || *current.ViewerID != viewer {
		t.Fatalf("project page viewer = %v, want %s", current.ViewerID, viewer)
	}
	if shared.ViewerID != nil {
		t.Fatalf("public shared page carried a viewer: %v", *shared.ViewerID)
	}
	if repository.countFilters[0].ViewerID == nil || *repository.countFilters[0].ViewerID != viewer {
		t.Fatalf("the count must see the same viewer as the page: %v", repository.countFilters[0].ViewerID)
	}

	// A caller with no user identity keeps the unrestricted page.
	anonymous := &currentConfigurationRepositoryStub{counts: []int64{0}}
	anonymousService, err := NewCurrentCRUDService(anonymous)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := anonymousService.List(context.Background(), CurrentConfigurationListRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1),
	}); err != nil {
		t.Fatal(err)
	}
	if anonymous.listFilters[0].ViewerID != nil {
		t.Fatalf("an absent viewer must not become a filter: %v", *anonymous.listFilters[0].ViewerID)
	}
}
