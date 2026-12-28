package configurations

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCurrentDeletedLLMReferenceEffectSkipsRepairWhileBareNameRemainsAvailable(t *testing.T) {
	projects := &currentDeletedLLMProjectsStub{}
	catalog := &currentDeletedLLMCatalogStub{responses: map[objectids.ProjectID]CurrentModelCatalogResponse{
		objectids.ProjectIDFromTestNumber(7): {
			Items: []CurrentModelCatalogItem{{Name: "deleted-model", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true}},
		},
	}}
	applications := &currentDeletedLLMApplicationsStub{}
	effect := currentDeletedLLMReferenceEffectForTest(t, projects, catalog, applications, objectids.ProjectIDFromTestNumber(1))

	if err := effect.RepairCurrentDeletedLLMReferences(context.Background(), currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(7))); err != nil {
		t.Fatalf("RepairCurrentDeletedLLMReferences() error = %v", err)
	}
	if projects.calls != 0 {
		t.Fatalf("active-project list calls = %d", projects.calls)
	}
	if got := applications.callSnapshot(); len(got) != 0 {
		t.Fatalf("application replacements = %#v", got)
	}
}

func TestCurrentDeletedLLMReferenceEffectReplacesWithCurrentCatalogDefault(t *testing.T) {
	projects := &currentDeletedLLMProjectsStub{}
	defaultName := "fallback-model"
	defaultProjectID := objectids.ProjectIDFromTestNumber(1)
	catalog := &currentDeletedLLMCatalogStub{responses: map[objectids.ProjectID]CurrentModelCatalogResponse{
		objectids.ProjectIDFromTestNumber(7): {
			Items:                 []CurrentModelCatalogItem{{Name: defaultName, ProjectID: defaultProjectID}},
			DefaultModelName:      &defaultName,
			DefaultModelProjectID: &defaultProjectID,
		},
	}}
	applications := &currentDeletedLLMApplicationsStub{updated: 3}
	effect := currentDeletedLLMReferenceEffectForTest(t, projects, catalog, applications, objectids.ProjectIDFromTestNumber(1))

	if err := effect.RepairCurrentDeletedLLMReferences(context.Background(), currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(7))); err != nil {
		t.Fatalf("RepairCurrentDeletedLLMReferences() error = %v", err)
	}
	calls := applications.callSnapshot()
	if len(calls) != 1 || calls[0] != (CurrentDeletedLLMReferenceReplacement{
		ProjectID:             objectids.ProjectIDFromTestNumber(7),
		DeletedModelName:      "deleted-model",
		DefaultModelName:      defaultName,
		DefaultModelProjectID: defaultProjectID,
		MaxRows:               MaxCurrentDeletedLLMApplicationVersions,
	}) {
		t.Fatalf("application replacements = %#v", calls)
	}
}

