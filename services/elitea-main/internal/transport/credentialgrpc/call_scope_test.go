package credentialgrpc

// The grant's scope (issue #3501): a grant minted for one call resolves no
// row that call would not use.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
)

// scopedFixture is newFixture with a grant of scope and model.
func scopedFixture(t *testing.T, scope gatewaygrant.Scope, model string) fixture {
	t.Helper()
	f := newFixture(t)
	f.server.grants = fixedGrants{claims: gatewaygrant.Claims{
		ProjectID: callerProject, UserID: objectids.UserIDFromTestNumber(3), CallID: "abc123", NotAfter: time.Now().Add(time.Minute),
		Scope: scope, Model: model,
	}}
	return f
}

func TestScopeModel_ResolvesOnlyTheRowsTheModelUses(t *testing.T) {
	f := scopedFixture(t, gatewaygrant.ScopeModel, "gpt-own")
	own := &CallRowSet{}
	own.AdmitRow(callerProject, rowOwn)
	f.rows.callRows = map[string]*CallRowSet{"gpt-own": own}

	got := f.resolve(t, ref(callerProject, rowOwn), ref(publicProject, rowShared))
	if got[0].GetRefusal() != refusalNone || got[0].GetMaterial()["api_key"] != "sk-own" {
		t.Fatalf("the model's own row = %v", got[0])
	}
	// The shared public row is one any call of the project may use, but this
	// model does not use it.
	if got[1].GetRefusal() != refusalNotPermitted || len(got[1].GetMaterial()) != 0 {
		t.Fatalf("a row the model does not use = %v", got[1])
	}
	if f.rows.callReads != 1 {
		t.Fatalf("the model's row set was read %d times, want once per call", f.rows.callReads)
	}
	for _, load := range f.vaults.loads {
		if load == publicProject {
			t.Fatal("the public vault was opened for a row the model does not use")
		}
	}
}

func TestScopeModel_AnotherModelReachesItsOwnRowsOnly(t *testing.T) {
	f := scopedFixture(t, gatewaygrant.ScopeModel, "platform-model")
	platform := &CallRowSet{}
	platform.AdmitTitle("platform")
	f.rows.callRows = map[string]*CallRowSet{"platform-model": platform}
	got := f.resolve(t, ref(callerProject, rowOwn), ref(publicProject, rowShared))
	if got[0].GetRefusal() != refusalNotPermitted {
		t.Fatalf("the caller's own row under another model's grant = %v", got[0])
	}
	if got[1].GetRefusal() != refusalNone || got[1].GetMaterial()["api_key"] != "sk-platform" {
		t.Fatalf("the model's linked public row = %v", got[1])
	}
}

func TestScopeModel_KeepsTheOwnerRule(t *testing.T) {
	// A model whose set names another project's row still cannot reach it:
	// the owner rule runs first, and that schema is never read.
	f := scopedFixture(t, gatewaygrant.ScopeModel, "m")
	set := &CallRowSet{}
	set.AdmitRow(otherProject, rowOther)
	set.AdmitTitle("private-platform")
	f.rows.callRows = map[string]*CallRowSet{"m": set}
	got := f.resolve(t, ref(otherProject, rowOther), ref(publicProject, rowUnshared))
	for i, entry := range got {
		if entry.GetRefusal() != refusalNotPermitted {
			t.Fatalf("entry %d = %v", i, entry)
		}
	}
	for _, read := range f.rows.reads {
		if read.owner == otherProject {
			t.Fatal("another project's schema was read")
		}
	}
}

