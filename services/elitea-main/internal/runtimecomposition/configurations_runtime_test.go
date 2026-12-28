package runtimecomposition

import (
	"bytes"
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentConfigurationsRuntimeIsIndependentOfWorkerRuntime(t *testing.T) {
	runtime, err := NewCurrentConfigurationsRuntime(&pgxpool.Pool{}, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.Reader() == nil || runtime.Types() == nil || runtime.Expansion() == nil || runtime.ModelCatalog() == nil || runtime.AvailableCatalog() == nil || runtime.VaultWriter() == nil {
		t.Fatalf("incomplete current Configurations runtime: %+v", runtime)
	}
	validator := currentConfigurationsSDKValidatorStub{}
	if service, err := runtime.NewMutationService(validator); err != nil || service == nil {
		t.Fatalf("compose mutation service=%+v error=%v", service, err)
	}
	if service, err := runtime.NewMutationService(nil); service != nil || err == nil {
		t.Fatalf("incomplete normalizer composed service=%+v error=%v", service, err)
	}
	runtime.Destroy()
	if runtime.Reader() != nil || runtime.Types() != nil || runtime.Expansion() != nil || runtime.ModelCatalog() != nil || runtime.AvailableCatalog() != nil || runtime.VaultWriter() != nil {
		t.Fatal("destroyed current Configurations runtime retained services")
	}
	if service, err := runtime.NewMutationService(validator); service != nil || err == nil {
		t.Fatalf("destroyed runtime composed service=%+v error=%v", service, err)
	}
}

type currentConfigurationsSDKValidatorStub struct{}

func (currentConfigurationsSDKValidatorStub) ValidateCurrentSDKConfiguration(
	context.Context,
	configurationapp.CurrentSDKConfigurationValidationRequest,
) error {
	return nil
}

func TestCurrentConfigurationsRuntimeRejectsMissingDatabase(t *testing.T) {
	if runtime, err := NewCurrentConfigurationsRuntime(nil, objectids.ProjectIDFromTestNumber(1), nil); runtime != nil || err == nil {
		t.Fatalf("runtime=%+v error=%v", runtime, err)
	}
	if runtime, err := NewCurrentConfigurationsRuntime(&pgxpool.Pool{}, objectids.ProjectID{}, nil); runtime != nil || err == nil {
		t.Fatalf("runtime=%+v error=%v", runtime, err)
	}
}

// The ring must reach the vault LOADER, not just be accepted and dropped. A
// key that only the writer holds is the shape that broke: the secrets handler
// wrapped every project key while this runtime's loader was built with no key
// at all, so it opened wrapped rows as unwrapped and answered
// ErrInvalidProjectKey to every model-catalogue read. The runtime's loader
// must therefore hold a copy of the ring, and its Destroy must not reach the
// caller's ring.
func TestCurrentConfigurationsRuntimeGivesTheVaultKeyRingToTheVaultLoader(t *testing.T) {
	ring, err := vaultkey.Single(vaultkey.LegacyKeyID, append(bytes.Repeat([]byte("A"), 43), '='))
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := NewCurrentConfigurationsRuntime(&pgxpool.Pool{}, objectids.ProjectIDFromTestNumber(1), ring)
	if runtime == nil || err != nil {
		t.Fatalf("runtime=%+v error=%v", runtime, err)
	}
	if runtime.VaultLoader() == nil || runtime.VaultWriter() == nil {
		t.Fatal("the runtime has no vault loader or writer")
	}
	runtime.Destroy()
	if !ring.Has(vaultkey.LegacyKeyID) {
		t.Fatal("destroying the runtime cleared the caller's ring")
	}
}
