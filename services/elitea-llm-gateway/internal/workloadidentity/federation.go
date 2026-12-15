package workloadidentity

// federation.go — keyless credentials for Amazon Bedrock, Azure OpenAI and
// Vertex AI outside GKE (issue #3887).
//
// The gateway proves who it is with a short-lived token from its SOURCE
// (source.go) and exchanges it with the model's cloud (the TARGET) for
// short-lived credentials:
//
//   - Bedrock: AWS STS AssumeRoleWithWebIdentity (and, for an EKS role that is
//     not the provider's role, a signed sts:AssumeRole into it) -> access key,
//     secret and session token. The account builds the bifrost key from them.
//   - Azure OpenAI: Entra client credentials with the source token as the
//     federated client assertion, or Azure IMDS for a managed identity -> an
//     access token for Cognitive Services, sent as the bearer.
//   - Vertex AI: Google STS token exchange against a Workload Identity
//     Federation provider, then an optional service-account impersonation.
//
// Rules:
//   - A failed exchange is ErrExchange (or ErrSourceToken / ErrEgress), never a
//     fallback to another identity.
//   - Every public endpoint is checked against the gateway's egress allowlist
//     BEFORE it is contacted, the same check a provider api_base gets. The
//     link-local identity endpoints (metadata servers, the Pod Identity agent)
//     are the pod's own and are opened by the chart's NetworkPolicy instead.
//   - Exchanged credentials are cached per provider credential until
//     RefreshBefore ahead of expiry (cache.go). They are never logged and never
//     part of an error: an error names the target and the step, and the log
//     line adds the HTTP status and the target's own error code.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Errors. Each carries a fixed text; callers map them to reasons with
// errors.Is.
var (
	// ErrSourceUnsupported: this gateway's source cannot serve the target, or
	// the credential lacks a field the source needs.
	ErrSourceUnsupported = errors.New("workload identity source cannot serve this credential")
	// ErrSourceToken: the source token could not be read or minted.
	ErrSourceToken = errors.New("workload identity source token unavailable")
	// ErrExchange: the target refused the exchange or could not be reached.
	ErrExchange = errors.New("workload identity exchange failed")
	// ErrEgress: a target endpoint is not on the egress allowlist.
	ErrEgress = errors.New("workload identity endpoint is not on the egress allowlist")
	// ErrInvalidField: a credential field is missing or malformed.
	ErrInvalidField = errors.New("invalid workload identity credential field")
)

// DefaultSessionName is the STS role session name when the row names none.
const DefaultSessionName = "elitea-llm-gateway"

// exchangeTimeout bounds one exchange round trip.
const exchangeTimeout = 15 * time.Second

// maxResponseBytes bounds a token endpoint's answer.
const maxResponseBytes = 64 << 10

// Endpoints are the URLs the exchanges use. Production uses
// DefaultEndpoints; tests point them at fake servers.
type Endpoints struct {
	AWSSTS          func(region string) string
	EntraToken      func(tenantID string) string
	AzureIMDS       string
	GoogleSTS       string
	IAMCredentials  func(serviceAccount string) string
	PodIdentityHTTP bool // tests only: allow a non-agent container credentials URI
}

// DefaultEndpoints returns the real endpoints.
func DefaultEndpoints() Endpoints {
	return Endpoints{
		AWSSTS: func(region string) string {
			return "https://sts." + region + ".amazonaws.com/"
		},
		EntraToken: func(tenantID string) string {
			return "https://login.microsoftonline.com/" + tenantID + "/oauth2/v2.0/token"
		},
		AzureIMDS: "http://169.254.169.254/metadata/identity/oauth2/token",
		GoogleSTS: "https://sts.googleapis.com/v1/token",
		IAMCredentials: func(sa string) string {
			return "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + sa + ":generateAccessToken"
		},
	}
}

// Federation performs the exchanges for one gateway process.
type Federation struct {
	source SourceConfig
	// ids mints Google ID tokens (source gcp only); nil otherwise.
	ids Tokens
	// public talks to the public token endpoints; linkLocal to the pod's
	// identity endpoints (no proxy).
	public, linkLocal *http.Client
	endpoints         Endpoints
	cache             *credentialCache
	now               func() time.Time
	logger            *slog.Logger
	// allow is the egress allowlist check. nil refuses every public endpoint:
	// an unbound gate is not an open one.
	allow func(rawURL string) bool
}

// FederationConfig configures NewFederation.
type FederationConfig struct {
	Source SourceConfig
	// IDTokens mints Google ID tokens for the gcp source.
	IDTokens Tokens
	// Endpoints overrides DefaultEndpoints (tests).
	Endpoints *Endpoints
	// HTTPClient overrides both clients (tests).
	HTTPClient *http.Client
	Now        func() time.Time
	Logger     *slog.Logger
}