func TestScopeNone_ResolvesNothing(t *testing.T) {
	f := scopedFixture(t, gatewaygrant.ScopeNone, "")
	got := f.resolve(t, ref(callerProject, rowOwn), ref(publicProject, rowShared))
	for i, entry := range got {
		if entry.GetRefusal() != refusalNotPermitted {
			t.Fatalf("entry %d = %v", i, entry)
		}
	}
	if len(f.rows.reads) != 0 || len(f.vaults.loads) != 0 || f.rows.callReads != 0 {
		t.Fatalf("a no-credential grant read rows %v, vaults %v, call sets %d", f.rows.reads, f.vaults.loads, f.rows.callReads)
	}
	response, err := f.server.ResolveGuardrailSecret(gatewayContext(t), &gatewayv1.ResolveGuardrailSecretRequest{
		Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "moderator", Field: "auth_secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.GetRefusal() != refusalNotPermitted || response.GetSecret() != "" {
		t.Fatalf("a no-credential grant resolved a guardrail secret: %v", response)
	}
}

func TestScopeModel_ResolvesTheGuardrailSecret(t *testing.T) {
	// A model call runs its guardrails: the guardrail secret stays reachable.
	f := scopedFixture(t, gatewaygrant.ScopeModel, "m")
	response, err := f.server.ResolveGuardrailSecret(gatewayContext(t), &gatewayv1.ResolveGuardrailSecretRequest{
		Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "moderator", Field: "auth_secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.GetSecret() != "guard-plain" {
		t.Fatalf("guardrail secret = %v", response)
	}
}

func TestScopeModel_AnUnreadableSetIsAnOutage(t *testing.T) {
	f := scopedFixture(t, gatewaygrant.ScopeModel, "m")
	f.rows.callRows = nil
	f.rows.err = errors.New("db down")
	_, err := f.server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
		Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)},
	})
	if err == nil {
		t.Fatal("a failed read of the model's row set resolved anyway")
	}
}

func TestCallRowSet_Admits(t *testing.T) {
	set := &CallRowSet{}
	set.AdmitRow(callerProject, rowOwn)
	set.AdmitTitle("linked")
	set.AdmitProvider("Azure")
	set.AdmitProvider("no-such-provider")
	for _, tc := range []struct {
		name  string
		owner objectids.ProjectID
		row   CredentialRow
		want  bool
	}{
		{"by id", callerProject, CredentialRow{ConfigurationID: rowOwn}, true},
		{"same id, other owner", publicProject, CredentialRow{ConfigurationID: rowOwn}, false},
		{"by title", publicProject, CredentialRow{ConfigurationID: rowShared, Title: "linked"}, true},
		{"by provider type", callerProject, CredentialRow{ConfigurationID: rowShared, Type: "ai_dial"}, true},
		{"another provider", callerProject, CredentialRow{ConfigurationID: rowShared, Type: "open_ai"}, false},
		{"empty title and type", callerProject, CredentialRow{ConfigurationID: rowShared}, false},
	} {
		if got := set.Admits(tc.owner, tc.row); got != tc.want {
			t.Errorf("%s: Admits = %v, want %v", tc.name, got, tc.want)
		}
	}
	var none *CallRowSet
	if none.Admits(callerProject, CredentialRow{ConfigurationID: rowOwn}) {
		t.Fatal("a nil set admitted a row")
	}
}

