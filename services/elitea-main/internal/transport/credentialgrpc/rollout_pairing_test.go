package credentialgrpc

// Rolling upgrade (issue #3501) and its close-out (issue #3558): the grant
// stays version 1 and the scope token travels beside it. Since #3558 a grant
// that arrives without its token is refused, so a gateway that drops or strips
// the token gets the call refused, not the project scope. These tests use the
// real Minter and Verifier.

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

// A gateway that forwards the grant only (it drops the scope token) gets the
// call refused: Main never widens it to the project scope (issue #3558).
func TestPairing_GrantWithoutScopeTokenIsRefused(t *testing.T) {
	f, minter := realGrants(t)
	grant, _, err := minter.Mint(callerProject, objectids.UserIDFromTestNumber(3), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	response := f.resolveScoped(t, grant, "", ref(callerProject, rowOwn), ref(publicProject, rowShared))
	if response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_REFUSED || len(response.GetCredentials()) != 0 {
		t.Fatalf("a grant without a scope token = %v, want the grant refused", response)
	}
	if f.rows.callReads != 0 {
		t.Fatal("a refused grant read the model's row set")
	}
}

// A hop that strips the scope token on the wire (the proto field grant_scope,
// number 3) is refused, whatever strips it: the grant alone resolves nothing
// (issue #3558).
func TestPairing_StrippedScopeFieldIsRefused(t *testing.T) {
	f, minter := realGrants(t)
	grant, _, err := minter.Mint(callerProject, objectids.UserIDFromTestNumber(3), time.Time{})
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
	// Strip field 3 (grant_scope), leaving fields 1 (grant) and 2
	// (credentials), as a gateway that does not forward the token sends it.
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
	if read.GetGrantScope() != "" {
		t.Fatal("the stripped request still carries a scope token")
	}
	response := f.resolveScoped(t, read.GetGrant(), read.GetGrantScope(), read.GetCredentials()...)
	if response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_REFUSED || len(response.GetCredentials()) != 0 {
		t.Fatalf("a stripped scope token = %v, want the grant refused", response)
	}
}

// New Main, new gateway: the token narrows the grant to the model's rows.
func TestPairing_NewMainNewGateway(t *testing.T) {
	f, minter := realGrants(t)
	own := &CallRowSet{}
	own.AdmitRow(callerProject, rowOwn)
	f.rows.callRows = map[string]*CallRowSet{"gpt-own": own}
	grant, _, err := minter.Mint(callerProject, objectids.UserIDFromTestNumber(3), time.Time{})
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
	grant, _, err := minter.Mint(callerProject, objectids.UserIDFromTestNumber(3), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := minter.Mint(callerProject, objectids.UserIDFromTestNumber(3), time.Time{})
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
