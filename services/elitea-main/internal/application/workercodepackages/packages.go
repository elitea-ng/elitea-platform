// Package workercodepackages assembles the Code package allowlist an agent
// execution command carries (#2969; WorkerCommandV1.code_packages, field 73)
// from the platform section `code_packages`.
//
// The worker applies it: in `allowlist` mode a Code node may declare only
// the packages the list names, and the worker refuses any other one before
// a preparation job starts. A run pinned to the governed credential profile
// always carries `allowlist` or `mirror` (when that is the saved mode),
// whatever else the section says: an allowlist with no saved entries admits
// no package at all.
package workercodepackages

import (
	"context"
	"errors"
	"fmt"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// SettingsReader reads the platform section (in production a
// platformconfig.CachedSection).
type SettingsReader interface {
	Get(ctx context.Context) (platformconfig.CodePackageSettings, error)
}

// Resolver computes an agent execution command's package policy. It is the
// commandbus producers' CodePackagesResolver.
type Resolver struct {
	settings SettingsReader
	pins     profile.PinReader
}

// NewResolver builds the resolver. pins may be nil: with no governed profile
// no execution is pinned to it.
func NewResolver(settings SettingsReader, pins profile.PinReader) (*Resolver, error) {
	if settings == nil {
		return nil, errors.New("worker code packages: the settings reader is required")
	}
	return &Resolver{settings: settings, pins: pins}, nil
}

// WorkerCodePackages answers the command's policy, or nil while no
// administrator saved the section and the run is not governed: such a
// command is unchanged byte for byte, so a worker of an earlier release
// accepts it. An error is a source that could not be read; the dispatch is
// retried.
func (r *Resolver) WorkerCodePackages(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerCodePackagesV1, error) {
	if command.GetAgentExecution() == nil {
		return nil, nil
	}
	settings, err := r.settings.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("worker code packages: read the platform settings: %w", err)
	}
	governed, err := r.governed(ctx, command.GetExecutionId())
	if err != nil {
		return nil, err
	}
	return Policy(settings, governed), nil
}

func (r *Resolver) governed(ctx context.Context, executionID string) (bool, error) {
	if r.pins == nil || executionID == "" {
		return false, nil
	}
	pin, err := r.pins.ReadPin(ctx, executionID)
	if errors.Is(err, profile.ErrPinNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("worker code packages: read the run's profile pin: %w", err)
	}
	return pin.Profile == profile.ProfileGoverned, nil
}

// Policy is the command field for the settings: nil while nothing was saved
// and the run is not governed; for a governed run `mirror` when that is the
// saved mode (#3490, #3491), else `allowlist` with the saved entries.
func Policy(settings platformconfig.CodePackageSettings, governed bool) *runtimev1.WorkerCodePackagesV1 {
	if !settings.Stored && !governed {
		return nil
	}
	if settings.Mode == platformconfig.CodePackagesOpen && !governed {
		return &runtimev1.WorkerCodePackagesV1{Mode: runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_OPEN}
	}
	allow := append([]string{}, settings.Allow...)
	if settings.Mode == platformconfig.CodePackagesMirror && settings.HasRegistry() {
		return &runtimev1.WorkerCodePackagesV1{
			Mode:           runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_MIRROR,
			Allow:          allow,
			NpmRegistry:    settings.NpmRegistry,
			JsrRegistry:    settings.JsrRegistry,
			CratesRegistry: settings.CratesRegistry,
			// #3666: Python mirrors (pypi_registry alone serves native CPython;
			// Pyodide profiles still require pyodide_registry alongside it).
			PyodideRegistry: settings.PyodideRegistry,
			PypiRegistry:    settings.PypiRegistry,
		}
	}
	return &runtimev1.WorkerCodePackagesV1{
		Mode:  runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST,
		Allow: allow,
	}
}
