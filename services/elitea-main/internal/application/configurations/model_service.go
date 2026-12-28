package configurations

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
)

var ErrInvalidCurrentModelCatalogRequest = errors.New("invalid current model catalog request")

// CurrentModelCatalogQuery is the authorized identity and selection input for
// one current model-list request. Project IDs are database identities, never
// schema names supplied directly to a repository.
type CurrentModelCatalogQuery struct {
	Section         CurrentModelSection
	ProjectID       objectids.ProjectID
	PublicProjectID objectids.ProjectID
	IncludeShared   bool
}

// CurrentModelCandidateRepository reads one bounded, tenant-scoped candidate
// list. sharedOnly is true only for the public-project fallback query.
type CurrentModelCandidateRepository interface {
	List(context.Context, objectids.ProjectID, CurrentModelSection, bool) ([]CurrentModelCatalogItem, error)
}

// CurrentModelDefaultsLoader reads the current project/public vault sources.
// Secret precedence and encrypted-storage compatibility belong to its adapter.
type CurrentModelDefaultsLoader interface {
	Load(context.Context, objectids.ProjectID, objectids.ProjectID, CurrentModelSection) (CurrentModelCatalogDefaults, error)
}

// CurrentPlatformModelDefaultLoader reads the platform default model: the
// public project's stored default, then the admin vault's. It is optional on
// the defaults loader. Without it a project whose own default no longer
// resolves falls back to the first catalogue model, which was the behaviour
// before #6826.
type CurrentPlatformModelDefaultLoader interface {
	LoadPlatformModelDefault(context.Context, objectids.ProjectID, CurrentModelSection) (CurrentModelDefault, error)
}

// CurrentModelCatalogService orchestrates the current configuration rows and
// vault defaults, then delegates response parity to BuildCurrentModelCatalog.
type CurrentModelCatalogService struct {
	candidates CurrentModelCandidateRepository
	defaults   CurrentModelDefaultsLoader
}

func NewCurrentModelCatalogService(
	candidates CurrentModelCandidateRepository,
	defaults CurrentModelDefaultsLoader,
) (*CurrentModelCatalogService, error) {
	if candidates == nil || defaults == nil {
		return nil, errors.New("current model catalog dependencies are required")
	}
	return &CurrentModelCatalogService{candidates: candidates, defaults: defaults}, nil
}

func (s *CurrentModelCatalogService) Get(
	ctx context.Context,
	query CurrentModelCatalogQuery,
) (CurrentModelCatalogResponse, error) {
	if err := validateCurrentModelCatalogQuery(ctx, query); err != nil {
		return CurrentModelCatalogResponse{}, err
	}

	projectItems, err := s.candidates.List(ctx, query.ProjectID, query.Section, false)
	if err != nil {
		return CurrentModelCatalogResponse{}, currentModelCatalogDependencyError(ctx, "list project model configurations", err)
	}
	if err := ctx.Err(); err != nil {
		return CurrentModelCatalogResponse{}, err
	}

	var publicSharedItems []CurrentModelCatalogItem
	if query.IncludeShared && query.ProjectID != query.PublicProjectID {
		publicSharedItems, err = s.candidates.List(ctx, query.PublicProjectID, query.Section, true)
		if err != nil {
			return CurrentModelCatalogResponse{}, currentModelCatalogDependencyError(ctx, "list public model configurations", err)
		}
		if err := ctx.Err(); err != nil {
			return CurrentModelCatalogResponse{}, err
		}
	}

	// Issue #4114: a model's protocol follows the provider its row links.
	// A failed credential read must not empty the picker or refuse every run
	// start: the models keep their row flag (the earlier rule) for this read,
	// and the failure is logged.
	if reader, ok := s.candidates.(CurrentModelCredentialTypeReader); ok && query.Section == CurrentModelSectionLLM {
		if err := resolveCatalogueCredentials(ctx, reader, query, projectItems, publicSharedItems); err != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return CurrentModelCatalogResponse{}, contextErr
			}
			slog.WarnContext(ctx, "model provider credentials could not be read; models keep their stored protocol flag",
				"project_id", query.ProjectID, "err", err)
		}
	}

	// A failed read leaves every id absent: a picker without the field is
	// better than no picker, and an absent id is never a wrong one.
	if reader, ok := s.candidates.(GatewayModelRowReader); ok && query.Section == CurrentModelSectionLLM {
		if err := resolveGatewayModelIDs(ctx, reader, query, projectItems, publicSharedItems); err != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return CurrentModelCatalogResponse{}, contextErr
			}
			slog.WarnContext(ctx, "the models the gateway lists could not be read; the catalogue states no gateway model id",
				"project_id", query.ProjectID, "err", err)
		}
	}

	defaults, err := s.defaults.Load(ctx, query.ProjectID, query.PublicProjectID, query.Section)
	if err != nil {
		return CurrentModelCatalogResponse{}, currentModelCatalogDependencyError(ctx, "load current model defaults", err)
	}
	if err := ctx.Err(); err != nil {
		return CurrentModelCatalogResponse{}, err
	}

	request := CurrentModelCatalogRequest{
		Section:           query.Section,
		ProjectID:         query.ProjectID,
		PublicProjectID:   query.PublicProjectID,
		IncludeShared:     query.IncludeShared,
		ProjectItems:      projectItems,
		PublicSharedItems: publicSharedItems,
		Defaults:          defaults,
	}
	response := BuildCurrentModelCatalog(request)
	platform, ok := s.defaults.(CurrentPlatformModelDefaultLoader)
	if !ok || !currentProjectModelDefaultUnresolved(defaults, response) {
		return response, nil
	}
	// The project's own default names a model that is gone from its
	// catalogue. The platform default is read only now, so a project whose
	// default resolves pays no second vault read.
	request.Defaults.Platform, err = platform.LoadPlatformModelDefault(ctx, query.PublicProjectID, query.Section)
	if err != nil {
		return CurrentModelCatalogResponse{}, currentModelCatalogDependencyError(ctx, "load platform model default", err)
	}
	if err := ctx.Err(); err != nil {
		return CurrentModelCatalogResponse{}, err
	}
	return BuildCurrentModelCatalog(request), nil
}

func validateCurrentModelCatalogQuery(ctx context.Context, query CurrentModelCatalogQuery) error {
	if ctx == nil || !query.ProjectID.Valid() || !query.PublicProjectID.Valid() || !IsSupportedCurrentModelSection(query.Section) {
		return ErrInvalidCurrentModelCatalogRequest
	}
	return ctx.Err()
}

func currentModelCatalogDependencyError(ctx context.Context, operation string, err error) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%s: %w", operation, err)
}
