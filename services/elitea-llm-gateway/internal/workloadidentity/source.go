package workloadidentity

// source.go — WHERE the gateway's own identity comes from (issue #3887).
//
// One source per deployment, chosen by the operator
// (GATEWAY_WORKLOAD_IDENTITY_SOURCE, chart llmGateway.workloadIdentity.source).
// Each source reads exactly the files, variables and link-local endpoints
// named below and nothing else. None of them is the AWS, Azure or Google
// SDK's implicit default chain: a chain that "finds something" is how a
// tenant credential once borrowed the platform's cloud account (issue #454),
// so every input here is one the operator configured on purpose.
//
// | source                  | reads                                                        |
// |-------------------------|--------------------------------------------------------------|
// | gcp                     | the GKE metadata server (ADC), as #1340 did                   |
// | kubernetes              | projected service-account token files, one per target         |
// | aws-irsa                | AWS_ROLE_ARN + AWS_WEB_IDENTITY_TOKEN_FILE                    |
// | aws-pod-identity        | AWS_CONTAINER_CREDENTIALS_FULL_URI (the agent only) + token   |
// | azure-workload-identity | AZURE_FEDERATED_TOKEN_FILE + AZURE_CLIENT_ID + AZURE_TENANT_ID |
// | azure-managed-identity  | Azure IMDS, optionally a user-assigned client id              |

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// SourceKind names the gateway's identity source.
type SourceKind string

// The six sources. SourceGCP is the default, so a deployment that armed the
// mode before the source existed keeps its meaning.
const (
	SourceGCP                   SourceKind = "gcp"
	SourceKubernetes            SourceKind = "kubernetes"
	SourceAWSIRSA               SourceKind = "aws-irsa"
	SourceAWSPodIdentity        SourceKind = "aws-pod-identity"
	SourceAzureWorkloadIdentity SourceKind = "azure-workload-identity"
	SourceAzureManagedIdentity  SourceKind = "azure-managed-identity"
)

// Target is the cloud a credential signs in to.
type Target string

// The three targets. The value is also the file name of the target's token
// under the kubernetes source's directory.
const (
	TargetAWS   Target = "aws"
	TargetAzure Target = "azure"
	TargetGCP   Target = "gcp"
)

// Environment variable names. The GATEWAY_* names are owned by the chart; the
// others are injected by the cloud's own webhook or agent.
const (
	EnvSource                  = "GATEWAY_WORKLOAD_IDENTITY_SOURCE"
	EnvTokenDir                = "GATEWAY_WORKLOAD_IDENTITY_TOKEN_DIR"
	EnvAWSAudience             = "GATEWAY_WORKLOAD_IDENTITY_AWS_AUDIENCE"
	EnvAzureAudience           = "GATEWAY_WORKLOAD_IDENTITY_AZURE_AUDIENCE"
	EnvManagedIdentityClientID = "GATEWAY_WORKLOAD_IDENTITY_AZURE_CLIENT_ID"

	EnvAWSRoleARN              = "AWS_ROLE_ARN"
	EnvAWSWebIdentityTokenFile = "AWS_WEB_IDENTITY_TOKEN_FILE"
	EnvAWSContainerURI         = "AWS_CONTAINER_CREDENTIALS_FULL_URI"
	EnvAWSContainerTokenFile   = "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"
	EnvAzureFederatedTokenFile = "AZURE_FEDERATED_TOKEN_FILE"
	EnvAzureClientID           = "AZURE_CLIENT_ID"
	EnvAzureTenantID           = "AZURE_TENANT_ID"
)

// Defaults.
const (
	DefaultTokenDir      = "/var/run/secrets/elitea.ai/workload-identity"
	DefaultAWSAudience   = "sts.amazonaws.com"
	DefaultAzureAudience = "api://AzureADTokenExchange"
)