// NewFederation builds the exchanger. It contacts nothing.
func NewFederation(cfg FederationConfig) *Federation {
	f := &Federation{
		source:    cfg.Source,
		ids:       cfg.IDTokens,
		endpoints: DefaultEndpoints(),
		now:       cfg.Now,
		logger:    cfg.Logger,
	}
	if cfg.Endpoints != nil {
		f.endpoints = *cfg.Endpoints
	}
	if f.now == nil {
		f.now = time.Now
	}
	if f.logger == nil {
		f.logger = slog.Default()
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if cfg.HTTPClient != nil {
		c := *cfg.HTTPClient
		c.CheckRedirect = noRedirect
		f.public, f.linkLocal = &c, &c
	} else {
		pub := http.DefaultTransport.(*http.Transport).Clone()
		ll := http.DefaultTransport.(*http.Transport).Clone()
		ll.Proxy = nil // the pod's own identity endpoint is never proxied
		f.public = &http.Client{Transport: pub, Timeout: exchangeTimeout, CheckRedirect: noRedirect}
		f.linkLocal = &http.Client{Transport: ll, Timeout: exchangeTimeout, CheckRedirect: noRedirect}
	}
	f.cache = newCredentialCache(f.now)
	return f
}

// BindEgress sets the egress allowlist check. The account binds its own gate,
// so the exchanges obey the same allowlist as provider traffic.
func (f *Federation) BindEgress(allow func(rawURL string) bool) {
	if f != nil {
		f.allow = allow
	}
}

// Source returns the configured source.
func (f *Federation) Source() SourceConfig {
	if f == nil {
		return SourceConfig{}
	}
	return f.source
}

// ---- requests ----------------------------------------------------------

// BedrockRequest is one amazon_bedrock credential's exchange inputs.
type BedrockRequest struct {
	// CacheKey identifies the provider credential (the gateway's Key ID).
	CacheKey    string
	RoleARN     string
	Region      string
	SessionName string
}

// AWSCredentials are temporary AWS credentials.
type AWSCredentials struct {
	AccessKeyID, SecretAccessKey, SessionToken string
	Expiry                                     time.Time
}

// AzureRequest is one azure_open_ai credential's exchange inputs.
type AzureRequest struct {
	CacheKey string
	TenantID string
	ClientID string
}

// VertexRequest is one vertex_ai credential's exchange inputs.
type VertexRequest struct {
	CacheKey       string
	Provider       string // WIF provider resource name
	ServiceAccount string // optional
}

// ---- validation (no network) -------------------------------------------

// CheckBedrock validates the request against the source. It contacts nothing.
func (f *Federation) CheckBedrock(r BedrockRequest) error {
	if !f.source.Supports(TargetAWS) {
		return fmt.Errorf("%w: source %s cannot sign in to AWS", ErrSourceUnsupported, f.source.Kind)
	}
	if !ValidAWSRegion(r.Region) {
		return fmt.Errorf("%w: aws_region_name", ErrInvalidField)
	}
	if r.SessionName != "" && !ValidAWSSessionName(r.SessionName) {
		return fmt.Errorf("%w: aws_role_session_name", ErrInvalidField)
	}
	switch {
	case r.RoleARN != "" && !ValidAWSRoleARN(r.RoleARN):
		return fmt.Errorf("%w: aws_role_arn", ErrInvalidField)
	case r.RoleARN == "" && (f.source.Kind == SourceGCP || f.source.Kind == SourceKubernetes):
		// Only an EKS source has a role of its own to fall back on.
		return fmt.Errorf("%w: aws_role_arn", ErrInvalidField)
	}
	return nil
}

// CheckAzure validates the request against the source.
func (f *Federation) CheckAzure(r AzureRequest) error {
	if !f.source.Supports(TargetAzure) {
		return fmt.Errorf("%w: source %s cannot sign in to Azure", ErrSourceUnsupported, f.source.Kind)
	}
	if r.TenantID != "" && !ValidGUID(r.TenantID) {
		return fmt.Errorf("%w: azure_tenant_id", ErrInvalidField)
	}
	if r.ClientID != "" && !ValidGUID(r.ClientID) {
		return fmt.Errorf("%w: azure_client_id", ErrInvalidField)
	}
	if f.source.Kind == SourceAzureManagedIdentity {
		return nil
	}
	tenant, client := f.azureIdentity(r)
	if tenant == "" {
		return fmt.Errorf("%w: azure_tenant_id", ErrInvalidField)
	}
	if client == "" {
		return fmt.Errorf("%w: azure_client_id", ErrInvalidField)
	}
	return nil
}

// CheckVertex validates the request against the source. On the gcp source a
// Vertex credential uses the pod's own Google identity (#1340), so it must
// name no federation provider; on the kubernetes source it must name one.
func (f *Federation) CheckVertex(r VertexRequest) error {
	if !f.source.Supports(TargetGCP) {
		return fmt.Errorf("%w: source %s cannot sign in to Google Cloud", ErrSourceUnsupported, f.source.Kind)
	}
	if r.ServiceAccount != "" && !ValidGoogleServiceAccount(r.ServiceAccount) {
		return fmt.Errorf("%w: vertex_service_account", ErrInvalidField)
	}
	if f.source.Kind == SourceGCP {
		if r.Provider != "" || r.ServiceAccount != "" {
			return fmt.Errorf("%w: on the gcp source vertex_ai uses the pod's Google identity; "+
				"clear vertex_workload_identity_provider and vertex_service_account", ErrSourceUnsupported)
		}
		return nil
	}
	if _, ok := NormalizeWIFProvider(r.Provider); !ok {
		return fmt.Errorf("%w: vertex_workload_identity_provider", ErrInvalidField)
	}
	return nil
}

// VertexUsesPodIdentity reports whether a vertex_ai credential on this source
// authenticates with the pod's Google identity (ADC) rather than federation.
func (f *Federation) VertexUsesPodIdentity() bool {
	return f != nil && f.source.Kind == SourceGCP
}

// DialSupported reports whether this source can mint the Google ID token an
// AI DIAL credential sends.
func (f *Federation) DialSupported() bool {
	return f != nil && f.source.Kind == SourceGCP
}

func (f *Federation) azureIdentity(r AzureRequest) (tenant, client string) {
	tenant, client = r.TenantID, r.ClientID
	if f.source.Kind == SourceAzureWorkloadIdentity {
		tenant = orDefault(tenant, f.source.AzureTenantID)
		client = orDefault(client, f.source.AzureClientID)
	}
	return tenant, client
}

// ---- exchanges ---------------------------------------------------------

// cacheKey binds a cache entry to the credential AND to every input of its
// exchange, so an edited row never reuses the old row's credentials.
func cacheKey(target Target, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(target))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Bedrock returns temporary AWS credentials for the request.
func (f *Federation) Bedrock(ctx context.Context, r BedrockRequest) (AWSCredentials, error) {
	if f == nil {
		return AWSCredentials{}, fmt.Errorf("%w: no federation is configured", ErrSourceUnsupported)
	}
	if err := f.CheckBedrock(r); err != nil {
		return AWSCredentials{}, err
	}
	if r.SessionName == "" {
		r.SessionName = DefaultSessionName
	}
	// The allowlist is checked on every call, not only on a cache miss: a
	// host removed from it stops cached credentials from being served too.
	if f.source.Kind != SourceAWSPodIdentity || r.RoleARN != "" {
		if err := f.checkEgress(ctx, TargetAWS, "STS", f.endpoints.AWSSTS(r.Region)); err != nil {
			return AWSCredentials{}, err
		}
	}
	key := cacheKey(TargetAWS, string(f.source.Kind), r.CacheKey, r.RoleARN, r.Region, r.SessionName)
	parts, exp, err := f.cache.get(ctx, key, func(ctx context.Context) (*material, error) {
		c, err := f.exchangeAWS(ctx, r)
		if err != nil {
			return nil, err
		}
		return newMaterial(c.Expiry, c.AccessKeyID, c.SecretAccessKey, c.SessionToken), nil
	})
	if err != nil {
		return AWSCredentials{}, err
	}
	return AWSCredentials{AccessKeyID: parts[0], SecretAccessKey: parts[1], SessionToken: parts[2], Expiry: exp}, nil
}

// AzureToken returns an Entra access token for Azure OpenAI.
func (f *Federation) AzureToken(ctx context.Context, r AzureRequest) (string, error) {
	if f == nil {
		return "", fmt.Errorf("%w: no federation is configured", ErrSourceUnsupported)
	}
	if err := f.CheckAzure(r); err != nil {
		return "", err
	}
	tenant, client := f.azureIdentity(r)
	if f.source.Kind != SourceAzureManagedIdentity {
		if err := f.checkEgress(ctx, TargetAzure, "EntraToken", f.endpoints.EntraToken(tenant)); err != nil {
			return "", err
		}
	}
	key := cacheKey(TargetAzure, string(f.source.Kind), r.CacheKey, tenant, client)
	parts, _, err := f.cache.get(ctx, key, func(ctx context.Context) (*material, error) {
		if f.source.Kind == SourceAzureManagedIdentity {
			return f.azureIMDS(ctx, orDefault(client, f.source.ManagedIdentityClientID))
		}
		return f.entra(ctx, tenant, client)
	})
	if err != nil {
		return "", err
	}
	return parts[0], nil
}

// VertexToken returns a Google access token through federation (kubernetes
// source). The gcp source has no exchange: use the ADC token instead.
func (f *Federation) VertexToken(ctx context.Context, r VertexRequest) (string, error) {
	if f == nil {
		return "", fmt.Errorf("%w: no federation is configured", ErrSourceUnsupported)
	}
	if err := f.CheckVertex(r); err != nil {
		return "", err
	}
	if f.source.Kind == SourceGCP {
		return "", fmt.Errorf("%w: the gcp source uses the pod's Google identity", ErrSourceUnsupported)
	}
	provider, _ := NormalizeWIFProvider(r.Provider)
	if err := f.checkEgress(ctx, TargetGCP, "GoogleSTS", f.endpoints.GoogleSTS); err != nil {
		return "", err
	}
	if r.ServiceAccount != "" {
		if err := f.checkEgress(ctx, TargetGCP, "GenerateAccessToken", f.endpoints.IAMCredentials(r.ServiceAccount)); err != nil {
			return "", err
		}
	}
	key := cacheKey(TargetGCP, string(f.source.Kind), r.CacheKey, provider, r.ServiceAccount)
	parts, _, err := f.cache.get(ctx, key, func(ctx context.Context) (*material, error) {
		return f.google(ctx, provider, r.ServiceAccount)
	})
	if err != nil {
		return "", err
	}
	return parts[0], nil
}

// subjectToken returns the source's OIDC token for target.
func (f *Federation) subjectToken(ctx context.Context, target Target) (string, error) {
	switch f.source.Kind {
	case SourceGCP:
		if f.ids == nil {
			return "", fmt.Errorf("%w: no Google token source", ErrSourceToken)
		}
		aud := f.source.AWSAudience
		if target == TargetAzure {
			aud = f.source.AzureAudience
		}
		tok, err := f.ids.IDToken(ctx, aud)
		if err != nil || strings.TrimSpace(tok) == "" {
			// The ADC error can quote the metadata server; it stays out of
			// the returned error.
			f.logger.WarnContext(ctx, "workload identity: could not mint the Google ID token",
				"target", string(target), "err", err)
			return "", fmt.Errorf("%w: the Google ID token could not be minted", ErrSourceToken)
		}
		return tok, nil
	case SourceKubernetes:
		return readTokenFile(f.source.TokenDir + "/" + string(target))
	case SourceAWSIRSA:
		return readTokenFile(f.source.AWSWebIdentityTokenFile)
	case SourceAzureWorkloadIdentity:
		return readTokenFile(f.source.AzureFederatedTokenFile)
	default:
		return "", fmt.Errorf("%w: source %s has no OIDC token", ErrSourceUnsupported, f.source.Kind)
	}
}

// checkEgress refuses a public endpoint the allowlist does not cover.
func (f *Federation) checkEgress(ctx context.Context, target Target, step, rawURL string) error {
	if f.allow != nil && f.allow(rawURL) {
		return nil
	}
	f.logger.WarnContext(ctx, "workload identity: token endpoint is not on the egress allowlist",
		"target", string(target), "step", step)
	return fmt.Errorf("%w: %s %s", ErrEgress, target, step)
}

// codePattern bounds what of a target's error code reaches a log line: the
// codes are short identifiers (InvalidIdentityToken, invalid_grant,
// PERMISSION_DENIED); anything else is dropped.
var codePattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func safeCode(code string) string {
	if codePattern.MatchString(code) {
		return code
	}
	return ""
}

// do sends req and returns the bounded body of a 2xx answer. Any other answer
// is ErrExchange; the log line gets the status and code(body), never the body.
func (f *Federation) do(
	ctx context.Context, client *http.Client, req *http.Request, target Target, step string,
	code func([]byte) string,
) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		f.logger.WarnContext(ctx, "workload identity: exchange request failed",
			"target", string(target), "step", step, "transport_error", true)
		return nil, fmt.Errorf("%w: %s %s: the endpoint could not be reached", ErrExchange, target, step)
	}
	defer func() { _ = resp.Body.Close() }()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		f.logger.WarnContext(ctx, "workload identity: exchange refused",
			"target", string(target), "step", step, "status", resp.StatusCode, "code", safeCode(code(body)))
		clear(body)
		return nil, fmt.Errorf("%w: %s %s: http %d", ErrExchange, target, step, resp.StatusCode)
	}
	if readErr != nil {
		clear(body)
		return nil, fmt.Errorf("%w: %s %s: the answer could not be read", ErrExchange, target, step)
	}
	return body, nil
}
