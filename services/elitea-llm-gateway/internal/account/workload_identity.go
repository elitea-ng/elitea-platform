// workload_identity.go — keyless PLATFORM credentials for vertex_ai and
// ai_dial (internal/workloadidentity has the token side).
//
// # The rule
//
// A credential whose `data.auth_mode` is "workload_identity" authenticates with
// the gateway pod's own Google identity. That is the exact thing the rest of
// this package refuses for a tenant: an empty key that lets bifrost fall back to
// ambient identity is how a tenant credential borrows the platform's cloud
// account (issue #454 for Bedrock; the Azure and Vertex branches of buildKey
// carry the same rule). So the mode is admitted only when BOTH hold:
//
//  1. the operator armed it: GATEWAY_WORKLOAD_IDENTITY_ENABLED=true;
//  2. the ROW is a platform credential: it was read from the public project's
//     schema AND its own `shared` column is true.
//
// (2) is decided from the row, not from the bifrost Key ID. The `shared:` prefix
// is written only for a cross-project read, so when the caller IS the public
// project its own rows carry no prefix, and a public row that is NOT shared can
// also arrive through the model-owner path of loadCredentials. Neither the
// prefix nor its absence says what the row is; ownerProjectID and shared do.
//
// Every other combination is refused with WORKLOAD_IDENTITY_NOT_ALLOWED before
// any secret is resolved. It is never a silent fallback to the key mode. A
// refused row is skipped on an unlinked request, so one platform row's state
// does not take the provider's other credentials down; a request whose model
// links that row fails with the reason.
//
// # How the token reaches the provider
//
//   - vertex_ai: buildKey gives bifrost a VertexKeyConfig with an EMPTY
//     AuthCredentials. bifrost v1.7.15 providers/vertex getAuthTokenSource then
//     calls google.FindDefaultCredentials with the cloud-platform scope.
//   - ai_dial: the gateway mints a Google-signed ID token for the credential's
//     audience and puts it on the request context under
//     azure.AzureAuthorizationTokenKey. bifrost's getAzureAuthHeaders sends that
//     value as `Authorization: Bearer`, ahead of api-key and ahead of
//     DefaultAzureCredential, on EVERY Azure route — the deployment route, the
//     OpenAI Responses route and the Anthropic Messages route all build their
//     headers through that one function.
//
// The context token is per REQUEST, not per key. bifrost would send it with
// whichever Azure key it selects (every key is built with Models ["*"], so
// bifrost has no per-model filter that could keep them apart), and a request
// that offered a tenant's own key beside a workload-identity key could send the
// platform's ID token to the tenant's endpoint. The one statement of which
// credential serves a model is the model row's link (credential_selector.go):
// a linked request reaches this file with exactly one credential.
// bindDialIdentityToken therefore serves a workload-identity DIAL key only
// when it is the ONLY key of the request, and refuses an unlinked request that
// would offer it beside another key (WORKLOAD_IDENTITY_CREDENTIAL_AMBIGUOUS):
// dropping either side would be a guess about which endpoint serves the model.
// It clears the context token on every Azure resolution that does not serve
// a workload-identity key.
//
// If the token cannot be minted the request FAILS with
// WORKLOAD_IDENTITY_TOKEN_UNAVAILABLE. Letting it through with no token would
// reach the empty-key branch of getAzureAuthHeaders, which is
// DefaultAzureCredential — the fallback this whole file exists to avoid.

package account

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/maximhq/bifrost/core/providers/azure"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/workloadidentity"
)

// WorkloadIdentityNotAllowedReason is the rejection reason for a
// workload-identity credential that the two conditions above do not admit.
const WorkloadIdentityNotAllowedReason = "WORKLOAD_IDENTITY_NOT_ALLOWED"

// ErrWorkloadIdentityNotAllowed carries WorkloadIdentityNotAllowedReason.
var ErrWorkloadIdentityNotAllowed = errors.New(WorkloadIdentityNotAllowedReason)

// WorkloadIdentityTokenUnavailableReason is the rejection reason when the
// gateway could not mint the ID token a workload-identity DIAL credential needs.
const WorkloadIdentityTokenUnavailableReason = "WORKLOAD_IDENTITY_TOKEN_UNAVAILABLE"

// ErrWorkloadIdentityTokenUnavailable carries
// WorkloadIdentityTokenUnavailableReason.
var ErrWorkloadIdentityTokenUnavailable = errors.New(WorkloadIdentityTokenUnavailableReason)

// WorkloadIdentityAmbiguousReason is the rejection reason for an unlinked
// Azure request whose credential set holds a workload-identity DIAL key beside
// another key: nothing says which one serves the requested model.
const WorkloadIdentityAmbiguousReason = "WORKLOAD_IDENTITY_CREDENTIAL_AMBIGUOUS"