// SourceConfig is the parsed source. Only the fields of Kind are set.
type SourceConfig struct {
	Kind SourceKind

	// gcp: the audiences of the Google ID tokens sent to AWS STS and Entra.
	AWSAudience   string
	AzureAudience string

	// kubernetes: the directory of the per-target token files.
	TokenDir string

	// aws-irsa.
	AWSRoleARN              string
	AWSWebIdentityTokenFile string

	// aws-pod-identity.
	PodIdentityURI       string
	PodIdentityTokenFile string

	// azure-workload-identity.
	AzureFederatedTokenFile string
	AzureClientID           string
	AzureTenantID           string

	// azure-managed-identity: empty = the system-assigned identity.
	ManagedIdentityClientID string
}

// ParseSourceKind reads GATEWAY_WORKLOAD_IDENTITY_SOURCE. Empty is gcp; any
// unknown value is refused, never read as a default.
func ParseSourceKind(raw string) (SourceKind, error) {
	switch k := SourceKind(strings.TrimSpace(raw)); k {
	case "":
		return SourceGCP, nil
	case SourceGCP, SourceKubernetes, SourceAWSIRSA, SourceAWSPodIdentity,
		SourceAzureWorkloadIdentity, SourceAzureManagedIdentity:
		return k, nil
	default:
		return "", fmt.Errorf("workloadidentity: %s must be one of gcp, kubernetes, aws-irsa, "+
			"aws-pod-identity, azure-workload-identity, azure-managed-identity", EnvSource)
	}
}

// SourceConfigFromEnv builds the source from the environment. It fails on an
// unknown source and on a source whose required inputs are missing or
// malformed, so a mistake stops the gateway at startup and not at the first
// chat. It reads no file and contacts nothing.
func SourceConfigFromEnv(getenv func(string) string) (SourceConfig, error) {
	kind, err := ParseSourceKind(getenv(EnvSource))
	if err != nil {
		return SourceConfig{}, err
	}
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	cfg := SourceConfig{Kind: kind}
	switch kind {
	case SourceGCP:
		cfg.AWSAudience = orDefault(get(EnvAWSAudience), DefaultAWSAudience)
		cfg.AzureAudience = orDefault(get(EnvAzureAudience), DefaultAzureAudience)
	case SourceKubernetes:
		cfg.TokenDir = orDefault(get(EnvTokenDir), DefaultTokenDir)
		if !filepath.IsAbs(cfg.TokenDir) {
			return SourceConfig{}, fmt.Errorf("workloadidentity: %s must be an absolute path", EnvTokenDir)
		}
	case SourceAWSIRSA:
		cfg.AWSRoleARN = get(EnvAWSRoleARN)
		cfg.AWSWebIdentityTokenFile = get(EnvAWSWebIdentityTokenFile)
		if cfg.AWSRoleARN == "" || cfg.AWSWebIdentityTokenFile == "" {
			return SourceConfig{}, fmt.Errorf("workloadidentity: source aws-irsa needs %s and %s "+
				"(annotate the gateway service account with eks.amazonaws.com/role-arn)",
				EnvAWSRoleARN, EnvAWSWebIdentityTokenFile)
		}
		if !ValidAWSRoleARN(cfg.AWSRoleARN) {
			return SourceConfig{}, fmt.Errorf("workloadidentity: %s is not an IAM role ARN", EnvAWSRoleARN)
		}
	case SourceAWSPodIdentity:
		cfg.PodIdentityURI = get(EnvAWSContainerURI)
		cfg.PodIdentityTokenFile = get(EnvAWSContainerTokenFile)
		if cfg.PodIdentityURI == "" || cfg.PodIdentityTokenFile == "" {
			return SourceConfig{}, fmt.Errorf("workloadidentity: source aws-pod-identity needs %s and %s "+
				"(create an EKS Pod Identity association for the gateway service account)",
				EnvAWSContainerURI, EnvAWSContainerTokenFile)
		}
		if err := checkPodIdentityURI(cfg.PodIdentityURI); err != nil {
			return SourceConfig{}, err
		}
	case SourceAzureWorkloadIdentity:
		cfg.AzureFederatedTokenFile = get(EnvAzureFederatedTokenFile)
		cfg.AzureClientID = get(EnvAzureClientID)
		cfg.AzureTenantID = get(EnvAzureTenantID)
		if cfg.AzureFederatedTokenFile == "" {
			return SourceConfig{}, fmt.Errorf("workloadidentity: source azure-workload-identity needs %s "+
				"(label the gateway pod azure.workload.identity/use=true)", EnvAzureFederatedTokenFile)
		}
		if (cfg.AzureClientID != "" && !ValidGUID(cfg.AzureClientID)) ||
			(cfg.AzureTenantID != "" && !ValidGUID(cfg.AzureTenantID)) {
			return SourceConfig{}, fmt.Errorf("workloadidentity: %s and %s must be GUIDs", EnvAzureClientID, EnvAzureTenantID)
		}
	case SourceAzureManagedIdentity:
		cfg.ManagedIdentityClientID = get(EnvManagedIdentityClientID)
		if cfg.ManagedIdentityClientID != "" && !ValidGUID(cfg.ManagedIdentityClientID) {
			return SourceConfig{}, fmt.Errorf("workloadidentity: %s must be a GUID", EnvManagedIdentityClientID)
		}
	}
	return cfg, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// podIdentityHosts are the EKS Pod Identity agent's addresses. The container
// credentials URI is an environment variable, and the AWS SDK would follow
// any URI there; the gateway sends the pod's authorization token to the agent
// and to nothing else.
var podIdentityHosts = map[string]bool{"169.254.170.23": true, "fd00:ec2::23": true}

// checkPodIdentityURI refuses any container credentials URI that is not the
// EKS Pod Identity agent over plain http on port 80.
func checkPodIdentityURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("workloadidentity: %s is not the EKS Pod Identity agent", EnvAWSContainerURI)
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip == nil || !podIdentityHosts[ip.String()] {
		return fmt.Errorf("workloadidentity: %s is not the EKS Pod Identity agent", EnvAWSContainerURI)
	}
	if p := u.Port(); p != "" && p != "80" {
		return fmt.Errorf("workloadidentity: %s is not the EKS Pod Identity agent", EnvAWSContainerURI)
	}
	return nil
}

