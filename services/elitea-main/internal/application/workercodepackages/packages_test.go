package workercodepackages

import (
	"context"
	"errors"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type settings struct {
	value platformconfig.CodePackageSettings
	err   error
}

func (s settings) Get(context.Context) (platformconfig.CodePackageSettings, error) {
	return s.value, s.err
}

type pins map[string]profile.Profile

func (p pins) ReadPin(_ context.Context, id string) (profile.Pin, error) {
	if id == "broken" {
		return profile.Pin{}, errors.New("down")
	}
	value, ok := p[id]
	if !ok {
		return profile.Pin{}, profile.ErrPinNotFound
	}
	return profile.Pin{ExecutionID: id, Profile: value}, nil
}

func agentCommand(id string) *runtimev1.WorkerCommandV1 {
	return &runtimev1.WorkerCommandV1{
		ExecutionId:       id,
		CapabilityCommand: &runtimev1.WorkerCommandV1_AgentExecution{AgentExecution: &runtimev1.AgentExecutionCommandV1{}},
	}
}

func TestPolicy(t *testing.T) {
	saved := platformconfig.CodePackageSettingsFromValues(platformconfig.Values{
		"mode": "allowlist", "allow": []any{"npm:lodash", "pypi:NumPy", "npm:lodash", "bad"},
	})
	open := platformconfig.CodePackageSettingsFromValues(platformconfig.Values{"mode": "open"})
	cases := []struct {
		name     string
		settings platformconfig.CodePackageSettings
		governed bool
		want     *runtimev1.WorkerCodePackagesV1
	}{
		{"never saved stays absent", platformconfig.DefaultCodePackageSettings(), false, nil},
		{"saved open is sent open", open, false, &runtimev1.WorkerCodePackagesV1{Mode: runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_OPEN}},
		{"saved allowlist is canonical and sorted", saved, false, &runtimev1.WorkerCodePackagesV1{
			Mode: runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST, Allow: []string{"npm:lodash", "pypi:numpy"},
		}},
		{"a governed run is never open", open, true, &runtimev1.WorkerCodePackagesV1{Mode: runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST, Allow: []string{}}},
		{"a governed run with nothing saved admits nothing", platformconfig.DefaultCodePackageSettings(), true, &runtimev1.WorkerCodePackagesV1{Mode: runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST, Allow: []string{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Policy(tc.settings, tc.governed)
			if (got == nil) != (tc.want == nil) || got.GetMode() != tc.want.GetMode() || len(got.GetAllow()) != len(tc.want.GetAllow()) {
				t.Fatalf("Policy = %v, want %v", got, tc.want)
			}
			for i := range got.GetAllow() {
				if got.GetAllow()[i] != tc.want.GetAllow()[i] {
					t.Fatalf("Allow = %v, want %v", got.GetAllow(), tc.want.GetAllow())
				}
			}
		})
	}
}

func TestResolverReadsTheRunPin(t *testing.T) {
	resolver, err := NewResolver(settings{value: platformconfig.DefaultCodePackageSettings()}, pins{"gov": profile.ProfileGoverned})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got, err := resolver.WorkerCodePackages(ctx, agentCommand("legacy")); err != nil || got != nil {
		t.Fatalf("legacy run = %v, %v; want absent", got, err)
	}
	got, err := resolver.WorkerCodePackages(ctx, agentCommand("gov"))
	if err != nil || got.GetMode() != runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST {
		t.Fatalf("governed run = %v, %v; want allowlist", got, err)
	}
	if _, err := resolver.WorkerCodePackages(ctx, agentCommand("broken")); err == nil {
		t.Fatal("an unreadable pin must refuse the command")
	}
	if got, err := resolver.WorkerCodePackages(ctx, &runtimev1.WorkerCommandV1{ExecutionId: "gov"}); err != nil || got != nil {
		t.Fatalf("non-agent command = %v, %v; want absent", got, err)
	}
	failing, _ := NewResolver(settings{err: errors.New("down")}, nil)
	if _, err := failing.WorkerCodePackages(ctx, agentCommand("legacy")); err == nil {
		t.Fatal("an unreadable section must refuse the command")
	}
}

// #3490, #3491: mirror mode travels with its registries, and the governed
// profile accepts it as well as the allowlist.
func TestPolicyMirrorMode(t *testing.T) {
	saved := platformconfig.CodePackageSettings{
		Stored:         true,
		Mode:           platformconfig.CodePackagesMirror,
		Allow:          []string{"npm:lodash"},
		NpmRegistry:    "https://npm.mirror.example/",
		CratesRegistry: "sparse+https://crates.mirror.example/",
	}
	for _, governed := range []bool{false, true} {
		got := Policy(saved, governed)
		if got.GetMode() != runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_MIRROR ||
			got.GetNpmRegistry() != saved.NpmRegistry || got.GetJsrRegistry() != "" ||
			got.GetCratesRegistry() != saved.CratesRegistry || len(got.GetAllow()) != 1 {
			t.Fatalf("governed=%v: %+v", governed, got)
		}
	}
	// No registry: the governed run falls back to the allowlist, never open.
	saved.NpmRegistry, saved.CratesRegistry = "", ""
	got := Policy(saved, true)
	if got.GetMode() != runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST || got.GetNpmRegistry() != "" {
		t.Fatalf("mirror without a registry = %+v", got)
	}
	// An allowlist or open save never carries a registry.
	open := Policy(platformconfig.CodePackageSettings{Stored: true, Mode: platformconfig.CodePackagesOpen, NpmRegistry: "https://npm.mirror.example/"}, false)
	if open.GetNpmRegistry() != "" {
		t.Fatalf("open carried a registry: %+v", open)
	}
}

// #3666: the Python mirrors travel together in mirror mode, and only there.
func TestPolicyCarriesThePythonMirrors(t *testing.T) {
	saved := platformconfig.CodePackageSettings{
		Stored:          true,
		Mode:            platformconfig.CodePackagesMirror,
		PyodideRegistry: "https://pyodide.mirror.example/",
		PypiRegistry:    "https://pypi.mirror.example/simple/",
	}
	for _, governed := range []bool{false, true} {
		got := Policy(saved, governed)
		if got.GetMode() != runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_MIRROR ||
			got.GetPyodideRegistry() != saved.PyodideRegistry || got.GetPypiRegistry() != saved.PypiRegistry ||
			got.GetNpmRegistry() != "" {
			t.Fatalf("governed=%v: %+v", governed, got)
		}
	}
	saved.Mode = platformconfig.CodePackagesAllowlist
	if got := Policy(saved, false); got.GetPyodideRegistry() != "" || got.GetPypiRegistry() != "" {
		t.Fatalf("allowlist carried a Python mirror: %+v", got)
	}
	// Native CPython mirror mode carries pypi_registry without pyodide_registry.
	pypiOnly := platformconfig.CodePackageSettings{
		Stored:       true,
		Mode:         platformconfig.CodePackagesMirror,
		PypiRegistry: "https://pypi.mirror.example/simple/",
	}
	got := Policy(pypiOnly, false)
	if got.GetMode() != runtimev1.WorkerCodePackagesModeV1_WORKER_CODE_PACKAGES_MODE_V1_MIRROR ||
		got.GetPypiRegistry() != pypiOnly.PypiRegistry || got.GetPyodideRegistry() != "" {
		t.Fatalf("pypi-only mirror = %+v", got)
	}
}
