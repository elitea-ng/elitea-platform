// Package gatewaycodes defines typed refusal constants, error codes, and gRPC
// ErrorInfo mappings internal to elitea-llm-gateway (FU-303).
//
// Keeping these types in one internal package lets account, llmproxy, and
// grpcapi share non-blank provider, reason, and error_code values across
// structured logs, OpenAI-shaped HTTP responses, OTel spans, and gRPC status
// details/trailers without leaking caller prompts, keys, or upstream URLs.
package gatewaycodes

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Domain is the errdetails.ErrorInfo domain emitted by elitea-llm-gateway.
const Domain = "elitea.gateway.v1"

// Fallback provider labels used when a refusal happens before a provider is
// resolved or on gateway-local boundaries.
const (
	ProviderGateway = "gateway"
	ProviderUnknown = "unknown"
)

// Policy refusal codes and reasons.
const (
	CodeModelNotPermitted   = "model_not_permitted"
	ReasonModelNotPermitted = "MODEL_NOT_PERMITTED"

	CodeMCPServerNotPermitted   = "mcp_server_not_permitted"
	ReasonMCPServerNotPermitted = "MCP_SERVER_NOT_PERMITTED"

	CodeRateLimitExceeded         = "rate_limit_exceeded"
	ReasonPolicyRateLimitExceeded = "POLICY_RATE_LIMIT_EXCEEDED"

	CodeGuardrailBlocked   = "guardrail_blocked"
	ReasonGuardrailBlocked = "GUARDRAIL_BLOCKED"

	CodeGuardrailUnavailable   = "guardrail_unavailable"
	ReasonGuardrailUnavailable = "GUARDRAIL_UNAVAILABLE"

	CodeCircularRouting   = "circular_routing_detected"
	ReasonCircularRouting = "CIRCULAR_ROUTING_DETECTED"

	CodeBudgetExceeded   = "budget_exceeded"
	ReasonBudgetExceeded = "BUDGET_EXCEEDED"

	CodeLoopBreaker   = "loop_breaker_open"
	ReasonLoopBreaker = "LOOP_BREAKER_OPEN"

	CodeBudgetServiceUnavailable   = "nats_unavailable"
	ReasonBudgetServiceUnavailable = "BUDGET_SERVICE_UNAVAILABLE"
)

// Identity refusal codes and reasons.
const (
	// CodeUserIDUnreadable refuses a request that names a user whose id is not
	// the canonical GUID of a user. A request that names no user is not
	// refused for it.
	CodeUserIDUnreadable   = "user_id_unreadable"
	ReasonUserIDUnreadable = "USER_ID_UNREADABLE"
)

// Egress and credential refusal codes and reasons.
const (
	// The provider secret source is elitea-main (issue #2974).
	CodeCredentialResolverUnavailable   = "credential_resolver_unavailable"
	ReasonCredentialResolverUnavailable = "CREDENTIAL_RESOLVER_UNAVAILABLE"

	CodeCredentialNotPermitted   = "credential_not_permitted"
	ReasonCredentialNotPermitted = "CREDENTIAL_NOT_PERMITTED"

	CodeCredentialSecretUnresolved   = "credential_secret_unresolved"
	ReasonCredentialSecretUnresolved = "CREDENTIAL_SECRET_UNRESOLVED"

	CodeEgressNotAllowed   = "egress_not_allowed"
	ReasonEgressNotAllowed = "EGRESS_HOST_NOT_ALLOWED"

	CodeEgressPolicyUnconfigured   = "egress_policy_unconfigured"
	ReasonEgressPolicyUnconfigured = "EGRESS_POLICY_UNCONFIGURED"

	CodeSelfReferentialCredential   = "self_referential_credential"
	ReasonSelfReferentialCredential = "SELF_REFERENTIAL_CREDENTIAL"

	CodeIncompleteCredential   = "incomplete_provider_credential"
	ReasonIncompleteCredential = "INCOMPLETE_PROVIDER_CREDENTIAL"

	CodeLiteralCredential   = "literal_provider_credential"
	ReasonLiteralCredential = "LITERAL_PROVIDER_CREDENTIAL"

	CodeUnsupportedAPIBase   = "unsupported_credential_api_base"
	ReasonUnsupportedAPIBase = "UNSUPPORTED_CREDENTIAL_API_BASE"

	CodeDialProtocolUnroutable   = "dial_protocol_unroutable"
	ReasonDialProtocolUnroutable = "DIAL_PROTOCOL_UNROUTABLE"

	CodeWorkloadIdentityNotAllowed   = "workload_identity_not_allowed"
	ReasonWorkloadIdentityNotAllowed = "WORKLOAD_IDENTITY_NOT_ALLOWED"

	CodeWorkloadIdentityTokenUnavailable   = "workload_identity_token_unavailable"
	ReasonWorkloadIdentityTokenUnavailable = "WORKLOAD_IDENTITY_TOKEN_UNAVAILABLE"

	CodeWorkloadIdentitySourceUnsupported   = "workload_identity_source_unsupported"
	ReasonWorkloadIdentitySourceUnsupported = "WORKLOAD_IDENTITY_SOURCE_UNSUPPORTED"

	CodeWorkloadIdentityExchangeFailed   = "workload_identity_exchange_failed"
	ReasonWorkloadIdentityExchangeFailed = "WORKLOAD_IDENTITY_EXCHANGE_FAILED"

	CodeWorkloadIdentityAmbiguous   = "workload_identity_credential_ambiguous"
	ReasonWorkloadIdentityAmbiguous = "WORKLOAD_IDENTITY_CREDENTIAL_AMBIGUOUS"

	CodeInvalidCredentialAuthMode   = "invalid_credential_auth_mode"
	ReasonInvalidCredentialAuthMode = "INVALID_CREDENTIAL_AUTH_MODE"
)

