package llmproxy

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/workloadidentity"
)

// checkconnection_federation_test.go — keyless Bedrock and Azure OpenAI on
// the probe routes (issue #3887). A refused payload contacts no token
// endpoint; a refused exchange answers its named reason and never dials the
// provider.

func federatedProbeHandler(t *testing.T, kind workloadidentity.SourceKind, cloud http.HandlerFunc) (*Handler, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		cloud(w, r)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	for _, name := range []string{"aws", "azure", "gcp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("projected"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fed := workloadidentity.NewFederation(workloadidentity.FederationConfig{
		Source: workloadidentity.SourceConfig{Kind: kind, TokenDir: dir},
		Endpoints: &workloadidentity.Endpoints{
			AWSSTS:         func(string) string { return srv.URL + "/sts" },
			EntraToken:     func(string) string { return srv.URL + "/entra" },
			GoogleSTS:      srv.URL + "/gsts",
			IAMCredentials: func(string) string { return srv.URL + "/iam" },
		},
		HTTPClient: srv.Client(),
	})
	fed.BindEgress(func(string) bool { return true })
	h := newCheckConnectionHandler(fakeEgressPolicy{allow: true})
	WithWorkloadIdentity(true, probePublicProject, nil, fed)(h)
	return h, &calls
}

func TestCheckConnectionFederatedRefusals(t *testing.T) {
	bedrock := checkConnectionRequest{
		Type: "amazon_bedrock", AWSRegionName: "us-east-1", AuthMode: "workload_identity",
		AWSRoleARN: "arn:aws:iam::000000000000:role/elitea-bedrock",
	}
	bedrockWithKey := bedrock
	bedrockWithKey.AWSAccessKeyID = "AKIA"
	azureOpenAI := checkConnectionRequest{
		Type: "azure_open_ai", APIBase: "https://elitea.openai.azure.com", AuthMode: "workload_identity",
		AzureTenantID: "00000000-0000-0000-0000-00000000000a", AzureClientID: "00000000-0000-0000-0000-00000000000b",
	}
	azureWithKey := azureOpenAI
	azureWithKey.APIKey = "k"
	azureNoTenant := azureOpenAI
	azureNoTenant.AzureTenantID = ""
	cases := []struct {
		name    string
		kind    workloadidentity.SourceKind
		project string
		body    checkConnectionRequest
		reason  string
	}{
		{"bedrock tenant project", workloadidentity.SourceKubernetes, "7", bedrock, checkConnectionReasonWorkloadIdentityNotAllowed},
		{"bedrock with a key", workloadidentity.SourceKubernetes, probePublicProject, bedrockWithKey, checkConnectionReasonInvalidAuthMode},
		{"bedrock on an azure source", workloadidentity.SourceAzureManagedIdentity, probePublicProject, bedrock, checkConnectionReasonWorkloadIdentitySource},
		{"azure tenant project", workloadidentity.SourceKubernetes, "7", azureOpenAI, checkConnectionReasonWorkloadIdentityNotAllowed},
		{"azure with a key", workloadidentity.SourceKubernetes, probePublicProject, azureWithKey, checkConnectionReasonInvalidAuthMode},
		{"azure without a tenant", workloadidentity.SourceKubernetes, probePublicProject, azureNoTenant, checkConnectionReasonMissingFields},
		{"azure on an aws source", workloadidentity.SourceAWSIRSA, probePublicProject, azureOpenAI, checkConnectionReasonWorkloadIdentitySource},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, calls := federatedProbeHandler(t, tc.kind, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
			resp := doSignedCheckConnection(t, h, tc.project, tc.body)
			if resp.Success || resp.Reason != tc.reason {
				t.Fatalf("response = %+v, want %q", resp, tc.reason)
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("a refused probe contacted a token endpoint %d times", n)
			}
		})
	}
}

func TestCheckConnectionFederatedExchangeFailureIsNamed(t *testing.T) {
	for _, body := range []checkConnectionRequest{
		{Type: "amazon_bedrock", AWSRegionName: "us-east-1", AuthMode: "workload_identity",
			AWSRoleARN: "arn:aws:iam::000000000000:role/elitea-bedrock"},
		{Type: "azure_open_ai", APIBase: "https://elitea.openai.azure.com", AuthMode: "workload_identity",
			AzureTenantID: "00000000-0000-0000-0000-00000000000a", AzureClientID: "00000000-0000-0000-0000-00000000000b"},
	} {
		t.Run(body.Type, func(t *testing.T) {
			h, calls := federatedProbeHandler(t, workloadidentity.SourceKubernetes, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
			})
			resp := doSignedCheckConnection(t, h, probePublicProject, body)
			if resp.Success || resp.Reason != checkConnectionReasonWorkloadIdentityExchange {
				t.Fatalf("response = %+v, want %q", resp, checkConnectionReasonWorkloadIdentityExchange)
			}
			if calls.Load() != 1 {
				t.Errorf("token endpoint calls = %d, want 1", calls.Load())
			}
		})
	}
}