// ErrWorkloadIdentityAmbiguous carries WorkloadIdentityAmbiguousReason.
var ErrWorkloadIdentityAmbiguous = errors.New(WorkloadIdentityAmbiguousReason)

// WorkloadIdentitySourceUnsupportedReason is the rejection reason for a
// keyless row this gateway's source cannot serve (issue #3887): a target the
// source has no token for, or a field the source needs.
const WorkloadIdentitySourceUnsupportedReason = "WORKLOAD_IDENTITY_SOURCE_UNSUPPORTED"

// ErrWorkloadIdentitySourceUnsupported carries
// WorkloadIdentitySourceUnsupportedReason.
var ErrWorkloadIdentitySourceUnsupported = errors.New(WorkloadIdentitySourceUnsupportedReason)

// WorkloadIdentityExchangeFailedReason is the rejection reason when the
// target cloud refused the exchange or could not be reached. It is
// retry-safe: nothing is cached for a failed exchange.
const WorkloadIdentityExchangeFailedReason = "WORKLOAD_IDENTITY_EXCHANGE_FAILED"

// ErrWorkloadIdentityExchangeFailed carries WorkloadIdentityExchangeFailedReason.
var ErrWorkloadIdentityExchangeFailed = errors.New(WorkloadIdentityExchangeFailedReason)

// InvalidAuthModeReason is the rejection reason for a credential whose
// auth_mode is unknown, or that is ambiguous: a workload-identity row that also
// stores the key it claims not to use.
const InvalidAuthModeReason = "INVALID_CREDENTIAL_AUTH_MODE"

// ErrInvalidAuthMode carries InvalidAuthModeReason.
var ErrInvalidAuthMode = errors.New(InvalidAuthModeReason)

// WorkloadIdentityEnabled reports whether the operator armed the mode. The
// governance status route publishes it so the admin screen can say why a saved
// keyless provider is refused.
func (a *EliteaAccount) WorkloadIdentityEnabled() bool {
	return a != nil && a.workloadIdentityEnabled
}

// isPlatformCredential reports whether a row is a platform credential: read
// from the public project's schema, with its own `shared` column true.
func (a *EliteaAccount) isPlatformCredential(c credential) bool {
	return a.publicProjectID != "" && c.ownerProjectID == a.publicProjectID && c.shared
}

// admitWorkloadIdentity decides a credential's auth mode. It returns true for
// an admitted workload-identity credential, false for a key-mode one, and an
// error for every refusal. It reads row fields only, resolves no secret and
// contacts nothing.
func (a *EliteaAccount) admitWorkloadIdentity(provider schemas.ModelProvider, c credential) (bool, error) {
	mode, known := workloadidentity.ParseAuthMode(c.authMode)
	if !known {
		return false, fmt.Errorf("%w: unknown auth_mode", ErrInvalidAuthMode)
	}
	if mode == workloadidentity.AuthModeKey {
		return false, nil
	}
	switch {
	case provider == schemas.Vertex && c.configType == "vertex_ai":
		// Ambiguity is refused, not resolved. A row that holds a service-account
		// document AND asks for the pod identity has two answers to "who calls
		// Google", and picking either one silently is a guess about billing.
		if c.vertexCredentialsRef != "" {
			return false, fmt.Errorf("%w: a workload_identity credential must not carry vertex_credentials", ErrInvalidAuthMode)
		}
	case provider == schemas.Azure && c.configType == DialCredentialType,
		provider == schemas.Azure && c.configType == AzureOpenAICredentialType:
		if c.apiKeyRef != "" {
			return false, fmt.Errorf("%w: a workload_identity credential must not carry api_key", ErrInvalidAuthMode)
		}
	case provider == schemas.Bedrock && c.configType == BedrockCredentialType:
		if c.awsAccessKeyID != "" || c.awsSecretAccessKeyRef != "" {
			return false, fmt.Errorf("%w: a workload_identity credential must not carry "+
				"aws_access_key_id or aws_secret_access_key", ErrInvalidAuthMode)
		}
	default:
		return false, fmt.Errorf("%w: auth_mode workload_identity is supported for vertex_ai, ai_dial, "+
			"azure_open_ai and amazon_bedrock only", ErrWorkloadIdentityNotAllowed)
	}
	if !a.workloadIdentityEnabled {
		return false, fmt.Errorf("%w: GATEWAY_WORKLOAD_IDENTITY_ENABLED is not true", ErrWorkloadIdentityNotAllowed)
	}
	if !a.isPlatformCredential(c) {
		return false, fmt.Errorf("%w: only a shared credential of the public project may use workload identity",
			ErrWorkloadIdentityNotAllowed)
	}
	if err := a.checkWorkloadIdentitySource(c); err != nil {
		return false, err
	}
	return true, nil
}