func TestCurrentDeletedLLMReferenceEffectPublicDeleteFansOutWithBoundedConcurrency(t *testing.T) {
	projectIDs := []objectids.ProjectID{objectids.ProjectIDFromTestNumber(10), objectids.ProjectIDFromTestNumber(9), objectids.ProjectIDFromTestNumber(8), objectids.ProjectIDFromTestNumber(7), objectids.ProjectIDFromTestNumber(6), objectids.ProjectIDFromTestNumber(5), objectids.ProjectIDFromTestNumber(4), objectids.ProjectIDFromTestNumber(3), objectids.ProjectIDFromTestNumber(2), objectids.ProjectIDFromTestNumber(2)}
	projects := &currentDeletedLLMProjectsStub{ids: projectIDs}
	defaultName := "fallback-model"
	defaultProjectID := objectids.ProjectIDFromTestNumber(1)
	catalog := &currentDeletedLLMCatalogStub{
		fallback: CurrentModelCatalogResponse{
			Items:                 []CurrentModelCatalogItem{{Name: defaultName, ProjectID: defaultProjectID}},
			DefaultModelName:      &defaultName,
			DefaultModelProjectID: &defaultProjectID,
		},
		entered: make(chan objectids.ProjectID, len(projectIDs)+1),
		release: make(chan struct{}),
	}
	applications := &currentDeletedLLMApplicationsStub{}
	effect := currentDeletedLLMReferenceEffectForTest(t, projects, catalog, applications, objectids.ProjectIDFromTestNumber(1))

	done := make(chan error, 1)
	go func() {
		done <- effect.RepairCurrentDeletedLLMReferences(context.Background(), currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(1)))
	}()

	for index := 0; index < MaxCurrentDeletedLLMConcurrency; index++ {
		select {
		case <-catalog.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for bounded workers")
		}
	}
	select {
	case projectID := <-catalog.entered:
		t.Fatalf("project %s started above concurrency bound", projectID)
	default:
	}
	close(catalog.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RepairCurrentDeletedLLMReferences() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for public-project repair")
	}

	if projects.maxRows != MaxCurrentDeletedLLMProjects+1 {
		t.Fatalf("active-project max rows = %d", projects.maxRows)
	}
	if catalog.maxConcurrencySnapshot() > MaxCurrentDeletedLLMConcurrency {
		t.Fatalf("max concurrency = %d", catalog.maxConcurrencySnapshot())
	}
	queries := catalog.querySnapshot()
	if len(queries) != 10 {
		t.Fatalf("catalog query count = %d, queries = %#v", len(queries), queries)
	}
	for _, query := range queries {
		if query.Section != CurrentModelSectionLLM || query.PublicProjectID != objectids.ProjectIDFromTestNumber(1) || !query.IncludeShared {
			t.Fatalf("catalog query = %#v", query)
		}
	}
	calls := applications.callSnapshot()
	if len(calls) != 10 {
		t.Fatalf("application replacement count = %d, calls = %#v", len(calls), calls)
	}
	seen := make(map[objectids.ProjectID]struct{}, len(calls))
	for _, call := range calls {
		seen[call.ProjectID] = struct{}{}
	}
	for number := uint64(1); number <= 10; number++ {
		projectID := objectids.ProjectIDFromTestNumber(number)
		if _, ok := seen[projectID]; !ok {
			t.Fatalf("project %s was not repaired: %#v", projectID, calls)
		}
	}
}

func TestCurrentDeletedLLMReferenceEffectFailsSafelyWhenNoDefaultExists(t *testing.T) {
	projects := &currentDeletedLLMProjectsStub{}
	catalog := &currentDeletedLLMCatalogStub{responses: map[objectids.ProjectID]CurrentModelCatalogResponse{
		objectids.ProjectIDFromTestNumber(7): {Items: []CurrentModelCatalogItem{}},
	}}
	applications := &currentDeletedLLMApplicationsStub{}
	effect := currentDeletedLLMReferenceEffectForTest(t, projects, catalog, applications, objectids.ProjectIDFromTestNumber(1))

	err := effect.RepairCurrentDeletedLLMReferences(context.Background(), currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(7)))
	if !errors.Is(err, ErrCurrentDeletedLLMDefaultUnavailable) {
		t.Fatalf("missing-default error = %v", err)
	}
	if got := applications.callSnapshot(); len(got) != 0 {
		t.Fatalf("application replacements = %#v", got)
	}
}

