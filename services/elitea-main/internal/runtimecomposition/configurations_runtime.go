package runtimecomposition

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CurrentConfigurationsRuntime is the independently composable current
// Configurations read/model/vault boundary. It has no command bus, worker, gRPC, or
// index-ingest dependency; those systems consume this capability rather than
// owning provider credentials.
type CurrentConfigurationsRuntime struct {
	publicProjectID  objectids.ProjectID
	rows             *repos.CurrentConfigurationsRepository
	scope            *repos.CurrentExpansionScopeRepository
	unsecreter       *storage.CurrentVaultUnsecreter
	expander         *configurationapp.CurrentExpansionService
	reader           *configurationapp.CurrentConfigurationReadService
	types            *configurationapp.CurrentConfigurationTypesService
	models           *configurationapp.CurrentModelCatalogService
	available        *configurationapp.CurrentAvailableCatalog
	vaultLoader      storage.SecretVaultLoader
	vaultLoaderOwner *storage.PostgresSecretVaultLoader
	vaultWriter      *repos.CurrentSecretVaultRepository
	mutationRows     *repos.CurrentConfigurationMutationRepository
}

// NewCurrentConfigurationsRuntime composes the boundary.
//
// The vault rows this runtime reads are written by someone else: the secrets
// handler, which wraps every project key with the vault key ring. So this
// runtime takes that same ring, the process's one key source
// (internal/vaultring), rather than reading a key of its own: a second source
// that disagreed with the first did not fail at composition time, it failed
// later, once per read, on rows that were perfectly intact (#399).
//
// A nil ring stays supported: that is the unwrapped shape centry writes when
// no master key is set, and the E2E stack seeds it deliberately.
func NewCurrentConfigurationsRuntime(
	pool *pgxpool.Pool,
	publicProjectID objectids.ProjectID,
	ring *vaultkey.Ring,
) (*CurrentConfigurationsRuntime, error) {
	if pool == nil || !publicProjectID.Valid() {
		return nil, errors.New("current Configurations database and public project are required")
	}
	available, err := configurationapp.LoadPinnedCurrentAvailableCatalog()
	if err != nil {
		return nil, fmt.Errorf("load current Configurations catalog: %w", err)
	}

	vaultLoader, err := storage.NewPostgresSecretVaultLoader(pool, ring)
	if err != nil {
		return nil, fmt.Errorf("construct current Configurations vault reader: %w", err)
	}
	vaultWriter, err := repos.NewCurrentSecretVaultRepository(pool, ring)
	if err != nil {
		vaultLoader.Destroy()
		return nil, fmt.Errorf("construct current Configurations vault writer: %w", err)
	}
	mutationRows, err := repos.NewCurrentConfigurationMutationRepository(pool, ring)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, nil)
		return nil, fmt.Errorf("construct current Configurations mutation repository: %w", err)
	}

	configurationRows, err := repos.NewCurrentConfigurationsRepository(pool)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, fmt.Errorf("construct current Configurations repository: %w", err)
	}
	scope, err := repos.NewCurrentExpansionScopeRepository(pool, publicProjectID)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, fmt.Errorf("construct current Configurations scope: %w", err)
	}
	unsecreter, err := storage.NewCurrentVaultUnsecreter(vaultLoader)
	if err == nil {
		unsecreter = unsecreter.WithHostsRequirement(secretHostsRequirement(pool))
	}
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, fmt.Errorf("construct current Configurations unsecreter: %w", err)
	}
	expander, err := configurationapp.NewCurrentExpansionService(scope, configurationRows, unsecreter)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, fmt.Errorf("construct current Configurations expansion: %w", err)
	}
	rowReader, err := configurationapp.NewCurrentCRUDService(configurationRows)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, err
	}
	options, err := configurationapp.NewCurrentConfigurationOptionsEnricher(available, configurationRows)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, err
	}
	reader, err := configurationapp.NewCurrentConfigurationReadService(
		rowReader,
		options,
		publicProjectID,
	)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, err
	}
	types, err := configurationapp.NewCurrentConfigurationTypesService(configurationRows)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, err
	}
	modelRows, err := repos.NewCurrentModelsRepository(pool)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, fmt.Errorf("construct current Configurations model repository: %w", err)
	}
	modelDefaults, err := storage.NewCurrentModelDefaultsReader(vaultLoader)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, err
	}
	models, err := configurationapp.NewCurrentModelCatalogService(modelRows, modelDefaults)
	if err != nil {
		destroyCurrentConfigurationsPersistence(vaultLoader, vaultWriter, mutationRows)
		return nil, err
	}

	return &CurrentConfigurationsRuntime{
		publicProjectID:  publicProjectID,
		rows:             configurationRows,
		scope:            scope,
		unsecreter:       unsecreter,
		expander:         expander,
		reader:           reader,
		types:            types,
		models:           models,
		available:        available,
		vaultLoader:      vaultLoader,
		vaultLoaderOwner: vaultLoader,
		vaultWriter:      vaultWriter,
		mutationRows:     mutationRows,
	}, nil
}

func destroyCurrentConfigurationsPersistence(
	loader *storage.PostgresSecretVaultLoader,
	writer *repos.CurrentSecretVaultRepository,
	mutations *repos.CurrentConfigurationMutationRepository,
) {
	if mutations != nil {
		mutations.Destroy()
	}
	if writer != nil {
		writer.Destroy()
	}
	if loader != nil {
		loader.Destroy()
	}
}

