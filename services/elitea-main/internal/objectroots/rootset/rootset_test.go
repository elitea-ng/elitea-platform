package rootset_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/rootset"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

func lookup(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := env[k]; return v, ok }
}

func TestTheRingIsTheDefaultRootAndTheOnlyOneWithNothingSet(t *testing.T) {
	set, err := rootset.Build(context.Background(), lookup(nil), vaultsealtest.Ring(vaultsealtest.Raw(1)), nil)
	require.NoError(t, err)
	require.Equal(t, "ring", set.Active)
	require.Equal(t, []string{"ring"}, set.Names())
	require.NotNil(t, set.ActiveRoot())
	require.Empty(t, set.Readable())

	// Empty values, as the chart renders them, are not a configuration.
	set, err = rootset.Build(context.Background(), lookup(map[string]string{
		rootset.EnvRoot: "", "ELITEA_OBJECT_ENCRYPTION_AWSKMS_KEY_ID": " ", "ELITEA_OBJECT_ENCRYPTION_TRANSIT_ROLE": "",
	}), vaultsealtest.Ring(vaultsealtest.Raw(1)), nil)
	require.NoError(t, err)
	require.Equal(t, []string{"ring"}, set.Names())
}

func TestARootThatIsNotAProviderIsRefusedWithoutNamingTheValue(t *testing.T) {
	_, err := rootset.Build(context.Background(), lookup(map[string]string{rootset.EnvRoot: "kms-prod-secret"}),
		vaultsealtest.Ring(vaultsealtest.Raw(1)), nil)
	require.ErrorIs(t, err, rootset.ErrInvalid)
	require.NotContains(t, err.Error(), "kms-prod-secret")
}

// There is no quiet switch to the ring: the active root that is not set up is an error.
func TestTheActiveRootMustBeConfigured(t *testing.T) {
	for _, provider := range []string{"transit", "awskms", "gcpkms", "azurekv"} {
		_, err := rootset.Build(context.Background(), lookup(map[string]string{rootset.EnvRoot: provider}),
			vaultsealtest.Ring(vaultsealtest.Raw(1)), nil)
		require.ErrorIs(t, err, rootset.ErrInvalid, provider)
	}
	_, err := rootset.Build(context.Background(), lookup(nil), nil, nil)
	require.ErrorIs(t, err, rootset.ErrInvalid, "the ring is the root and there is no vault key ring")
}

// A provider that is half set refuses the start with the name of the variable, never a value.
func TestAHalfSetProviderRefusesTheStart(t *testing.T) {
	_, err := rootset.Build(context.Background(), lookup(map[string]string{
		"ELITEA_OBJECT_ENCRYPTION_AWSKMS_KEY_ID": "alias/not-an-arn-value-1234",
	}), vaultsealtest.Ring(vaultsealtest.Raw(1)), nil)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "not-an-arn-value-1234")
}
