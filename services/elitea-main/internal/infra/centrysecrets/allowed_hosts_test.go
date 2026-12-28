package centrysecrets

import (
	"errors"
	"reflect"
	"testing"
)

func writeHosts(t *testing.T, token []byte, mutations ...Mutation) []byte {
	t.Helper()
	updated, err := RewriteUnwrapped([]byte(pythonProjectKey), token, mutations)
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

func openToken(t *testing.T, token []byte) *Vault {
	t.Helper()
	vault, err := OpenUnwrapped([]byte(pythonProjectKey), token)
	if err != nil {
		t.Fatal(err)
	}
	return vault
}

func TestBoundSecretIsRefusedByLookupAndServedByLookupBound(t *testing.T) {
	hosts := []string{"api.example.com"}
	token := writeHosts(t, []byte(pythonVaultToken),
		Mutation{Collection: RegularSecrets, Name: "bound", Value: "v", AllowedHosts: &hosts},
		Mutation{Collection: HiddenSecrets, Name: "bound_hidden", Value: "h", AllowedHosts: &hosts})
	vault := openToken(t, token)

	for _, lookup := range []func(string) (Secret, error){vault.Lookup, vault.LookupRegular} {
		secret, err := lookup("bound")
		if !errors.Is(err, ErrSecretBound) || secret.Value != "" {
			t.Fatalf("a bound secret has no value for a caller with no destination: %q, %v", secret.Value, err)
		}
	}
	if _, err := vault.Lookup("bound_hidden"); !errors.Is(err, ErrSecretBound) {
		t.Fatalf("a hidden bound secret is refused too: %v", err)
	}
	secret, err := vault.LookupBound("bound")
	if err != nil || secret.Value != "v" || !reflect.DeepEqual(secret.AllowedHosts, hosts) {
		t.Fatalf("LookupBound serves the value with its list: %+v, %v", secret, err)
	}
	// An unbound secret behaves as before.
	assertLookup(t, vault, "normal", "normal-canary", false)
}

func TestListSurvivesAValueRewriteAndGoesWithTheSecret(t *testing.T) {
	hosts := []string{"api.example.com"}
	token := writeHosts(t, []byte(pythonVaultToken),
		Mutation{Collection: RegularSecrets, Name: "bound", Value: "v1", AllowedHosts: &hosts})
	// A rewrite of the value that names no list keeps the list.
	token = writeHosts(t, token, Mutation{Collection: RegularSecrets, Name: "bound", Value: "v2"})
	secret, err := openToken(t, token).LookupBound("bound")
	if err != nil || secret.Value != "v2" || !reflect.DeepEqual(secret.AllowedHosts, hosts) {
		t.Fatalf("a new value keeps the list: %+v, %v", secret, err)
	}
	// A rewrite of ANOTHER secret keeps every list.
	token = writeHosts(t, token, Mutation{Collection: RegularSecrets, Name: "other", Value: "x"})
	if got := openToken(t, token).AllowedHosts("bound"); !reflect.DeepEqual(got, hosts) {
		t.Fatalf("another write drops the list: %v", got)
	}
	// An empty list removes it.
	empty := []string{}
	token = writeHosts(t, token, Mutation{Collection: RegularSecrets, Name: "bound", Value: "v3", AllowedHosts: &empty})
	assertLookup(t, openToken(t, token), "bound", "v3", false)
	// A deleted secret leaves no list behind.
	token = writeHosts(t, token, Mutation{Collection: RegularSecrets, Name: "bound", Value: "v4", AllowedHosts: &hosts})
	token = writeHosts(t, token, Mutation{Collection: RegularSecrets, Name: "bound", Delete: true})
	if got := openToken(t, token).AllowedHosts("bound"); len(got) != 0 {
		t.Fatalf("a deleted secret keeps its list: %v", got)
	}
}

func TestTransferCarriesValueAndList(t *testing.T) {
	hosts := []string{"*.example.com"}
	token := writeHosts(t, []byte(pythonVaultToken),
		Mutation{Collection: RegularSecrets, Name: "bound", Value: "v", AllowedHosts: &hosts})
	exported, err := openToken(t, token).ExportForTransfer()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, item := range exported {
		if item.Name == "bound" {
			found = item.Value == "v" && reflect.DeepEqual(item.AllowedHosts, hosts)
		}
	}
	if !found {
		t.Fatalf("the export names value and list: %+v", exported)
	}
	restored := writeHosts(t, []byte(pythonVaultToken), TransferMutations(exported)...)
	secret, err := openToken(t, restored).LookupBound("bound")
	if err != nil || secret.Value != "v" || !reflect.DeepEqual(secret.AllowedHosts, hosts) {
		t.Fatalf("the restore brings the list back: %+v, %v", secret, err)
	}
}