// NewMutationService composes the atomic row/vault/lifecycle transaction only
// after the caller supplies the production SDK validation boundary. The
// runtime itself builds and verifies the complete 49-type normalizer chain so
// a partial PoV fallback cannot be mounted accidentally.
func (runtime *CurrentConfigurationsRuntime) NewMutationService(
	validator configurationapp.CurrentSDKConfigurationValidator,
) (*configurationapp.CurrentConfigurationMutationService, error) {
	if runtime == nil || runtime.mutationRows == nil || runtime.available == nil || runtime.expander == nil || validator == nil {
		return nil, errors.New("current Configurations mutation composition is incomplete")
	}
	normalizer, err := configurationapp.NewCurrentConfigurationDataNormalizer(
		runtime.available,
		runtime.expander,
		validator,
	)
	if err != nil {
		return nil, fmt.Errorf("compose current Configurations normalizer: %w", err)
	}
	return configurationapp.NewCurrentConfigurationMutationService(
		runtime.mutationRows,
		runtime.available,
		normalizer,
		newCurrentConfigurationUUID,
		newCurrentConfigurationSecretID,
	)
}

func newCurrentConfigurationUUID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf(
		"%08x-%04x-%04x-%04x-%012x",
		value[0:4], value[4:6], value[6:8], value[8:10], value[10:16],
	), nil
}

func newCurrentConfigurationSecretID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func (runtime *CurrentConfigurationsRuntime) Reader() *configurationapp.CurrentConfigurationReadService {
	if runtime == nil {
		return nil
	}
	return runtime.reader
}

func (runtime *CurrentConfigurationsRuntime) Types() *configurationapp.CurrentConfigurationTypesService {
	if runtime == nil {
		return nil
	}
	return runtime.types
}

func (runtime *CurrentConfigurationsRuntime) Expansion() *configurationapp.CurrentExpansionService {
	if runtime == nil {
		return nil
	}
	return runtime.expander
}

func (runtime *CurrentConfigurationsRuntime) ModelCatalog() *configurationapp.CurrentModelCatalogService {
	if runtime == nil {
		return nil
	}
	return runtime.models
}

func (runtime *CurrentConfigurationsRuntime) AvailableCatalog() *configurationapp.CurrentAvailableCatalog {
	if runtime == nil {
		return nil
	}
	return runtime.available
}

func (runtime *CurrentConfigurationsRuntime) VaultWriter() *repos.CurrentSecretVaultRepository {
	if runtime == nil {
		return nil
	}
	return runtime.vaultWriter
}

// VaultLoader exposes the request-scoped read capability owned by this
// runtime. Callers must not retain decrypted vault snapshots or destroy the
// returned loader; lifecycle remains with CurrentConfigurationsRuntime.
func (runtime *CurrentConfigurationsRuntime) VaultLoader() storage.SecretVaultLoader {
	if runtime == nil {
		return nil
	}
	return runtime.vaultLoader
}

func (runtime *CurrentConfigurationsRuntime) Destroy() {
	if runtime == nil {
		return
	}
	if runtime.mutationRows != nil {
		runtime.mutationRows.Destroy()
	}
	if runtime.vaultWriter != nil {
		runtime.vaultWriter.Destroy()
	}
	if runtime.vaultLoaderOwner != nil {
		runtime.vaultLoaderOwner.Destroy()
	}
	runtime.reader = nil
	runtime.types = nil
	runtime.models = nil
	runtime.available = nil
	runtime.rows = nil
	runtime.scope = nil
	runtime.unsecreter = nil
	runtime.expander = nil
	runtime.vaultLoader = nil
	runtime.vaultLoaderOwner = nil
	runtime.vaultWriter = nil
	runtime.mutationRows = nil
	runtime.publicProjectID = objectids.ProjectID{}
}

// NewPlatformModelDefaults composes the platform default model service
// (#6826) over this runtime's vault reader and writer, so the admin console,
// the catalogue and the provisioning seed read and write one value with one
// key source (#399).
//
// vaults creates the public project's vault when a fresh install has none.
// main.go passes the secrets handler, which is the one vault creator. The
// lifecycle reconciler passes nil: it only releases defaults.
func (runtime *CurrentConfigurationsRuntime) NewPlatformModelDefaults(
	pool *pgxpool.Pool,
	vaults configurationapp.PlatformModelDefaultVaultCreator,
) (*configurationapp.PlatformModelDefaultService, error) {
	if runtime == nil || pool == nil || runtime.vaultLoader == nil || runtime.vaultWriter == nil {
		return nil, errors.New("platform default model composition is incomplete")
	}
	candidates, err := repos.NewCurrentModelsRepository(pool)
	if err != nil {
		return nil, fmt.Errorf("construct platform default model candidates: %w", err)
	}
	store, err := storage.NewCurrentModelDefaultsReader(runtime.vaultLoader)
	if err != nil {
		return nil, fmt.Errorf("construct platform default model reader: %w", err)
	}
	rows, err := repos.NewPlatformModelDefaultRowsRepository(pool)
	if err != nil {
		return nil, fmt.Errorf("construct platform default model rows: %w", err)
	}
	return configurationapp.NewPlatformModelDefaultService(
		candidates, store, runtime.vaultWriter, rows, rows, vaults, runtime.publicProjectID,
	)
}

// secretHostsRequirement reads the administrator setting "a project secret
// needs a list of allowed hosts" on every use, so a change applies at once.
func secretHostsRequirement(pool *pgxpool.Pool) storage.HostsRequirement {
	return func(ctx context.Context) (bool, error) {
		return platformconfig.LoadRequireSecretHosts(ctx, pool)
	}
}