// Supports reports whether this source can serve target. The matrix:
//
//	gcp                      aws, azure, gcp
//	kubernetes               aws, azure, gcp
//	aws-irsa, pod-identity   aws
//	azure-*                  azure
//
// Pairs outside it need a token the source cannot produce: an EKS Pod
// Identity credential is not an OIDC token, and an IRSA or AKS token carries
// its own cloud's audience. The kubernetes source is the cross-cloud route.
func (c SourceConfig) Supports(target Target) bool {
	switch c.Kind {
	case SourceGCP, SourceKubernetes:
		return target == TargetAWS || target == TargetAzure || target == TargetGCP
	case SourceAWSIRSA, SourceAWSPodIdentity:
		return target == TargetAWS
	case SourceAzureWorkloadIdentity, SourceAzureManagedIdentity:
		return target == TargetAzure
	default:
		return false
	}
}

// maxTokenFileBytes bounds a token file read. A Kubernetes service-account
// token is a few KiB; anything larger is not a token.
const maxTokenFileBytes = 64 << 10

// readTokenFile reads a token the kubelet (or a webhook) projected. It is
// read on EVERY exchange, never cached: the kubelet rotates the file, and a
// cached copy would expire under the gateway. The error names the file's
// role, never its content.
func readTokenFile(path string) (string, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("%w: the source token file cannot be read", ErrSourceToken)
	}
	defer func() { _ = f.Close() }()
	buf, err := io.ReadAll(io.LimitReader(f, maxTokenFileBytes+1))
	defer clear(buf)
	if err != nil {
		return "", fmt.Errorf("%w: the source token file cannot be read", ErrSourceToken)
	}
	if len(buf) > maxTokenFileBytes {
		return "", fmt.Errorf("%w: the source token file is too large", ErrSourceToken)
	}
	token := strings.TrimSpace(string(buf))
	if token == "" {
		return "", fmt.Errorf("%w: the source token file is empty", ErrSourceToken)
	}
	return token, nil
}