func TestCurrentDeletedLLMReferenceEffectEnforcesProjectAndApplicationBounds(t *testing.T) {
	t.Run("projects", func(t *testing.T) {
		projects := &currentDeletedLLMProjectsStub{
			ids: make([]objectids.ProjectID, MaxCurrentDeletedLLMProjects+1),
		}
		effect := currentDeletedLLMReferenceEffectForTest(
			t,
			projects,
			&currentDeletedLLMCatalogStub{},
			&currentDeletedLLMApplicationsStub{},
			objectids.ProjectIDFromTestNumber(1),
		)
		err := effect.RepairCurrentDeletedLLMReferences(context.Background(), currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(1)))
		if !errors.Is(err, ErrCurrentConfigurationLifecycleInternalLimit) {
			t.Fatalf("project overflow error = %v", err)
		}
	})

	t.Run("application versions", func(t *testing.T) {
		defaultName := "fallback"
		defaultProjectID := objectids.ProjectIDFromTestNumber(1)
		effect := currentDeletedLLMReferenceEffectForTest(
			t,
			&currentDeletedLLMProjectsStub{},
			&currentDeletedLLMCatalogStub{fallback: CurrentModelCatalogResponse{
				Items:                 []CurrentModelCatalogItem{{Name: defaultName, ProjectID: defaultProjectID}},
				DefaultModelName:      &defaultName,
				DefaultModelProjectID: &defaultProjectID,
			}},
			&currentDeletedLLMApplicationsStub{updated: MaxCurrentDeletedLLMApplicationVersions + 1},
			objectids.ProjectIDFromTestNumber(1),
		)
		err := effect.RepairCurrentDeletedLLMReferences(context.Background(), currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(7)))
		if !errors.Is(err, ErrCurrentConfigurationLifecycleInternalLimit) {
			t.Fatalf("application overflow error = %v", err)
		}
	})
}