// gRPC boundary refusal codes and reasons.
const (
	CodeUnauthenticated      = "unauthenticated"
	ReasonClientCertRequired = "MTLS_CLIENT_CERT_REQUIRED"

	CodeForbidden          = "forbidden"
	ReasonClientNotAllowed = "MTLS_CLIENT_NOT_ALLOWED"

	CodeServiceUnavailable = "service_unavailable"
	ReasonGatewayDraining  = "GATEWAY_DRAINING"

	CodeInvalidRequest       = "invalid_request_error"
	ReasonInvalidGRPCRequest = "INVALID_GRPC_REQUEST"

	CodeAborted          = "aborted"
	ReasonHandlerAborted = "HANDLER_ABORTED"

	CodeInternalPanic   = "internal.panic"
	ReasonInternalPanic = "INTERNAL_PANIC"

	CodeResponseTooLarge   = "response_too_large"
	ReasonResponseTooLarge = "RESPONSE_TOO_LARGE"
)

// maxTokenBytes bounds token fields emitted into logs, spans, and gRPC
// ErrorInfo metadata so arbitrary free text cannot propagate.
// MaxSupportRefBytes bounds x-elitea-support-ref across HTTP, logs, and gRPC
// metadata/ErrorInfo.
const (
	maxTokenBytes      = 64
	MaxSupportRefBytes = 128
)

// ValidSupportRef reports whether s is a non-empty bounded support reference
// composed solely of safe identifier bytes ([A-Za-z0-9_.:-]).
func ValidSupportRef(s string) bool {
	if s == "" || len(s) > MaxSupportRefBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_', c == '-', c == '.', c == ':':
		default:
			return false
		}
	}
	return true
}

// Refusal describes one typed gateway refusal with non-blank provider, reason,
// and error_code fields across HTTP, gRPC, and structured logs.
type Refusal struct {
	HTTPStatus int
	ErrorType  string
	ErrorCode  string
	Reason     string
	Provider   string
	GRPCCode   codes.Code
	Message    string
}

// WithProvider returns a copy of r with a normalized non-blank provider.
func (r Refusal) WithProvider(provider string) Refusal {
	r.Provider = NormalizeProvider(provider)
	return r
}

// NonBlankProvider returns r.Provider sanitized as a token, or ProviderGateway.
func (r Refusal) NonBlankProvider() string {
	return NormalizeProvider(r.Provider)
}

// NonBlankReason returns r.Reason sanitized as a token, falling back through
// ErrorCode and ErrorType so it is never blank.
func (r Refusal) NonBlankReason() string {
	if s := Token(r.Reason); s != "" {
		return s
	}
	if s := Token(r.ErrorCode); s != "" {
		return s
	}
	if s := Token(r.ErrorType); s != "" {
		return s
	}
	return "GATEWAY_REFUSAL"
}

