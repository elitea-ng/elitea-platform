package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/providers/azure"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/workloadidentity"
)

// workload_identity_federation_test.go — keyless Bedrock, Azure OpenAI and
// federated Vertex AI rows through GetKeysForProvider (issue #3887).
//
// The fake cloud answers STS, Entra and Google STS. Every refusal asserts
// that it contacted NOTHING: a refusal that still exchanged a token has
// already lent the platform identity.

type fakeCloud struct {
	server *httptest.Server
	calls  atomic.Int32
	fail   atomic.Bool
	dir    string
}

func newFakeCloud(t *testing.T) *fakeCloud {
	t.Helper()
	c := &fakeCloud{dir: t.TempDir()}
	for _, target := range []string{"aws", "azure", "gcp"} {
		if err := os.WriteFile(filepath.Join(c.dir, target), []byte("projected-token"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.calls.Add(1)
		_, _ = io.ReadAll(r.Body)
		if c.fail.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/sts/"):
			_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials>`+
				`<AccessKeyId>ASIAEXCHANGED</AccessKeyId><SecretAccessKey>exchanged-secret</SecretAccessKey>`+
				`<SessionToken>exchanged-session</SessionToken><Expiration>%s</Expiration></Credentials>`+
				`</AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case strings.HasPrefix(r.URL.Path, "/entra/"):
			_, _ = io.WriteString(w, `{"access_token":"entra-access-token","expires_in":3600}`)
		case r.URL.Path == "/gsts":
			_, _ = io.WriteString(w, `{"access_token":"google-federated","expires_in":3600}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(c.server.Close)
	return c
}

func (c *fakeCloud) federation(kind workloadidentity.SourceKind) *workloadidentity.Federation {
	base := c.server.URL
	return workloadidentity.NewFederation(workloadidentity.FederationConfig{
		Source: workloadidentity.SourceConfig{Kind: kind, TokenDir: c.dir},
		Endpoints: &workloadidentity.Endpoints{
			AWSSTS:         func(region string) string { return base + "/sts/" + region },
			EntraToken:     func(tenant string) string { return base + "/entra/" + tenant },
			GoogleSTS:      base + "/gsts",
			IAMCredentials: func(sa string) string { return base + "/iam/" + sa },
		},
		HTTPClient: c.server.Client(),
	})
}

func fedAccount(t *testing.T, enabled bool, fed *workloadidentity.Federation, bySchema map[string][][]any) *EliteaAccount {
	t.Helper()
	a, err := New(fakeResolved(Config{
		DB:                      &fakeDB{bySchema: bySchema},
		PublicProjectID:         publicProject,
		WorkloadIdentityEnabled: enabled,
		Federation:              fed,
	}, &fakeResolver{}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

func bedrockWIData() map[string]any {
	return map[string]any{
		"auth_mode": "workload_identity", "aws_region_name": "eu-west-1",
		"aws_role_arn": "arn:aws:iam::000000000000:role/elitea-bedrock",
	}
}

func azureWIData() map[string]any {
	return map[string]any{
		"auth_mode": "workload_identity", "api_base": "https://elitea.openai.azure.com",
		"azure_tenant_id": "00000000-0000-0000-0000-00000000000a",
		"azure_client_id": "00000000-0000-0000-0000-00000000000b",
	}
}

func vertexFedData() map[string]any {
	d := vertexWIData()
	d["vertex_workload_identity_provider"] = "projects/000000/locations/global/workloadIdentityPools/pool-1/providers/prov-1"
	return d
}

type fedCase struct {
	name     string
	provider schemas.ModelProvider
	row      func(shared bool) []any
}

var fedCases = []fedCase{
	{"bedrock", schemas.Bedrock, func(s bool) []any { return wiRow("b-1", "amazon_bedrock", s, bedrockWIData()) }},
	{"azure_open_ai", schemas.Azure, func(s bool) []any { return wiRow("z-1", "azure_open_ai", s, azureWIData()) }},
	{"vertex federated", schemas.Vertex, func(s bool) []any { return wiRow("v-1", "vertex_ai", s, vertexFedData()) }},
}

// TestFederatedModesArePlatformOnly: every new mode is refused for a tenant
// row, an unshared public row, and with the flag off — before any exchange.
func TestFederatedModesArePlatformOnly(t *testing.T) {
	for _, fc := range fedCases {
		for _, tc := range []struct {
			name     string
			enabled  bool
			bySchema func(row []any) map[string][][]any
			shared   bool
			caller   string
		}{
			{"flag off", false, func(r []any) map[string][][]any { return map[string][][]any{publicProject: {r}} }, true, callerProject},
			{"tenant row", true, func(r []any) map[string][][]any { return map[string][][]any{callerProject: {r}} }, true, callerProject},
			{"unshared public row", true, func(r []any) map[string][][]any { return map[string][][]any{publicProject: {r}} }, false, publicProject},
		} {
			t.Run(fc.name+"/"+tc.name, func(t *testing.T) {
				cloud := newFakeCloud(t)
				a := fedAccount(t, tc.enabled, cloud.federation(workloadidentity.SourceKubernetes), tc.bySchema(fc.row(tc.shared)))
				ctx := bifrostCtx(tc.caller)
				keys, err := a.GetKeysForProvider(ctx, fc.provider)
				if !errors.Is(err, ErrWorkloadIdentityNotAllowed) || len(keys) != 0 {
					t.Fatalf("keys=%d err=%v, want WORKLOAD_IDENTITY_NOT_ALLOWED", len(keys), err)
				}
				if n := cloud.calls.Load(); n != 0 {
					t.Errorf("a refused row contacted the cloud %d times", n)
				}
				if v, _ := ctx.Value(azure.AzureAuthorizationTokenKey).(string); v != "" {
					t.Error("a refused row left a context token")
				}
			})
		}
	}
}

func TestFederatedBedrockBuildsTheKeyFromTheExchange(t *testing.T) {
	cloud := newFakeCloud(t)
	a := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("b-1", "amazon_bedrock", true, bedrockWIData())}})
	keys, err := a.GetKeysForProvider(bifrostCtx(callerProject), schemas.Bedrock)
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys=%d err=%v", len(keys), err)
	}
	cfg := keys[0].BedrockKeyConfig
	if cfg == nil || cfg.AccessKey.Val != "ASIAEXCHANGED" || cfg.SecretKey.Val != "exchanged-secret" ||
		cfg.SessionToken == nil || cfg.SessionToken.Val != "exchanged-session" || cfg.Region == nil || cfg.Region.Val != "eu-west-1" {
		t.Fatalf("BedrockKeyConfig = %+v", cfg)
	}
	// bifrost must not run an AssumeRole of its own from the pod's chain.
	if cfg.RoleARN != nil || cfg.RoleSessionName != nil {
		t.Error("the key carries a RoleARN: bifrost would assume it from its ambient chain")
	}
	if keys[0].Value.Val != "" {
		t.Error("the key value must stay empty")
	}
}

func TestFederatedBedrockRefusalsAreNamed(t *testing.T) {
	withKey := bedrockWIData()
	withKey["aws_access_key_id"] = "AKIA-STORED"
	noRole := bedrockWIData()
	delete(noRole, "aws_role_arn")
	badRegion := bedrockWIData()
	badRegion["aws_region_name"] = "us-east-1.attacker.example"
	cases := []struct {
		name string
		kind workloadidentity.SourceKind
		data map[string]any
		fail bool
		want error
	}{
		{"stored access key", workloadidentity.SourceKubernetes, withKey, false, ErrInvalidAuthMode},
		{"azure source", workloadidentity.SourceAzureWorkloadIdentity, bedrockWIData(), false, ErrWorkloadIdentitySourceUnsupported},
		{"no role off EKS", workloadidentity.SourceKubernetes, noRole, false, ErrIncompleteCredential},
		{"bad region", workloadidentity.SourceKubernetes, badRegion, false, ErrIncompleteCredential},
		{"exchange refused", workloadidentity.SourceKubernetes, bedrockWIData(), true, ErrWorkloadIdentityExchangeFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cloud := newFakeCloud(t)
			cloud.fail.Store(tc.fail)
			a := fedAccount(t, true, cloud.federation(tc.kind),
				map[string][][]any{publicProject: {wiRow("b-1", "amazon_bedrock", true, tc.data)}})
			keys, err := a.GetKeysForProvider(bifrostCtx(callerProject), schemas.Bedrock)
			if !errors.Is(err, tc.want) || len(keys) != 0 {
				t.Fatalf("keys=%d err=%v, want %v", len(keys), err, tc.want)
			}
			if got := credentialRejectionReason(err); got != strings.TrimSpace(tc.want.Error()) {
				t.Errorf("reason = %q, want %q", got, tc.want.Error())
			}
			if !tc.fail && cloud.calls.Load() != 0 {
				t.Error("a row refused before the exchange contacted the cloud")
			}
		})
	}
}

// TestBedrockKeyModeIncompleteStillRefused pins #454 beside the new mode: a
// key-mode Bedrock row without its key is refused, never built empty.
func TestBedrockKeyModeIncompleteStillRefused(t *testing.T) {
	cloud := newFakeCloud(t)
	data := map[string]any{"auth_mode": "key", "aws_region_name": "eu-west-1",
		"aws_role_arn": "arn:aws:iam::000000000000:role/elitea-bedrock"}
	a := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("b-1", "amazon_bedrock", true, data)}})
	keys, err := a.GetKeysForProvider(bifrostCtx(callerProject), schemas.Bedrock)
	if !errors.Is(err, ErrIncompleteCredential) || len(keys) != 0 || cloud.calls.Load() != 0 {
		t.Fatalf("keys=%d err=%v calls=%d, want INCOMPLETE_PROVIDER_CREDENTIAL and no exchange", len(keys), err, cloud.calls.Load())
	}
}

// TestBuildKeyRefusesAKeylessBedrockRowWithoutExchangedCredentials: buildKey
// itself refuses an admitted keyless row whose exchange left any part empty.
func TestBuildKeyRefusesAKeylessBedrockRowWithoutExchangedCredentials(t *testing.T) {
	for _, s := range []*workloadidentity.AWSCredentials{
		nil,
		{AccessKeyID: "A", SecretAccessKey: "S"},
		{AccessKeyID: "A", SessionToken: "T"},
		{SecretAccessKey: "S", SessionToken: "T"},
	} {
		c := credential{keyID: "b", awsRegion: "us-east-1", workloadIdentity: true, awsSession: s}
		if _, err := buildKey(schemas.Bedrock, c, "", "", ""); !errors.Is(err, ErrIncompleteCredential) {
			t.Errorf("session %+v: err = %v, want INCOMPLETE_PROVIDER_CREDENTIAL", s, err)
		}
	}
}

func TestFederatedAzureOpenAIBindsTheEntraToken(t *testing.T) {
	cloud := newFakeCloud(t)
	a := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("z-1", "azure_open_ai", true, azureWIData())}})
	ctx := bifrostCtx(callerProject)
	keys, err := a.GetKeysForProvider(ctx, schemas.Azure)
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys=%d err=%v", len(keys), err)
	}
	if keys[0].Value.Val != "" || keys[0].AzureKeyConfig == nil || keys[0].AzureKeyConfig.Endpoint.Val != "https://elitea.openai.azure.com" {
		t.Fatalf("key = %+v", keys[0])
	}
	if v, _ := ctx.Value(azure.AzureAuthorizationTokenKey).(string); v != "entra-access-token" {
		t.Errorf("context token = %q, want the Entra token", v)
	}

	// A refused exchange is named and leaves no token behind.
	cloud2 := newFakeCloud(t)
	cloud2.fail.Store(true)
	a2 := fedAccount(t, true, cloud2.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("z-1", "azure_open_ai", true, azureWIData())}})
	ctx2 := bifrostCtx(callerProject)
	if _, err := a2.GetKeysForProvider(ctx2, schemas.Azure); !errors.Is(err, ErrWorkloadIdentityExchangeFailed) {
		t.Fatalf("err = %v, want WORKLOAD_IDENTITY_EXCHANGE_FAILED", err)
	}
	if v, _ := ctx2.Value(azure.AzureAuthorizationTokenKey).(string); v != "" {
		t.Error("a failed exchange left a context token")
	}
}

// TestFederatedAzureBesideAnotherKeyIsAmbiguous: the context token reaches
// every key bifrost picks, so a keyless Azure OpenAI key is served alone.
func TestFederatedAzureBesideAnotherKeyIsAmbiguous(t *testing.T) {
	cloud := newFakeCloud(t)
	keyed := map[string]any{"api_base": "https://tenant.openai.azure.com", "api_key": "tenant-literal-key"}
	a := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes), map[string][][]any{
		publicProject: {wiRow("z-1", "azure_open_ai", true, azureWIData())},
		callerProject: {wiRow("z-2", "azure_open_ai", false, keyed)},
	})
	ctx := bifrostCtx(callerProject)
	if _, err := a.GetKeysForProvider(ctx, schemas.Azure); !errors.Is(err, ErrWorkloadIdentityAmbiguous) {
		t.Fatalf("err = %v, want WORKLOAD_IDENTITY_CREDENTIAL_AMBIGUOUS", err)
	}
	if cloud.calls.Load() != 0 {
		t.Error("an ambiguous request exchanged a token")
	}
}

func TestFederatedVertexHandsBifrostAnExplicitConfiguration(t *testing.T) {
	cloud := newFakeCloud(t)
	a := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("v-1", "vertex_ai", true, vertexFedData())}})
	keys, err := a.GetKeysForProvider(bifrostCtx(callerProject), schemas.Vertex)
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys=%d err=%v", len(keys), err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(keys[0].VertexKeyConfig.AuthCredentials.Val), &doc); err != nil {
		t.Fatalf("AuthCredentials is not the external account document: %v", err)
	}
	if doc["type"] != "external_account" || !strings.HasSuffix(fmt.Sprint(doc["audience"]), "/providers/prov-1") {
		t.Errorf("document = %v", doc)
	}
	if cloud.calls.Load() != 1 {
		t.Errorf("calls = %d, want the gateway's own exchange first", cloud.calls.Load())
	}

	// A refused exchange fails with its name, before bifrost sees a key.
	cloud.fail.Store(true)
	b := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("v-2", "vertex_ai", true, vertexFedData())}})
	if _, err := b.GetKeysForProvider(bifrostCtx(callerProject), schemas.Vertex); !errors.Is(err, ErrWorkloadIdentityExchangeFailed) {
		t.Fatalf("err = %v, want WORKLOAD_IDENTITY_EXCHANGE_FAILED", err)
	}

	// Without a federation provider off GKE the row is incomplete, never the
	// empty (ambient) configuration.
	c := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("v-3", "vertex_ai", true, vertexWIData())}})
	if _, err := c.GetKeysForProvider(bifrostCtx(callerProject), schemas.Vertex); !errors.Is(err, ErrIncompleteCredential) {
		t.Fatalf("err = %v, want INCOMPLETE_PROVIDER_CREDENTIAL", err)
	}
}

func TestDialNeedsTheGCPSource(t *testing.T) {
	cloud := newFakeCloud(t)
	a := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes),
		map[string][][]any{publicProject: {wiRow("d-1", DialCredentialType, true, dialWIData("https://dial.example.com"))}})
	if _, err := a.GetKeysForProvider(bifrostCtx(callerProject), schemas.Azure); !errors.Is(err, ErrWorkloadIdentitySourceUnsupported) {
		t.Fatalf("err = %v, want WORKLOAD_IDENTITY_SOURCE_UNSUPPORTED", err)
	}
}

// TestFederatedEgressRefusal: the token endpoint obeys the account's own
// egress allowlist.
func TestFederatedEgressRefusal(t *testing.T) {
	cloud := newFakeCloud(t)
	a, err := New(fakeResolved(Config{
		DB:                      &fakeDB{bySchema: map[string][][]any{publicProject: {wiRow("b-1", "amazon_bedrock", true, bedrockWIData())}}},
		PublicProjectID:         publicProject,
		WorkloadIdentityEnabled: true,
		Federation:              cloud.federation(workloadidentity.SourceKubernetes),
		EgressAllowlist:         []string{"bedrock-runtime.eu-west-1.amazonaws.com"},
	}, &fakeResolver{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetKeysForProvider(bifrostCtx(callerProject), schemas.Bedrock); !errors.Is(err, ErrEgressNotAllowed) {
		t.Fatalf("err = %v, want EGRESS_HOST_NOT_ALLOWED", err)
	}
	if cloud.calls.Load() != 0 {
		t.Error("a refused token endpoint was contacted")
	}
}

// TestFailedExchangeIsSkippedOnAnUnlinkedRequest (review of #3887): a keyless
// row whose exchange fails does not take the provider's other credentials
// down on an unlinked request; a request whose model links that row gets the
// named refusal.
func TestFailedExchangeIsSkippedOnAnUnlinkedRequest(t *testing.T) {
	keyMode := wiRow("key-1", "amazon_bedrock", false, map[string]any{
		"aws_access_key_id": "AKIA-TENANT", "aws_secret_access_key": "tenant-literal-secret", "aws_region_name": "eu-west-1",
	})
	rows := map[string][][]any{
		publicProject: {wiRow("b-1", "amazon_bedrock", true, bedrockWIData())},
		callerProject: {keyMode},
	}
	cloud := newFakeCloud(t)
	cloud.fail.Store(true)
	a := fedAccount(t, true, cloud.federation(workloadidentity.SourceKubernetes), rows)
	keys, err := a.GetKeysForProvider(bifrostCtx(callerProject), schemas.Bedrock)
	if err != nil || len(keys) != 1 || keys[0].ID != "key-1" {
		t.Fatalf("unlinked: keys=%+v err=%v, want the key-mode row with the keyless row skipped", keys, err)
	}

	ctx := ctxWithLink(callerProject, LinkedCredential{ProjectID: publicProject, ConfigID: "b-1", Title: "b-1"})
	keys, err = a.GetKeysForProvider(ctx, schemas.Bedrock)
	if !errors.Is(err, ErrWorkloadIdentityExchangeFailed) || len(keys) != 0 {
		t.Fatalf("linked: keys=%+v err=%v, want the named exchange refusal", keys, err)
	}
}
