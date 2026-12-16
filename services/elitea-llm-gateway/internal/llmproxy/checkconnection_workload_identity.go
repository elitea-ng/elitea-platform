package llmproxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/workloadidentity"
)

// checkconnection_workload_identity.go — keyless PLATFORM credentials on the
// probe routes (POST /llm/v1/check_connection and /llm/v1/list_provider_models).
//
// The request path admits auth_mode=workload_identity only for a shared row of
// the public project, with GATEWAY_WORKLOAD_IDENTITY_ENABLED=true
// (internal/account/workload_identity.go). A probe has no row: it tests a
// payload. So the probe applies the same two conditions to what it CAN verify:
//
//  1. the operator flag, as the account reads it;
//  2. the SIGNED project of the request is the public project. elitea-main
//     signs the stored check of a platform provider as the public project, and
//     so a tenant's MODEL test whose credential it resolved, on the server, to
//     the shared keyless row of the public project — the row the runtime
//     serves to every project (modelProbeSigningProject). It refuses
//     auth_mode=workload_identity in every caller-supplied payload before a
//     probe is sent. The signed header is the one fact here that a caller
//     cannot choose; a body field saying "this is a platform credential" would
//     be one it can.
//
// Without (2), any project could probe with a keyless payload and an api_base
// of its choosing, and the gateway would mint a Google-signed ID token for that
// host — the platform's identity, handed to the tenant's server.
//
// The tokens come from ADC (workloadidentity.ADC). The ADC clients do not use
// the probe client: the probe client refuses link-local addresses, and on GKE
// the metadata server IS a link-local address. That refusal stays for every
// tenant-named destination; only the gateway's own identity fetch reaches the
// metadata server.
//
// The token is minted AFTER every destination passed the egress allowlist, so
// a refused destination never causes a token to exist.

// Reasons on the checkConnectionResponse contract.
const (
	checkConnectionReasonWorkloadIdentityNotAllowed = "workload_identity_not_allowed"
	checkConnectionReasonWorkloadIdentityToken      = "workload_identity_token_unavailable"
	checkConnectionReasonInvalidAuthMode            = "invalid_auth_mode"
	// #3887: the gateway's source cannot serve this type, and the target
	// refused (or could not complete) the exchange.
	checkConnectionReasonWorkloadIdentitySource   = "workload_identity_source_unsupported"
	checkConnectionReasonWorkloadIdentityExchange = "workload_identity_exchange_failed"
)

// probeWorkloadIdentity is the Handler's view of the mode. The zero value
// refuses every keyless probe.
type probeWorkloadIdentity struct {
	enabled         bool
	publicProjectID string
	tokens          workloadidentity.Tokens
	federation      *workloadidentity.Federation
}

// admitProbeAuthMode decides the payload's auth mode BEFORE any target is
// resolved. It sets req.keyless for an admitted keyless payload and returns a
// field error for every refusal. A key-mode payload passes untouched.
func (h *Handler) admitProbeAuthMode(r *http.Request, req *checkConnectionRequest) *checkConnectionFieldError {
	mode, known := workloadidentity.ParseAuthMode(req.AuthMode)
	if !known {
		return &checkConnectionFieldError{
			reason: checkConnectionReasonInvalidAuthMode,
			detail: "auth_mode must be key or workload_identity",
		}
	}
	if mode == workloadidentity.AuthModeKey {
		return nil
	}
	if fe := probeKeylessKeyFields(req); fe != nil {
		return fe
	}
	wi := h.workloadIdentity
	if !wi.enabled || wi.federation == nil {
		return &checkConnectionFieldError{
			reason: checkConnectionReasonWorkloadIdentityNotAllowed,
			detail: "workload identity is not enabled on this gateway",
		}
	}
	if wi.publicProjectID == "" || identityFromHeaders(r.Header).projectID != wi.publicProjectID {
		return &checkConnectionFieldError{
			reason: checkConnectionReasonWorkloadIdentityNotAllowed,
			detail: "only a platform credential may use workload identity",
		}
	}
	var err error
	f := wi.federation
	switch req.Type {
	case "vertex_ai":
		err = f.CheckVertex(probeVertexRequest(*req))
		if err == nil && f.VertexUsesPodIdentity() && wi.tokens == nil {
			err = workloadidentity.ErrSourceToken
		}
	case "ai_dial":
		if !f.DialSupported() || wi.tokens == nil {
			err = fmt.Errorf("%w: ai_dial needs the gcp source", workloadidentity.ErrSourceUnsupported)
		}
	case "azure_open_ai":
		err = f.CheckAzure(probeAzureRequest(*req))
	case "amazon_bedrock":
		err = f.CheckBedrock(probeBedrockRequest(*req))
	}
	if err != nil {
		return probeFederationError(err)
	}
	req.keyless = true
	return nil
}

// probeKeylessKeyFields refuses a keyless payload that still carries the key
// it claims not to use, and a type with no keyless mode.
func probeKeylessKeyFields(req *checkConnectionRequest) *checkConnectionFieldError {
	carries := ""
	switch req.Type {
	case "vertex_ai":
		if strings.TrimSpace(string(req.VertexCredentials)) != "" {
			carries = "vertex_credentials"
		}
	case "ai_dial", "azure_open_ai":
		if strings.TrimSpace(req.APIKey) != "" {
			carries = "api_key"
		}
	case "amazon_bedrock":
		if strings.TrimSpace(req.AWSAccessKeyID) != "" || strings.TrimSpace(req.AWSSecretAccessKey) != "" ||
			strings.TrimSpace(req.AWSSessionToken) != "" {
			carries = "aws_access_key_id or aws_secret_access_key"
		}
	default:
		return &checkConnectionFieldError{
			reason: checkConnectionReasonWorkloadIdentityNotAllowed,
			detail: "workload identity is supported for vertex_ai, ai_dial, azure_open_ai and amazon_bedrock only",
		}
	}
	if carries != "" {
		return &checkConnectionFieldError{
			reason: checkConnectionReasonInvalidAuthMode,
			detail: "a workload_identity credential must not carry " + carries,
		}
	}
	return nil
}