// Credential types with a keyless mode besides vertex_ai and ai_dial.
const (
	AzureOpenAICredentialType = "azure_open_ai"
	BedrockCredentialType     = "amazon_bedrock"
)

// checkWorkloadIdentitySource refuses a row this gateway's source cannot
// serve, or whose keyless fields are missing or malformed. It contacts
// nothing.
func (a *EliteaAccount) checkWorkloadIdentitySource(c credential) error {
	f := a.federation
	if f == nil {
		return fmt.Errorf("%w: no workload identity source is configured", ErrWorkloadIdentitySourceUnsupported)
	}
	var err error
	switch c.configType {
	case "vertex_ai":
		err = f.CheckVertex(vertexRequest(c))
	case DialCredentialType:
		if !f.DialSupported() {
			err = fmt.Errorf("%w: ai_dial needs the gcp source (a Google ID token)", workloadidentity.ErrSourceUnsupported)
		}
	case AzureOpenAICredentialType:
		err = f.CheckAzure(azureRequest(c))
	case BedrockCredentialType:
		err = f.CheckBedrock(bedrockRequest(c))
	}
	return federationError(err)
}

func bedrockRequest(c credential) workloadidentity.BedrockRequest {
	return workloadidentity.BedrockRequest{
		CacheKey: c.ownerProjectID + "/" + c.keyID, RoleARN: c.awsRoleARN,
		Region: c.awsRegion, SessionName: c.awsRoleSessionName,
	}
}

func azureRequest(c credential) workloadidentity.AzureRequest {
	return workloadidentity.AzureRequest{
		CacheKey: c.ownerProjectID + "/" + c.keyID, TenantID: c.azureTenantID, ClientID: c.azureClientID,
	}
}

func vertexRequest(c credential) workloadidentity.VertexRequest {
	return workloadidentity.VertexRequest{
		CacheKey: c.ownerProjectID + "/" + c.keyID, Provider: c.vertexWIFProvider, ServiceAccount: c.vertexSA,
	}
}

// federationError maps a workloadidentity error onto this package's named
// reasons. The workloadidentity texts are fixed and carry no secret, so the
// detail is kept.
func federationError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, workloadidentity.ErrSourceUnsupported):
		return fmt.Errorf("%w: %v", ErrWorkloadIdentitySourceUnsupported, err)
	case errors.Is(err, workloadidentity.ErrInvalidField):
		return fmt.Errorf("%w: %v", ErrIncompleteCredential, err)
	case errors.Is(err, workloadidentity.ErrSourceToken):
		return fmt.Errorf("%w: %v", ErrWorkloadIdentityTokenUnavailable, err)
	case errors.Is(err, workloadidentity.ErrEgress):
		return fmt.Errorf("%w: %v", ErrEgressNotAllowed, err)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %w", ErrWorkloadIdentityExchangeFailed, err)
	default:
		return fmt.Errorf("%w: %v", ErrWorkloadIdentityExchangeFailed, err)
	}
}

// bearerFunc mints the bearer token of one keyless Azure key.
type bearerFunc func(ctx context.Context) (string, error)

// prepareWorkloadIdentity runs the exchange an admitted keyless row needs and
// records its result on c (Bedrock, Vertex) or in bearers (Azure, minted when
// the request's one key is known).
func (a *EliteaAccount) prepareWorkloadIdentity(
	ctx context.Context, provider schemas.ModelProvider, c *credential,
	bearers map[string]bearerFunc, dialAudiences map[string]string,
) error {
	f := a.federation
	if f == nil {
		return fmt.Errorf("%w: no workload identity source is configured", ErrWorkloadIdentitySourceUnsupported)
	}
	switch {
	case provider == schemas.Bedrock:
		creds, err := f.Bedrock(ctx, bedrockRequest(*c))
		if err != nil {
			return federationError(err)
		}
		c.awsSession = &creds
	case provider == schemas.Vertex:
		if f.VertexUsesPodIdentity() {
			c.vertexPodIdentity = true
			return nil
		}
		// The gateway's own exchange runs first, so a refused federation
		// fails here with a named reason and not inside bifrost.
		if _, err := f.VertexToken(ctx, vertexRequest(*c)); err != nil {
			return federationError(err)
		}
		doc, err := f.VertexExternalAccount(ctx, vertexRequest(*c))
		if err != nil {
			return federationError(err)
		}
		c.vertexExternalAccount = doc
	case provider == schemas.Azure && c.configType == DialCredentialType:
		audience := dialAudiences[c.keyID]
		bearers[c.keyID] = func(ctx context.Context) (string, error) {
			return a.mintDialIDToken(ctx, audience)
		}
	case provider == schemas.Azure && c.configType == AzureOpenAICredentialType:
		req := azureRequest(*c)
		bearers[c.keyID] = func(ctx context.Context) (string, error) {
			token, err := f.AzureToken(ctx, req)
			if err != nil {
				return "", federationError(err)
			}
			return token, nil
		}
	}
	return nil
}

