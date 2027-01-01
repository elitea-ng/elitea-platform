package runtimecomposition

import (
	"context"
	"errors"
	"fmt"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/jackc/pgx/v5/pgxpool"
)

// newCurrentAgentVersionFreezer reuses the same schema-driven, provider-neutral
// Configurations graph as index admission. It freezes references but never
// places plaintext credentials in the durable agent input.
//
// indexes is the index-catalog resolver of the Rust indexing runtime
// (ADR-0030 I1): when it is non-nil every I1 indexing toolkit is frozen with
// its `indexes` catalog; nil (the Python path) writes no such key.
func newCurrentAgentVersionFreezer(
	pool *pgxpool.Pool,
	configurations *CurrentConfigurationsRuntime,
	indexes agentexecutionapp.CurrentAgentIndexCatalogResolver,
) (*agentexecutionapp.CurrentApplicationToolSnapshotService, error) {
	if pool == nil || configurations == nil || configurations.expander == nil ||
		configurations.models == nil || configurations.unsecreter == nil ||
		!configurations.publicProjectID.Valid() {
		return nil, errors.New("current agent configuration dependencies are required")
	}
	settings, names, prebuilt, err := newCurrentToolkitSettingsGraph(pool, configurations)
	if err != nil {
		return nil, err
	}
	guardrailPolicies, err := platformconfig.NewGuardrailPolicyAdapter(pool)
	if err != nil {
		return nil, fmt.Errorf("construct current agent guardrail policy source: %w", err)
	}
	service, err := agentexecutionapp.NewCurrentApplicationToolSnapshotService(
		currentAgentToolkitSettingsResolver{inner: settings, prebuilt: prebuilt},
		currentAgentToolkitNameAdapter{names: names},
		configurations.models,
		guardrailPolicies, repos.NewCurrentAgentProjectContextRepository(pool),
		configurations.publicProjectID,
	)
	if err != nil {
		return nil, err
	}
	// #3966: every attached skill's trust is stated at the freeze, so a
	// version's own skill is never read as foreign text.
	service = service.WithSkillTrust(repos.NewProjectSkillsRepo(pool))
	// The Web search module is made of a `web` toolkit, so it follows the
	// toolkit-type policy of the platform and the project.
	webTypes, err := newCurrentWebProviderSource(pool, configurations)
	if err != nil {
		return nil, err
	}
	service = service.WithWebToolkitTypeGate(webTypes)
	if indexes != nil {
		service = service.WithIndexCatalog(indexes)
	}
	return service, nil
}

type currentAgentToolkitNameAdapter struct {
	names CurrentToolkitNameDeriver
}

func (adapter currentAgentToolkitNameAdapter) ResolveCurrentAgentToolkitName(
	ctx context.Context,
	request agentexecutionapp.CurrentAgentToolkitNameRequest,
) (string, error) {
	if adapter.names == nil {
		return "", errors.New("current agent toolkit name resolver is unavailable")
	}
	return adapter.names.DeriveCurrentToolkitName(
		ctx,
		CurrentToolkitNameInput{
			ProjectID: request.ProjectID, UserID: request.UserID,
			ToolkitType: request.ToolkitType, StoredName: request.StoredName,
			Settings: request.Settings,
		},
	)
}

var _ agentexecutionapp.CurrentAgentToolkitNameResolver = currentAgentToolkitNameAdapter{}

// newCurrentToolkitSettingsGraph composes the schema-driven toolkit settings
// resolver and the name deriver it is built from.
//
// It was extracted from newCurrentAgentVersionFreezer above so the toolkit
// WRITE path can run the identical graph rather than a second, separately
// maintained copy of it (NewToolkitSettingsValidator below).
// Index admission uses a different dynamic source. Agent execution admits
// enabled prebuilt MCP types and omits other unavailable dynamic types.
func newCurrentToolkitSettingsGraph(
	pool *pgxpool.Pool,
	configurations *CurrentConfigurationsRuntime,
) (*configurationapp.CurrentToolkitSettingsResolver, CurrentToolkitNameDeriver, *currentAgentPrebuiltMCP, error) {
	return newCurrentToolkitSettingsGraphWith(pool, configurations, configurations.expander, configurations.unsecreter)
}