// NonBlankErrorCode returns r.ErrorCode sanitized as a token, falling back to
// ErrorType or "gateway_error" so it is never blank.
func (r Refusal) NonBlankErrorCode() string {
	if s := Token(r.ErrorCode); s != "" {
		return s
	}
	if s := Token(r.ErrorType); s != "" {
		return s
	}
	return "gateway_error"
}

// GRPCStatus returns a gRPC *status.Status carrying an errdetails.ErrorInfo
// attachment with non-blank Domain, Reason, provider, error_code, and optional
// support_ref metadata.
func (r Refusal) GRPCStatus(supportRef string) *status.Status {
	code := r.GRPCCode
	if code == codes.OK {
		code = codes.Unknown
	}
	st := status.New(code, r.Message)
	meta := map[string]string{
		"provider":   r.NonBlankProvider(),
		"error_code": r.NonBlankErrorCode(),
	}
	if ValidSupportRef(supportRef) {
		meta["support_ref"] = supportRef
	}
	detailed, err := st.WithDetails(&errdetails.ErrorInfo{
		Reason:   r.NonBlankReason(),
		Domain:   Domain,
		Metadata: meta,
	})
	if err != nil {
		return st
	}
	return detailed
}

// NormalizeProvider returns a bounded, safe provider token, defaulting to
// ProviderGateway when empty.
func NormalizeProvider(provider string) string {
	trimmed := strings.TrimSpace(provider)
	if trimmed == "" {
		return ProviderGateway
	}
	tok := Token(trimmed)
	if tok == "" {
		return ProviderGateway
	}
	return tok
}

// Token keeps an identifier only when it is a short token
// ([A-Za-z0-9_.:/[\]-], at most maxTokenBytes). Anything else is replaced with
// "redacted" so free text, prompts, or secrets never reach logs or trailers.
func Token(value string) string {
	if value == "" {
		return ""
	}
	if len(value) > maxTokenBytes {
		return "redacted"
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_', c == '.', c == ':', c == '-', c == '/', c == '[', c == ']':
		default:
			return "redacted"
		}
	}
	return value
}

var accountRefusals = []Refusal{
	{
		HTTPStatus: http.StatusBadGateway,
		ErrorType:  "service_unavailable",
		ErrorCode:  CodeCredentialResolverUnavailable,
		Reason:     ReasonCredentialResolverUnavailable,
		GRPCCode:   codes.Unavailable,
		Message:    "the provider credential service did not answer",
	},
	{
		HTTPStatus: http.StatusForbidden,
		ErrorType:  "permission_error",
		ErrorCode:  CodeCredentialNotPermitted,
		Reason:     ReasonCredentialNotPermitted,
		GRPCCode:   codes.PermissionDenied,
		Message:    "the provider credential is not permitted for this call",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeCredentialSecretUnresolved,
		Reason:     ReasonCredentialSecretUnresolved,
		GRPCCode:   codes.FailedPrecondition,
		Message:    "the provider credential secret does not resolve",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeEgressNotAllowed,
		Reason:     ReasonEgressNotAllowed,
		GRPCCode:   codes.PermissionDenied,
		Message:    "provider credential endpoint host is not allowed by the gateway egress policy",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeSelfReferentialCredential,
		Reason:     ReasonSelfReferentialCredential,
		GRPCCode:   codes.InvalidArgument,
		Message:    "provider credential endpoint points back to the gateway origin",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeIncompleteCredential,
		Reason:     ReasonIncompleteCredential,
		GRPCCode:   codes.FailedPrecondition,
		Message:    "provider credential configuration is incomplete",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeLiteralCredential,
		Reason:     ReasonLiteralCredential,
		GRPCCode:   codes.FailedPrecondition,
		Message:    "provider credential holds its secret in plain text; store it as a project secret",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeUnsupportedAPIBase,
		Reason:     ReasonUnsupportedAPIBase,
		GRPCCode:   codes.InvalidArgument,
		Message:    "provider credential api_base is unsupported",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeDialProtocolUnroutable,
		Reason:     ReasonDialProtocolUnroutable,
		GRPCCode:   codes.InvalidArgument,
		Message:    "model dial protocol cannot be routed on this credential",
	},
	{
		HTTPStatus: http.StatusForbidden,
		ErrorType:  "permission_error",
		ErrorCode:  CodeWorkloadIdentityNotAllowed,
		Reason:     ReasonWorkloadIdentityNotAllowed,
		GRPCCode:   codes.PermissionDenied,
		Message:    "workload identity authentication is not allowed for this credential",
	},
	{
		HTTPStatus: http.StatusServiceUnavailable,
		ErrorType:  "service_unavailable",
		ErrorCode:  CodeWorkloadIdentityTokenUnavailable,
		Reason:     ReasonWorkloadIdentityTokenUnavailable,
		GRPCCode:   codes.Unavailable,
		Message:    "workload identity token is temporarily unavailable",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeWorkloadIdentitySourceUnsupported,
		Reason:     ReasonWorkloadIdentitySourceUnsupported,
		GRPCCode:   codes.FailedPrecondition,
		Message:    "the gateway's workload identity source cannot serve this credential",
	},
	{
		HTTPStatus: http.StatusBadGateway,
		ErrorType:  "api_error",
		ErrorCode:  CodeWorkloadIdentityExchangeFailed,
		Reason:     ReasonWorkloadIdentityExchangeFailed,
		GRPCCode:   codes.Unavailable,
		Message:    "the cloud refused or could not complete the workload identity exchange",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeWorkloadIdentityAmbiguous,
		Reason:     ReasonWorkloadIdentityAmbiguous,
		GRPCCode:   codes.FailedPrecondition,
		Message:    "workload identity credential selection is ambiguous",
	},
	{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		ErrorCode:  CodeInvalidCredentialAuthMode,
		Reason:     ReasonInvalidCredentialAuthMode,
		GRPCCode:   codes.InvalidArgument,
		Message:    "provider credential auth_mode is invalid",
	},
}

