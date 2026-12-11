package credentialgrpc

// Rolling upgrade (issue #3501): elitea-main and the LLM gateway roll at
// different times, so each pairing of an old and a new component must keep
// resolving. These tests use the real Minter and Verifier.

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
)

const pairingMasterKey = "ZmDfcTF7_60GrrY167zsiPd67pEvs0aGOv2oasOM1Pg="

// realGrants is newFixture with the real verifier, and its minter.
func realGrants(t *testing.T) (fixture, *gatewaygrant.Minter) {
	t.Helper()
	ring, err := vaultkey.New(vaultkey.LegacyKeyID, map[string][]byte{vaultkey.LegacyKeyID: []byte(pairingMasterKey)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ring.Destroy)
	minter, err := gatewaygrant.NewMinter(ring)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := gatewaygrant.NewVerifier(ring)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	f.server.grants = verifier
	return f, minter
}

func (f fixture) resolveScoped(t *testing.T, grant, scope string, refs ...*gatewayv1.ProviderCredentialRef) *gatewayv1.ResolveProviderCredentialsResponse {
	t.Helper()
	response, err := f.server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
		Grant: grant, GrantScope: scope, Credentials: refs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// New Main, old gateway: the old gateway forwards the grant only. Main
// resolves it with the project scope, as the release before did.
func TestPairing_NewMainOldGateway(t *testing.T) {
	f, minter := realGrants(t)
	grant, _, err := minter.Mint(callerProject, 3, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	got := f.resolveScoped(t, grant, "", ref(callerProject, rowOwn), ref(publicProject, rowShared)).GetCredentials()
	if got[0].GetRefusal() != refusalNone || got[1].GetRefusal() != refusalNone {
		t.Fatalf("a grant without a scope token = %v, want the project scope", got)
	}
	if f.rows.callReads != 0 {
		t.Fatal("the project scope read the model's row set")
	}
}

// Old Main, new gateway: an old Main mints no token, so the new gateway
// sends the grant only (TestRemoteResolver_OldMainSendsNoScopeToken in the
// gateway). And when a new Main minted the token but an old Main replica
// serves ProviderCredentialService, the old replica skips grant_scope as an
// unknown field. Both reduce to "the grant without a token": this proves an
// old reader drops the field and still reads the grant.
func TestPairing_OldMainSkipsTheScopeField(t *testing.T) {
	f, minter := realGrants(t)
	grant, _, err := minter.Mint(callerProject, 3, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	token, err := minter.MintScope(grant, gatewaygrant.BindingFor("gpt-own"))
	if err != nil {
		t.Fatal(err)
	}
	wire, err := proto.Marshal(&gatewayv1.ResolveProviderCredentialsRequest{
		Grant: grant, GrantScope: token, Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// An old Main's message has fields 1 (grant) and 2 (credentials) only:
	// strip field 3 to read the bytes as it does.
	var old []byte
	for rest := wire; len(rest) > 0; {
		num, typ, n := protowire.ConsumeTag(rest)
		m := protowire.ConsumeFieldValue(num, typ, rest[n:])
		if n < 0 || m < 0 {
			t.Fatal("bad wire")
		}
		if num != 3 {
			old = append(old, rest[:n+m]...)
		}
		rest = rest[n+m:]
	}
	if len(old) == len(wire) {
		t.Fatal("grant_scope is not field 3")
	}
	var read gatewayv1.ResolveProviderCredentialsRequest
	if err := proto.Unmarshal(old, &read); err != nil {
		t.Fatal(err)
	}
	got := f.resolveScoped(t, read.GetGrant(), read.GetGrantScope(), read.GetCredentials()...).GetCredentials()
	if got[0].GetRefusal() != refusalNone || got[0].GetMaterial()[FieldAPIKey] != "sk-own" {
		t.Fatalf("the old reader's view = %v, want the project scope", got)
	}
}

// New Main, new gateway: the token narrows the grant to the model's rows.
func TestPairing_NewMainNewGateway(t *testing.T) {
	f, minter := realGrants(t)
	own := &CallRowSet{}
	own.AdmitRow(callerProject, rowOwn)
	f.rows.callRows = map[string]*CallRowSet{"gpt-own": own}
	grant, _, err := minter.Mint(callerProject, 3, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	token, err := minter.MintScope(grant, gatewaygrant.BindingFor("gpt-own"))
	if err != nil {
		t.Fatal(err)
	}
	got := f.resolveScoped(t, grant, token, ref(callerProject, rowOwn), ref(publicProject, rowShared)).GetCredentials()
	if got[0].GetRefusal() != refusalNone || got[1].GetRefusal() != refusalNotPermitted {
		t.Fatalf("a model-scoped call = %v, want the model's row only", got)
	}
}

// A token of another grant refuses the grant: it never widens a scope.
func TestPairing_ASwappedTokenRefusesTheGrant(t *testing.T) {
	f, minter := realGrants(t)
	grant, _, err := minter.Mint(callerProject, 3, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := minter.Mint(callerProject, 3, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	token, err := minter.MintScope(other, gatewaygrant.BindProject)
	if err != nil {
		t.Fatal(err)
	}
	response := f.resolveScoped(t, grant, token, ref(callerProject, rowOwn))
	if response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_REFUSED || len(response.GetCredentials()) != 0 {
		t.Fatalf("a swapped token = %v, want the grant refused", response)
	}
}