// probeCacheKey keys the probe's exchanges apart from the /llm path's: a
// probe tests a payload, not a stored row.
const probeCacheKey = "check_connection"

func probeBedrockRequest(req checkConnectionRequest) workloadidentity.BedrockRequest {
	return workloadidentity.BedrockRequest{
		CacheKey: probeCacheKey, RoleARN: strings.TrimSpace(req.AWSRoleARN),
		Region: strings.TrimSpace(req.AWSRegionName), SessionName: strings.TrimSpace(req.AWSRoleSessionName),
	}
}

func probeAzureRequest(req checkConnectionRequest) workloadidentity.AzureRequest {
	return workloadidentity.AzureRequest{
		CacheKey: probeCacheKey, TenantID: strings.TrimSpace(req.AzureTenantID), ClientID: strings.TrimSpace(req.AzureClientID),
	}
}

func probeVertexRequest(req checkConnectionRequest) workloadidentity.VertexRequest {
	return workloadidentity.VertexRequest{
		CacheKey: probeCacheKey, Provider: strings.TrimSpace(req.VertexWIFProvider),
		ServiceAccount: strings.TrimSpace(req.VertexServiceAccount),
	}
}

// probeFederationError maps a workloadidentity error onto the probe
// vocabulary. The detail is fixed text; it never carries a value.
func probeFederationError(err error) *checkConnectionFieldError {
	switch {
	case errors.Is(err, workloadidentity.ErrInvalidField):
		field := strings.TrimSpace(strings.TrimPrefix(err.Error(), workloadidentity.ErrInvalidField.Error()+":"))
		return &checkConnectionFieldError{
			reason: checkConnectionReasonMissingFields,
			detail: "this credential is missing a valid " + field,
		}
	case errors.Is(err, workloadidentity.ErrSourceUnsupported):
		return &checkConnectionFieldError{
			reason: checkConnectionReasonWorkloadIdentitySource,
			detail: "this gateway's workload identity source cannot sign in to this provider",
		}
	case errors.Is(err, workloadidentity.ErrEgress):
		return &checkConnectionFieldError{
			reason: checkConnectionReasonEgress,
			detail: "a token endpoint is not on the egress allowlist",
		}
	case errors.Is(err, workloadidentity.ErrSourceToken):
		return &checkConnectionFieldError{
			reason: checkConnectionReasonWorkloadIdentityToken,
			detail: "the gateway could not obtain a token from its workload identity",
		}
	default:
		return &checkConnectionFieldError{
			reason: checkConnectionReasonWorkloadIdentityExchange,
			detail: "the cloud refused the workload identity exchange",
		}
	}
}

// mintProbeToken obtains what an admitted keyless payload authenticates with:
// req.bearer for Vertex AI and the Azure types, the AWS key fields for
// Bedrock. It is a no-op for a key-mode payload. It runs after every
// destination passed the egress allowlist; the federation checks its own
// token endpoints against the same allowlist.
//
// No error text from a token source or a token endpoint reaches the caller:
// either can quote the answer. The log line names the reason only.
func (h *Handler) mintProbeToken(ctx context.Context, req *checkConnectionRequest) *checkConnectionFieldError {
	if !req.keyless {
		return nil
	}
	wi := h.workloadIdentity
	var (
		token string
		err   error
	)
	switch req.Type {
	case "vertex_ai":
		if wi.federation.VertexUsesPodIdentity() {
			token, err = wi.tokens.AccessToken(ctx)
			if err != nil {
				err = workloadidentity.ErrSourceToken
			}
		} else {
			token, err = wi.federation.VertexToken(ctx, probeVertexRequest(*req))
		}
	case "ai_dial":
		audience, aerr := workloadidentity.Audience(req.APIBase, req.TokenAudience)
		if aerr != nil {
			return &checkConnectionFieldError{reason: checkConnectionReasonMissingBase}
		}
		token, err = wi.tokens.IDToken(ctx, audience)
		if err != nil {
			err = workloadidentity.ErrSourceToken
		}
	case "azure_open_ai":
		token, err = wi.federation.AzureToken(ctx, probeAzureRequest(*req))
	case "amazon_bedrock":
		var creds workloadidentity.AWSCredentials
		creds, err = wi.federation.Bedrock(ctx, probeBedrockRequest(*req))
		if err == nil {
			req.AWSAccessKeyID, req.AWSSecretAccessKey, req.AWSSessionToken =
				creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken
			return nil
		}
	}
	if err == nil && strings.TrimSpace(token) == "" {
		err = workloadidentity.ErrSourceToken
	}
	if err != nil {
		fe := probeFederationError(err)
		h.logger.WarnContext(ctx, "check_connection: could not obtain the workload-identity credential",
			"type", req.Type, "reason", fe.reason)
		return fe
	}
	req.bearer = token
	return nil
}

// azureAuthHeaders is the auth header of an Azure-shaped probe: the minted
// bearer for an admitted keyless DIAL payload, the api-key header otherwise.
// It mirrors bifrost's getAzureAuthHeaders, where a context token takes
// precedence over the key.
func azureAuthHeaders(req checkConnectionRequest) map[string]string {
	if req.bearer != "" {
		return map[string]string{"Authorization": "Bearer " + req.bearer}
	}
	return apiKeyHeader(req.APIKey)
}