// LookupAccountReason maps an account rejection message (as wrapped into a
// BifrostError by bifrost/core key selection) to its typed Refusal without
// leaking internal credential IDs or endpoint hosts.
func LookupAccountReason(errMsg string) (Refusal, bool) {
	for _, r := range accountRefusals {
		if strings.Contains(errMsg, r.Reason) {
			return r, true
		}
	}
	return Refusal{}, false
}

// ErrorCodeForAccountReason returns the typed error_code for an account
// rejection reason, falling back to a lowercased token when unrecognized.
func ErrorCodeForAccountReason(reason string) string {
	for _, r := range accountRefusals {
		if r.Reason == reason {
			return r.ErrorCode
		}
	}
	tok := Token(strings.ToLower(strings.TrimSpace(reason)))
	if tok == "" {
		return "credential_rejected"
	}
	return tok
}

type refusalRecorderKey struct{}
type resolvedProviderKey struct{}

// RefusalRecorder captures the first typed refusal emitted while serving an
// in-process request so grpcapi can attach provider/reason/error_code to OTel
// spans, structured logs, and gRPC trailing metadata.
type RefusalRecorder struct {
	mu       sync.Mutex
	recorded bool
	refusal  Refusal
}

// WithRefusalRecorder attaches a fresh RefusalRecorder to ctx.
func WithRefusalRecorder(ctx context.Context) context.Context {
	return context.WithValue(ctx, refusalRecorderKey{}, &RefusalRecorder{})
}

// RecordRefusal stores r on the RefusalRecorder in ctx (first write wins).
func RecordRefusal(ctx context.Context, r Refusal) {
	if ctx == nil {
		return
	}
	rec, _ := ctx.Value(refusalRecorderKey{}).(*RefusalRecorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.recorded {
		return
	}
	r.Provider = r.NonBlankProvider()
	r.Reason = r.NonBlankReason()
	r.ErrorCode = r.NonBlankErrorCode()
	rec.refusal = r
	rec.recorded = true
}

// RecordedRefusal returns the recorded Refusal on ctx, if any.
func RecordedRefusal(ctx context.Context) (Refusal, bool) {
	if ctx == nil {
		return Refusal{}, false
	}
	rec, _ := ctx.Value(refusalRecorderKey{}).(*RefusalRecorder)
	if rec == nil {
		return Refusal{}, false
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.refusal, rec.recorded
}

// ResolvedProviderKey returns the context key used by mapModel to record the
// resolved provider on BifrostContext without replacing the context pointer.
func ResolvedProviderKey() any { return resolvedProviderKey{} }

// ResolvedProvider returns the provider recorded on ctx, or "" if none.
func ResolvedProvider(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	p, _ := ctx.Value(resolvedProviderKey{}).(string)
	return p
}