func TestCurrentDeletedLLMReferenceEffectRedactsDependenciesAndPreservesCancellation(t *testing.T) {
	projects := &currentDeletedLLMProjectsStub{}
	catalog := &currentDeletedLLMCatalogStub{errors: map[objectids.ProjectID]error{
		objectids.ProjectIDFromTestNumber(7): errors.New("catalog token=must-not-leak"),
	}}
	effect := currentDeletedLLMReferenceEffectForTest(
		t,
		projects,
		catalog,
		&currentDeletedLLMApplicationsStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	err := effect.RepairCurrentDeletedLLMReferences(context.Background(), currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(7)))
	if !errors.Is(err, ErrCurrentConfigurationLifecycleInternalUnavailable) || strings.Contains(err.Error(), "must-not-leak") {
		t.Fatalf("dependency error = %v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err = effect.RepairCurrentDeletedLLMReferences(cancelled, currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(7)))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
}

func TestCurrentDeletedLLMReferenceEffectRejectsInvalidDependenciesAndEffect(t *testing.T) {
	catalog := &currentDeletedLLMCatalogStub{}
	applications := &currentDeletedLLMApplicationsStub{}
	projects := &currentDeletedLLMProjectsStub{}
	constructors := []func() error{
		func() error {
			_, err := NewCurrentDeletedLLMReferenceEffect(nil, catalog, applications, objectids.ProjectIDFromTestNumber(1))
			return err
		},
		func() error {
			_, err := NewCurrentDeletedLLMReferenceEffect(projects, nil, applications, objectids.ProjectIDFromTestNumber(1))
			return err
		},
		func() error {
			_, err := NewCurrentDeletedLLMReferenceEffect(projects, catalog, nil, objectids.ProjectIDFromTestNumber(1))
			return err
		},
		func() error {
			_, err := NewCurrentDeletedLLMReferenceEffect(projects, catalog, applications, objectids.ProjectIDFromTestNumber(0))
			return err
		},
	}
	for index, constructor := range constructors {
		if err := constructor(); !errors.Is(err, ErrInvalidCurrentConfigurationLifecycleInternalEffect) {
			t.Fatalf("constructor %d error = %v", index, err)
		}
	}

	effect := currentDeletedLLMReferenceEffectForTest(t, projects, catalog, applications, objectids.ProjectIDFromTestNumber(1))
	invalid := currentDeletedLLMTestEffect(objectids.ProjectIDFromTestNumber(7))
	invalid.ModelName = ""
	if err := effect.RepairCurrentDeletedLLMReferences(context.Background(), invalid); !errors.Is(err, ErrInvalidCurrentConfigurationLifecycleInternalEffect) {
		t.Fatalf("invalid effect error = %v", err)
	}
}

func currentDeletedLLMReferenceEffectForTest(
	t *testing.T,
	projects CurrentDeletedLLMProjectRepository,
	catalog CurrentDeletedLLMModelCatalog,
	applications CurrentDeletedLLMApplicationRepository,
	publicProjectID objectids.ProjectID,
) *CurrentDeletedLLMReferenceEffect {
	t.Helper()
	effect, err := NewCurrentDeletedLLMReferenceEffect(projects, catalog, applications, publicProjectID)
	if err != nil {
		t.Fatalf("NewCurrentDeletedLLMReferenceEffect() error = %v", err)
	}
	return effect
}

func currentDeletedLLMTestEffect(projectID objectids.ProjectID) CurrentDeletedLLMEffect {
	return CurrentDeletedLLMEffect{
		EffectID:  "event-1:dependents:deleted-llm",
		EventID:   "event-1",
		Revision:  4,
		ProjectID: projectID,
		ModelName: "deleted-model",
	}
}

type currentDeletedLLMProjectsStub struct {
	ids     []objectids.ProjectID
	err     error
	calls   int
	maxRows int
}

func (s *currentDeletedLLMProjectsStub) ListActiveCurrentProjectIDs(
	_ context.Context,
	maxRows int,
) ([]objectids.ProjectID, error) {
	s.calls++
	s.maxRows = maxRows
	return append([]objectids.ProjectID(nil), s.ids...), s.err
}

type currentDeletedLLMCatalogStub struct {
	mu            sync.Mutex
	responses     map[objectids.ProjectID]CurrentModelCatalogResponse
	errors        map[objectids.ProjectID]error
	fallback      CurrentModelCatalogResponse
	queries       []CurrentModelCatalogQuery
	entered       chan objectids.ProjectID
	release       chan struct{}
	active        int
	maxConcurrent int
}

func (s *currentDeletedLLMCatalogStub) Get(
	ctx context.Context,
	query CurrentModelCatalogQuery,
) (CurrentModelCatalogResponse, error) {
	s.mu.Lock()
	s.queries = append(s.queries, query)
	s.active++
	if s.active > s.maxConcurrent {
		s.maxConcurrent = s.active
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()

	if s.entered != nil {
		select {
		case s.entered <- query.ProjectID:
		case <-ctx.Done():
			return CurrentModelCatalogResponse{}, ctx.Err()
		}
	}
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			return CurrentModelCatalogResponse{}, ctx.Err()
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.errors[query.ProjectID]; err != nil {
		return CurrentModelCatalogResponse{}, err
	}
	if response, ok := s.responses[query.ProjectID]; ok {
		return response, nil
	}
	return s.fallback, nil
}

func (s *currentDeletedLLMCatalogStub) maxConcurrencySnapshot() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxConcurrent
}

func (s *currentDeletedLLMCatalogStub) querySnapshot() []CurrentModelCatalogQuery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]CurrentModelCatalogQuery(nil), s.queries...)
}

type currentDeletedLLMApplicationsStub struct {
	mu      sync.Mutex
	calls   []CurrentDeletedLLMReferenceReplacement
	updated int
	err     error
}

func (s *currentDeletedLLMApplicationsStub) ReplaceCurrentDeletedLLMApplicationReferences(
	_ context.Context,
	replacement CurrentDeletedLLMReferenceReplacement,
) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, replacement)
	return s.updated, s.err
}

func (s *currentDeletedLLMApplicationsStub) callSnapshot() []CurrentDeletedLLMReferenceReplacement {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]CurrentDeletedLLMReferenceReplacement(nil), s.calls...)
}

var _ CurrentDeletedLLMProjectRepository = (*currentDeletedLLMProjectsStub)(nil)
var _ CurrentDeletedLLMModelCatalog = (*currentDeletedLLMCatalogStub)(nil)
var _ CurrentDeletedLLMApplicationRepository = (*currentDeletedLLMApplicationsStub)(nil)