// mintDialIDToken mints the Google ID token of a keyless DIAL key.
func (a *EliteaAccount) mintDialIDToken(ctx context.Context, audience string) (string, error) {
	if a.identityTokens == nil {
		return "", fmt.Errorf("%w: no token source is configured", ErrWorkloadIdentityTokenUnavailable)
	}
	token, err := a.identityTokens.IDToken(ctx, audience)
	if err != nil || strings.TrimSpace(token) == "" {
		// The error can name the metadata server's answer; it is logged and
		// never returned to the caller, whose error names the reason only.
		a.logger.WarnContext(ctx, "could not mint the workload-identity ID token",
			"reason", WorkloadIdentityTokenUnavailableReason, "err", err)
		return "", ErrWorkloadIdentityTokenUnavailable
	}
	return token, nil
}

// bindAzureBearer puts the bearer token of the one keyless Azure key (an AI
// DIAL Google ID token, or an Entra access token for Azure OpenAI) on the
// request context.
//
// bearers maps the Key ID of every keyless Azure key in keys to its minter. It
// is empty for a request that serves none, and then any token a previous
// resolution of this request left on the context is cleared: a fallback to
// another Azure credential must not inherit it.
func (a *EliteaAccount) bindAzureBearer(
	ctx context.Context, projectID string, keys []schemas.Key, bearers map[string]bearerFunc,
) ([]schemas.Key, error) {
	bctx, _ := ctx.(*schemas.BifrostContext)
	if len(bearers) == 0 {
		clearDialIdentityToken(bctx)
		return keys, nil
	}

	if len(keys) > 1 {
		// Only an UNLINKED request gets here: a linked one was narrowed to the
		// one credential its model names. bifrost would pick among these keys
		// by its own rotation, and the context token would ride whichever it
		// picked (see the file header). Nothing says which credential serves
		// the requested model, so the request is refused rather than guessed.
		clearDialIdentityToken(bctx)
		a.logger.WarnContext(ctx, "rejected request: a workload-identity Azure credential is offered beside other "+
			"credentials; link the model to one credential",
			"reason", WorkloadIdentityAmbiguousReason,
			"error_code", gatewaycodes.CodeWorkloadIdentityAmbiguous,
			"provider", string(schemas.Azure),
			"project_id", projectID, "keys", len(keys))
		return nil, fmt.Errorf("account: %w: link the model to one credential", ErrWorkloadIdentityAmbiguous)
	}

	key := keys[0]
	mint := bearers[key.ID]
	if bctx == nil {
		// Nothing to carry the token on. Sending the key without it reaches
		// DefaultAzureCredential, so this refuses.
		return nil, fmt.Errorf("account: credential %s: %w: no request context carries the token",
			key.ID, ErrWorkloadIdentityTokenUnavailable)
	}
	if mint == nil {
		return nil, fmt.Errorf("account: credential %s: %w: no token minter", key.ID, ErrWorkloadIdentityTokenUnavailable)
	}
	token, err := mint(ctx)
	if err != nil || strings.TrimSpace(token) == "" {
		if err == nil {
			err = ErrWorkloadIdentityTokenUnavailable
		}
		reason := credentialRejectionReason(err)
		a.logger.WarnContext(ctx, "rejected provider credential: could not obtain the workload-identity token",
			"reason", reason,
			"error_code", gatewaycodes.ErrorCodeForAccountReason(reason),
			"provider", string(schemas.Azure),
			"project_id", projectID,
			"key_id", key.ID,
		)
		clearDialIdentityToken(bctx)
		return nil, fmt.Errorf("account: credential %s: %w", key.ID, err)
	}
	bctx.SetValue(azure.AzureAuthorizationTokenKey, token)
	return keys, nil
}

// clearDialIdentityToken removes a context token this package set earlier in
// the same request. It writes only when a value is there, so an ordinary
// request is left exactly as it was.
func clearDialIdentityToken(bctx *schemas.BifrostContext) {
	if bctx == nil {
		return
	}
	if v, _ := bctx.Value(azure.AzureAuthorizationTokenKey).(string); v != "" {
		bctx.SetValue(azure.AzureAuthorizationTokenKey, "")
	}
}