func TestAdmitModel(t *testing.T) {
	for _, tc := range []struct {
		name       string
		data       string
		sharedOnly bool
		request    string
		match      bool
		admitted   CredentialRow
		owner      objectids.ProjectID
		refused    CredentialRow
	}{
		{
			name:     "stored link by title",
			data:     `{"name":"gpt-4o","ai_credentials":{"elitea_title":"azure-main","private":false}}`,
			match:    true,
			admitted: CredentialRow{ConfigurationID: rowShared, Title: "azure-main", Type: "azure_open_ai"},
			owner:    publicProject,
			refused:  CredentialRow{ConfigurationID: rowOwn, Title: "other", Type: "azure_open_ai"},
		},
		{
			name:     "expanded link by uuid",
			data:     `{"name":"gpt-4o","ai_credentials":{"configuration_type":"open_ai","configuration_uuid":"` + rowShared + `","configuration_project_id":"` + publicProject.String() + `"}}`,
			match:    true,
			admitted: CredentialRow{ConfigurationID: rowShared},
			owner:    publicProject,
			refused:  CredentialRow{ConfigurationID: rowOwn, Type: "open_ai"},
		},
		{
			name:     "no link: the name's prefix names the provider",
			data:     `{"name":"anthropic/claude"}`,
			match:    true,
			admitted: CredentialRow{ConfigurationID: rowOwn, Type: "anthropic"},
			owner:    callerProject,
			refused:  CredentialRow{ConfigurationID: rowOwn, Type: "open_ai"},
		},
		{
			name:     "no link: the request's prefix names the provider",
			data:     `{"name":"llama3"}`,
			request:  "ollama",
			match:    true,
			admitted: CredentialRow{ConfigurationID: rowOwn, Type: "ollama"},
			owner:    callerProject,
			refused:  CredentialRow{ConfigurationID: rowOwn, Type: "open_ai"},
		},
		{
			// No link and no prefix: the gateway has no provider to dispatch
			// to, so the model admits no row (the call never reads one).
			name:    "no link and no prefix admits no row",
			data:    `{"name":"gpt-4o"}`,
			match:   true,
			owner:   callerProject,
			refused: CredentialRow{ConfigurationID: rowOwn, Type: "open_ai"},
		},
		{
			name:       "a published model not granted to the caller",
			data:       `{"name":"gpt-4o","share_scope":"none","ai_credentials":{"elitea_title":"azure-main"}}`,
			sharedOnly: true,
			match:      false,
			refused:    CredentialRow{ConfigurationID: rowShared, Title: "azure-main"},
			owner:      publicProject,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := &CallRowSet{}
			if got := admitModel(set, []byte(tc.data), callerProject, tc.sharedOnly, tc.request); got != tc.match {
				t.Fatalf("admitModel matched = %v, want %v", got, tc.match)
			}
			if tc.match && tc.admitted.ConfigurationID != "" && !set.Admits(tc.owner, tc.admitted) {
				t.Fatalf("the model's row %+v is not admitted", tc.admitted)
			}
			if set.Admits(tc.owner, tc.refused) {
				t.Fatalf("a row the model does not use %+v is admitted", tc.refused)
			}
		})
	}
}

func TestAdmitRoutingRow(t *testing.T) {
	callerGUID, otherGUID := callerProject.String(), otherProject.String()
	for _, tc := range []struct {
		name string
		data string
		want bool
	}{
		{"inline rule for every project", `{"cel":"true","targets":[{"provider":"anthropic","model":"c","weight":1}]}`, true},
		{"routing.rules array", `{"routing":{"rules":[{"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}]}}`, true},
		{"row scoped to the caller", `{"scope":{"project_ids":["` + callerGUID + `"]},"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}`, true},
		{"row scoped to another project", `{"scope":{"project_ids":["` + otherGUID + `"]},"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}`, false},
		{"rule scope overrides the row's", `{"scope":{"project_ids":["` + otherGUID + `"]},"rules":[{"project_ids":["` + callerGUID + `"],"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}]}`, true},
		{"rule scoped elsewhere under an open row", `{"rules":[{"scope":{"project_ids":["` + otherGUID + `"]},"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}]}`, false},
		// One entry that is not a GUID rejects the row in the gateway: it runs for nobody.
		{"an old number in the scope", `{"scope":{"project_ids":[` + "7" + `]},"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}`, false},
		{"a number as text in the scope", `{"scope":{"project_ids":["7"]},"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}`, false},
		{"a good entry beside a bad one", `{"scope":{"project_ids":["` + callerGUID + `","7"]},"cel":"true","targets":[{"provider":"anthropic","model":"c"}]}`, false},
		{"not JSON", `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := &CallRowSet{}
			admitRoutingRow(set, []byte(tc.data), callerProject)
			if got := set.Admits(callerProject, CredentialRow{ConfigurationID: rowOwn, Type: "anthropic"}); got != tc.want {
				t.Fatalf("anthropic rows admitted = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModelCandidates(t *testing.T) {
	got, provider := modelCandidates("openai/gpt-4o")
	if len(got) != 2 || got[0] != "openai/gpt-4o" || got[1] != "gpt-4o" || provider != "openai" {
		t.Fatalf("modelCandidates = %v, %q", got, provider)
	}
	got, provider = modelCandidates("gpt-4o")
	if len(got) != 1 || provider != "" {
		t.Fatalf("modelCandidates(bare) = %v, %q", got, provider)
	}
	if _, err := (&PostgresRows{}).CallRows(context.Background(), publicProject, callerProject, ""); err != nil {
		t.Fatalf("an empty model read the database: %v", err)
	}
}