// newCurrentToolkitSettingsGraphWith is newCurrentToolkitSettingsGraph over a
// caller-chosen expander and unsecreter. Only the provenance resolver
// (NewProjectOwnedToolkitSettingsResolver) chooses differently.
func newCurrentToolkitSettingsGraphWith(
	pool *pgxpool.Pool,
	configurations *CurrentConfigurationsRuntime,
	expander *configurationapp.CurrentExpansionService,
	unsecreter *storage.CurrentVaultUnsecreter,
) (*configurationapp.CurrentToolkitSettingsResolver, CurrentToolkitNameDeriver, *currentAgentPrebuiltMCP, error) {
	builtInSchemas, err := LoadPinnedCurrentToolkitSchemaSnapshot()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load current agent toolkit schema snapshot: %w", err)
	}
	prebuilt, err := newCurrentAgentPrebuiltMCP(mcpregistry.NewPrebuiltStore(pool))
	if err != nil {
		return nil, nil, nil, err
	}
	// The pre-built MCP servers first, then the provider hub's projected
	// types (#3992), which the worker runs through the provider bridge.
	schemas, err := NewCurrentCompositeToolkitSchemaCatalog(builtInSchemas,
		chainedToolkitSchemaSources{prebuilt, newCurrentProviderToolkitSchemas(pool)})
	if err != nil {
		return nil, nil, nil, err
	}
	names, err := NewCurrentBuiltInToolkitNameDeriver(builtInSchemas)
	if err != nil {
		return nil, nil, nil, err
	}
	toolkitRows, err := repos.NewCurrentToolkitsRepository(pool)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("construct current agent toolkit repository: %w", err)
	}
	nestedToolkits, err := NewCurrentNestedToolkitReaderAdapter(toolkitRows, names)
	if err != nil {
		return nil, nil, nil, err
	}
	modelVisibility, err := NewCurrentModelVisibilityAdapter(
		configurations.models,
		configurations.publicProjectID,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	settings, err := configurationapp.NewCurrentToolkitSettingsResolver(
		schemas,
		nestedToolkits,
		expander,
		modelVisibility,
		unsecreter,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	webProviders, err := newCurrentWebProviderSource(pool, configurations)
	if err != nil {
		return nil, nil, nil, err
	}
	settings.WithWebProviders(webProviders)
	microsoftApps, err := newMicrosoftAppIdentitySource(pool)
	if err != nil {
		return nil, nil, nil, err
	}
	settings.WithMicrosoftApps(microsoftApps)
	return settings, names, prebuilt, nil
}

// NewToolkitSettingsValidator composes the resolver the toolkit CREATE/UPDATE
// routes run before they persist a credential reference
// (internal/api/v2/toolkits/settings_validation.go).
//
// It is the SAME graph agent-version freezing uses, deliberately: a second
// composition would be a second answer to "which credentials can this caller
// see", and the two would drift. In particular it takes the agent variant of
// the dynamic-schema half, so a toolkit type absent from the pinned SDK
// snapshot — database, custom, datasource, every *_loader — reports "no schema"
// rather than a dependency failure, and the write path treats that as nothing
// to say instead of a refusal.
//
// The caller runs it in CurrentToolkitSettingsReferenceMode, which never
// redeems a secret: the vault is not read, and the returned settings are
// discarded.
func (runtime *CurrentConfigurationsRuntime) NewToolkitSettingsValidator(
	pool *pgxpool.Pool,
) (*configurationapp.CurrentToolkitSettingsResolver, error) {
	if pool == nil || runtime == nil || runtime.expander == nil ||
		runtime.models == nil || runtime.unsecreter == nil || !runtime.publicProjectID.Valid() {
		return nil, errors.New("current toolkit settings validator dependencies are required")
	}
	settings, _, _, err := newCurrentToolkitSettingsGraph(pool, runtime)
	return settings, err
}

// NewProjectOwnedToolkitSettingsResolver composes the PROVENANCE twin of the
// claim-mode resolver Main's OAuth proxy uses (#1286).
//
// It is the same graph with one difference: its unsecreter, and the one its
// configuration expander redeems with, never fall back to the admin vault. A
// value it resolves identically to the ordinary resolver was built from
// literals and the owning project's vault only; a value that differs drew on a
// global secret. The proxy uses that difference to refuse releasing a global
// secret to a token endpoint the toolkit's editor wrote.
func (runtime *CurrentConfigurationsRuntime) NewProjectOwnedToolkitSettingsResolver(
	pool *pgxpool.Pool,
) (*configurationapp.CurrentToolkitSettingsResolver, error) {
	if pool == nil || runtime == nil || runtime.vaultLoader == nil || runtime.scope == nil ||
		runtime.rows == nil || runtime.models == nil || !runtime.publicProjectID.Valid() {
		return nil, errors.New("project-owned toolkit settings resolver dependencies are required")
	}
	unsecreter, err := storage.NewCurrentProjectVaultUnsecreter(runtime.vaultLoader)
	if err != nil {
		return nil, err
	}
	unsecreter = unsecreter.WithHostsRequirement(secretHostsRequirement(pool))
	expander, err := configurationapp.NewCurrentExpansionService(runtime.scope, runtime.rows, unsecreter)
	if err != nil {
		return nil, err
	}
	settings, _, _, err := newCurrentToolkitSettingsGraphWith(pool, runtime, expander, unsecreter)
	return settings, err
}

// NewClientApplicationVersionService composes the desktop's resolved
// definition (ADR-0029 decision 5a) over its own freezer and version reader,
// built by the SAME constructors production uses (newCurrentAgentVersionFreezer,
// NewCurrentNestedApplicationVersionRepository). Production does not call it:
// composition.go reuses the interactive start path's freezer INSTANCE and
// calls composeClientApplicationVersions directly. Both go through that one
// function, so the integration test over this constructor covers the
// production wiring (the guardrails source included). It has no
// materializer: nothing here can redeem a secret.
func NewClientApplicationVersionService(
	pool *pgxpool.Pool,
	configurations *CurrentConfigurationsRuntime,
) (*storage.ClientApplicationVersionService, error) {
	// No index catalog: the desktop reaches a credentialed toolkit through
	// RemoteToolkit (ADR-0029 decision 3), where the cloud worker's own
	// freeze carries the catalog; a definition resolved for the desktop
	// never serves the index tools locally.
	freezer, err := newCurrentAgentVersionFreezer(pool, configurations, nil)
	if err != nil {
		return nil, err
	}
	versions, err := repos.NewCurrentNestedApplicationVersionRepository(pool)
	if err != nil {
		return nil, err
	}
	return composeClientApplicationVersions(pool, versions, freezer)
}

// composeClientApplicationVersions is the resolved definition's service over a
// version reader and a freezer, with the guardrails source the remote toolkit
// call (5b) refuses blocked and flags sensitive tools from: the same
// platform_config adapter the freeze reads.
func composeClientApplicationVersions(
	pool *pgxpool.Pool,
	versions storage.CurrentApplicationVersionSource,
	freezer agentexecutionapp.CurrentApplicationVersionFreezer,
) (*storage.ClientApplicationVersionService, error) {
	service, err := storage.NewClientApplicationVersionService(versions, freezer)
	if err != nil {
		return nil, err
	}
	policy, err := platformconfig.NewGuardrailPolicyAdapter(pool)
	if err != nil {
		return nil, err
	}
	return service.WithGuardrails(policy), nil
}
