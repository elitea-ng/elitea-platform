package guidswitch

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	bindingUUID   = "0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01"
	referenceUUID = "9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02"
)

func TestVaultRowKeyBecomesTheGUIDOfItsProject(t *testing.T) {
	resolve := fakeResolver(map[string]string{"project:2:2": "P2"})
	got, err := rewriteVaultRowKey("project-2", resolve)
	require.NoError(t, err)
	require.Equal(t, "project-P2", got)

	// The platform vault, the row of the mistaken id 0 and anything that is not a
	// plain number keep their id.
	for _, same := range []string{"admin", "project-0", "project-02", "project-x", "project-", "other-2"} {
		got, err = rewriteVaultRowKey(same, resolve)
		require.NoError(t, err, same)
		require.Equal(t, same, got, same)
	}
	_, err = rewriteVaultRowKey("project-9", resolve)
	require.ErrorIs(t, err, ErrNoObject, "a vault of a project that is gone")
}

func TestCredentialUseKeysAreRewrittenByKind(t *testing.T) {
	resolve := fakeResolver(map[string]string{"project:2:2": "P2", "toolkit:2:7": "T7"})

	got, err := rewriteCredentialUseKey("2:API_TOKEN", 2, true, resolve)
	require.NoError(t, err)
	require.Equal(t, "P2:API_TOKEN", got, "a toolkit secret names its project in the key")
	got, err = rewriteCredentialUseKey("2:name:with:colons", 0, false, resolve)
	require.NoError(t, err)
	require.Equal(t, "P2:name:with:colons", got, "only the first colon ends the project")

	grant := bindingUUID + "/7/" + referenceUUID
	got, err = rewriteCredentialUseKey(grant, 2, true, resolve)
	require.NoError(t, err)
	require.Equal(t, bindingUUID+"/T7/"+referenceUUID, got, "a grant names its toolkit, read in the project of the row")

	// What holds no id of an object stays: a token number, a uuid, a key that
	// is a secret name with slashes.
	for _, same := range []string{"15", bindingUUID, "abc:def", "a/7/b", "x/" + referenceUUID} {
		got, err = rewriteCredentialUseKey(same, 2, true, resolve)
		require.NoError(t, err, same)
		require.Equal(t, same, got, same)
	}

	_, err = rewriteCredentialUseKey(bindingUUID+"/9/"+referenceUUID, 2, true, resolve)
	require.ErrorIs(t, err, ErrNoObject, "a toolkit that is gone")
	_, err = rewriteCredentialUseKey(grant, 0, false, resolve)
	require.ErrorIs(t, err, ErrNoObject, "a grant without a project cannot be read")
	_, err = rewriteCredentialUseKey("9:name", 0, false, resolve)
	require.ErrorIs(t, err, ErrNoObject, "a project that is gone")
}

func TestTheKeysOfTheVaultAndOfCredentialUseHaveRewriters(t *testing.T) {
	rules := DefaultRules()
	for _, key := range []string{"shared centry.secrets_data.id", "shared centry.secrets_key.id"} {
		require.NotNil(t, rules.Text[key], key)
	}
	for _, key := range []string{"shared elitea_identity.credential_last_use.credential_id", "shared elitea_identity.credential_review_state.credential_id"} {
		require.NotNil(t, rules.TextScoped[key], key)
		require.Empty(t, rules.Later[key], "the core converts it, no later story")
		require.NotEmpty(t, rules.Kind[key], key)
	}
}
