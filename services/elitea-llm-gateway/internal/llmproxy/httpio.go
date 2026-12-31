package llmproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"google.golang.org/grpc/codes"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

// maxRequestBody bounds a decoded JSON body so a malformed or hostile request
// cannot exhaust memory. It is generous enough for large multi-message chat
// payloads (the multipart image paths use their own ParseMultipartForm limit).
const maxRequestBody = 32 << 20 // 32 MiB

// isStream reports whether a dialect request's optional stream flag is set.
func isStream(v *bool) bool { return v != nil && *v }

// decodeJSON reads and JSON-decodes the request body into dst, writing an
// OpenAI-shaped 400 on any read/parse failure. It reports whether decoding
// succeeded. The body is size-capped via http.MaxBytesReader.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst interface{}) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid request body: "+err.Error(), "")
		return false
	}
	return true
}

// decodeJSONRaw decodes the body AND returns the bytes it decoded.
//
// It exists for the MCP allowlist, which must see the request as the caller
// wrote it. Decoding into a bifrost request type drops any tool entry bifrost
// does not model, so a check built on the decoded value would be blind to
// exactly the servers it is supposed to judge (policy.MCPServersFromRequest).
//
// Buffering is safe and bounded: MaxBytesReader already caps the body at
// maxRequestBody before a byte is read, and the same cap applied to the
// streaming decode this replaces.
func decodeJSONRaw(w http.ResponseWriter, r *http.Request, dst interface{}) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid request body: "+err.Error(), "")
		return nil, false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid request body: "+err.Error(), "")
		return nil, false
	}
	return raw, true
}

// writeJSON applies response-header hygiene, sets the JSON content type, writes
// the status, and marshals v.
//
// An OpenAI-shaped error body gets the request's support reference as
// error.support_ref (ADR-0058 E8.4), the value of the X-Elitea-Support-Ref
// response header, and the request's trace id as error.trace_id (E8.20).
// code and type are unchanged.
func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	if body, ok := v.(openAIError); ok {
		v = withSupportRef(w, body)
	}
	finish(w.Header())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// openAIError is the OpenAI-shaped nested error envelope: {"error":{...}}.
type openAIError struct {
	Error openAIErrorFields `json:"error"`
}

type openAIErrorFields struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	// Scope is set only by writeBudgetRefusal on a gate-decided budget
	// refusal. See budgetScopeFieldProject.
	Scope string `json:"scope,omitempty"`
	// Stage and Reference are set only on a refusal a person is shown
	// (ADR-0058 E6.2): the guardrail stage (input, output) and the
	// refusal's support reference, 32 lower-case hex characters. They let
	// a caller read both without parsing the message.
	Stage     string `json:"stage,omitempty"`
	Reference string `json:"reference,omitempty"`
	// SupportRef is the request's support reference, "sr-" and 16 hex
	// characters (ADR-0058 E8.4): the X-Elitea-Support-Ref response header
	// and the support_ref field of the request's log lines. writeJSON sets
	// it; it is empty when no SupportRefScope runs.
	SupportRef string `json:"support_ref,omitempty"`
	// TraceID is the trace id of the request's span, 32 lower-case hex
	// characters (ADR-0058 E8.20), beside SupportRef so a reported error
	// joins its trace. writeJSON sets it from the request log's writer
	// (requestlog.TraceIDReporter); it is empty when the request had no
	// valid span context, and the response gets no header for it.
	TraceID string `json:"trace_id,omitempty"`
}

// writeError writes an OpenAI-shaped error body at the given status.
func writeError(w http.ResponseWriter, status int, errType, message, code string) {
	// Attach the gateway's own error TYPE to the request log, if one is
	// running. The type-assertion is the whole integration: it costs nothing
	// when the log is off, and it means the thirty-odd call sites below need to
	// know nothing about logging.
	//
	// The TYPE and not the MESSAGE. The message is the one field here that can
	// carry caller content — an upstream error routinely quotes the offending
	// fragment of the request back — and internal/requestlog has no column it
	// could reach.
	if sink, ok := w.(requestlog.ErrorCodeSetter); ok {
		classification := errType
		if classification == "" {
			classification = code
		}
		sink.SetErrorCode(classification)
	}
	setRefusalCode(w, code)
	writeJSON(w, status, openAIError{Error: openAIErrorFields{Message: message, Type: errType, Code: code}})
}

// setRefusalCode names the specific refusal code for the refusal reason of
// the labelled metrics (ADR-0058 E1.10a), when the request log's writer is
// in the chain. An empty code names nothing.
func setRefusalCode(w http.ResponseWriter, code string) {
	if code == "" {
		return
	}
	if sink, ok := w.(requestlog.RefusalCodeSetter); ok {
		sink.SetRefusalCode(code)
	}
}

// writeUserUnreadableRefusal answers a request whose identity verifies and
// whose user id is not the GUID of a user. The body holds no header value.
func writeUserUnreadableRefusal(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "permission_error", "the user id of this request cannot be read",
		gatewaycodes.CodeUserIDUnreadable)
}

// writeIdentityRefusal answers a request whose identity signature did not
// verify: 403 permission_error, the body unchanged, and the refusal counted
// as identity_refused.
func writeIdentityRefusal(w http.ResponseWriter) {
	setRefusalCode(w, metrics.RefusalCodeIdentitySignature)
	writeError(w, http.StatusForbidden, "permission_error", "invalid identity signature", "")
}

// statusAndType maps a *schemas.BifrostError to the gateway's HTTP status and
// OpenAI error type. Budget exhaustion is 402 (design §2 — differs from
// LiteLLM's 429); rate limits are 429; auth 401; permission 403; anything else
// falls back to the provider status or 500.
func statusAndType(bErr *schemas.BifrostError) (int, string, string) {
	status := http.StatusInternalServerError
	if bErr.StatusCode != nil && *bErr.StatusCode != 0 {
		status = *bErr.StatusCode
	}

	var errType, code, msg string
	if bErr.Error != nil {
		if bErr.Error.Type != nil {
			errType = *bErr.Error.Type
		}
		if bErr.Error.Code != nil {
			code = *bErr.Error.Code
		}
		msg = bErr.Error.Message
	}

	if r, ok := gatewaycodes.LookupAccountReason(msg); ok {
		return r.HTTPStatus, r.ErrorType, r.ErrorCode
	}

	// Normalise the well-known governance/infra classes to the platform's
	// contract regardless of what the provider reported.
	//
	// The spec §2.5 normative code table mandates specific code values:
	//   429 → "rate_limit_exceeded"   (not the provider's raw code string)
	//   401 → "unauthenticated"       (not empty or provider code)
	//   403 → "forbidden"             (not empty or provider code)
	// Provider-specific codes are preserved in the message field (not the code
	// field) at a higher level; the code field is always spec-normalised here.
	switch {
	case isBudgetError(status, errType, code):
		// A budget refusal the PROVIDER reported, not one this gateway's gate
		// decided. It carries the project code because that is the only scope
		// an upstream can speak to: it knows nothing of a member cap. See
		// budgetErrorType for why the type must stay the shared one.
		return http.StatusPaymentRequired, budgetErrorType, budgetCodeProject
	case status == http.StatusTooManyRequests:
		// FIX finding #13: spec §2.5 mandates code="rate_limit_exceeded".
		// The provider's raw code (e.g. "tokens_per_min_exceeded", "slow") must
		// not be forwarded; it belongs in the message, not the code field.
		return http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded"
	case status == http.StatusUnauthorized:
		// FIX finding #15: spec §2.5 mandates code="unauthenticated".
		return http.StatusUnauthorized, orDefault(errType, "authentication_error"), "unauthenticated"
	case status == http.StatusForbidden:
		// FIX finding #16: spec §2.5 mandates code="forbidden".
		return http.StatusForbidden, orDefault(errType, "permission_error"), "forbidden"
	case status == http.StatusServiceUnavailable:
		return http.StatusServiceUnavailable, orDefault(errType, "api_error"), code
	case code == unsupportedOperationCode && (bErr.StatusCode == nil || *bErr.StatusCode == 0):
		return http.StatusNotImplemented, orDefault(errType, "invalid_request_error"), code
	}
	return status, orDefault(errType, "api_error"), code
}

// unsupportedOperationCode is the code bifrost puts on the refusal a provider
// adapter gives for an operation it does not implement
// (providers/utils.NewUnsupportedOperationError). The refusal carries no HTTP
// status, so it used to reach the caller as a 500 `api_error`. That reads as a
// crash. The browser voice client (and any other caller) cannot then tell "this
// provider cannot synthesise speech" from "the gateway failed".
//
// It is answered 501 instead. The status says the operation is not
// implemented for this model's provider; a retry does not help. Only the
// status-less refusal is remapped: an UPSTREAM that answers with a status of
// its own keeps that status.
const unsupportedOperationCode = "unsupported_operation"

// isBudgetError recognises budget exhaustion signalled either as HTTP 402 or by
// a budget-shaped type/code on a 4xx.
func isBudgetError(status int, errType, code string) bool {
	if status == http.StatusPaymentRequired {
		return true
	}
	return errType == "budget_exceeded" || code == "budget_exceeded" || code == "insufficient_quota"
}

// writeOpenAIError maps a bifrost error to the OpenAI-shaped error body.
func (h *Handler) writeOpenAIError(w http.ResponseWriter, bErr *schemas.BifrostError) {
	h.writeOpenAIErrorContext(context.Background(), w, bErr)
}

// writeOpenAIErrorContext maps a bifrost error to the OpenAI-shaped error body
// with request context for support_ref, provider/reason/error_code logging,
// and gRPC refusal attribution.
func (h *Handler) writeOpenAIErrorContext(ctx context.Context, w http.ResponseWriter, bErr *schemas.BifrostError) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.logProviderRefusalContext(ctx, bErr)
	body := openAIErrorBody(bErr)
	status, errType, code := statusAndType(bErr)
	if sink, ok := w.(requestlog.ErrorCodeSetter); ok {
		sink.SetErrorCode(orDefault(code, errType))
	}
	setRefusalCode(w, code)
	r := refusalFromBifrostError(ctx, bErr, status, errType, code)
	gatewaycodes.RecordRefusal(ctx, r)
	writeJSON(w, status, body)
}

// openAIErrorBody builds the OpenAI-shaped error envelope from a bifrost error
// (used both for unary responses and mid-stream error frames). It is the SINGLE
// point at which an upstream-originated message reaches a client, so the
// sanitiser below lives here.
func openAIErrorBody(bErr *schemas.BifrostError) openAIError {
	status, errType, code := statusAndType(bErr)
	message := ""
	accountReason := false
	if bErr.Error != nil {
		if r, ok := gatewaycodes.LookupAccountReason(bErr.Error.Message); ok {
			message = r.Message
			accountReason = true
		} else {
			message = sanitiseUpstreamMessage(bErr.Error.Message, status)
		}
	}
	// A 402 the MODEL PROVIDER answered (its own quota or billing) says so, so
	// no client sends the person to a usage page of this platform for a limit
	// that lives in the provider's account (issue #4904). The refusals the
	// gateway decides itself carry "project" or "member" from writeBudgetRefusal
	// and never come through here. The provider's own text is not forwarded
	// at all, structured or raw: the message is the gateway's fixed one.
	scope := ""
	if status == http.StatusPaymentRequired && !bErr.IsBifrostError && !accountReason {
		scope = budgetScopeFieldProvider
		message = providerQuotaMessage
	}
	return openAIError{Error: openAIErrorFields{Message: message, Type: errType, Code: code, Scope: scope}}
}

// providerQuotaMessage is the whole text of a refusal the model provider
// answered with its own quota or billing (scope "provider").
const providerQuotaMessage = "the model provider refused the request because of its own quota or billing; check the provider account"

// rawUpstreamBodyPrefix is the marker bifrost/core puts in front of an upstream
// response body it could not parse. From
// core@v1.7.3 providers/utils/utils.go (HandleProviderAPIError):
//
//	message := fmt.Sprintf("provider API error: %s", string(decodedBody))
//
// i.e. when a non-2xx body is neither valid JSON nor HTML, the ENTIRE body is
// placed verbatim in Error.Message. Its structured siblings ("provider API
// error" / "provider API error (status N)", set by the per-provider parsers when
// no message could be extracted) carry no body and are deliberately NOT matched
// by this prefix — the colon-space is what distinguishes them.
const rawUpstreamBodyPrefix = "provider API error: "

// maxUpstreamMessage caps every upstream-originated message that is not caught
// by the prefix rule. It is the second line of defence: if a future bifrost
// version introduces another verbatim-body path with a different prefix, a
// caller reads at most this many bytes of it instead of the whole response.
const maxUpstreamMessage = 256

// sanitiseUpstreamMessage strips the SSRF read primitive out of client-visible
// error messages (issue #13).
//
// The destination the gateway dials for the self-hosted provider classes is a
// TENANT-AUTHORED api_base. Echoing the upstream's response body back to the
// caller therefore turns "the gateway will connect where I say" into "the
// gateway will connect where I say AND read the answer back to me" — a full
// SSRF read primitive against anything the gateway pod can reach, not a blind
// one. Provider messages that bifrost actually PARSED out of a structured error
// body (OpenAI's quota text, a provider's rate-limit detail) are still useful to
// tenants and are preserved; only the verbatim-body echo is removed.
//
// Nothing here depends on which provider or address was dialled: the gateway
// cannot tell an internal host's plaintext 404 from a public one's, so the rule
// is applied to every upstream message.
func sanitiseUpstreamMessage(message string, status int) string {
	if strings.HasPrefix(message, rawUpstreamBodyPrefix) {
		// The remainder IS the upstream response body. Report the fact of the
		// error and its status; never the content.
		return fmt.Sprintf("upstream provider returned an unparsable error response (status %d)", status)
	}
	if schemas.ErrProviderResponseHTML != "" && message == schemas.ErrProviderResponseHTML {
		// bifrost's HTML branch keeps the body out of Message (it goes in
		// Error.Error, which this envelope never reads), but the constant
		// itself says nothing useful to a tenant either.
		return fmt.Sprintf("upstream provider returned an HTML error page (status %d)", status)
	}
	if len(message) > maxUpstreamMessage {
		return message[:maxUpstreamMessage] + "… (truncated)"
	}
	return message
}

// orDefault returns s if non-empty, else def.
func orDefault(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

// canonicalLower lowercases a header key for prefix matching.
func canonicalLower(s string) string { return strings.ToLower(s) }

// hasPrefix reports whether s starts with prefix.
func hasPrefix(s, prefix string) bool { return strings.HasPrefix(s, prefix) }

// setElapsedHeader stamps the gateway's own overhead as X-Elapsed-Ms with
// sub-ms precision. The value covers the request from the instant the handler
// accepted it to the instant bifrost/core held the provider credential: decode,
// identity verification, loop breaker, budget check, the wait in the core
// provider queue, core routing, and the credential resolution (the Account's
// Postgres read and Fernet decrypt).
//
// The value does NOT cover the provider round-trip, which starts only after
// core holds the key, and it does not cover the response marshalling that
// follows. A request that resolves no credential reports the pre-dispatch time
// alone. See the Chat handler's t0 comment and internal/overhead (issue #17).
//
// Compute the argument with overhead.Meter.Overhead. Do NOT compute it with
// time.Since at the call site: the call site runs after the router returned, so
// time.Since would add the provider round-trip to the gateway's metric.
//
// Consumed by the BFF.9d k6 overhead gate (design §10.2). Must be called before
// the first body/status write.
func setElapsedHeader(w http.ResponseWriter, overhead time.Duration) {
	if overhead < 0 {
		overhead = 0
	}
	w.Header().Set("X-Elapsed-Ms", strconv.FormatFloat(float64(overhead)/float64(time.Millisecond), 'f', 3, 64))
}

// maxRefusalFieldBytes bounds each provider-reported field in the refusal log.
const maxRefusalFieldBytes = 64

// logProviderRefusalContext records why a request was refused, with fixed fields
// only: the status, the provider's error type, code and parameter path, the
// provider and the model. Each provider-reported field is bounded and reduced
// to a token charset. The message and the request or response body never
// reach the log: they can echo prompt content.
//
// Without it, the request log keeps only the status class ("client_error"),
// and an upstream refusal cannot be told apart from a gateway one.
func (h *Handler) logProviderRefusalContext(ctx context.Context, bErr *schemas.BifrostError) {
	if bErr == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// A provider 401 or 403 on a key drops that key's cached secret (issue
	// #2974), so a rotated secret applies on the next request.
	account.DropRejectedCredentials(ctx)
	status, normType, normCode := statusAndType(bErr)
	var rawType, rawCode, param, msg string
	if bErr.Error != nil {
		if bErr.Error.Type != nil {
			rawType = *bErr.Error.Type
		}
		if bErr.Error.Code != nil {
			rawCode = *bErr.Error.Code
		}
		if p, ok := bErr.Error.Param.(string); ok {
			param = p
		}
		msg = bErr.Error.Message
	}
	provider := resolveBifrostProvider(ctx, bErr)
	ri := bErr.ExtraFields.RoutingInfo
	model := ri.Model
	if model == "" && ri.IsFallback && ri.PrimaryModel != nil {
		model = *ri.PrimaryModel
	}
	if model == "" {
		model = ri.RequestedModel
	}

	// A prompt the provider's filter refused is a content.provider_refusal
	// signal beside this log line (provider_refusal.go).
	h.noteErrorRefusal(ctx, provider, model, bErr)

	logErrType := orDefault(rawType, normType)
	logErrCode := orDefault(rawCode, orDefault(normCode, logErrType))
	logReason := orDefault(rawCode, orDefault(normCode, logErrType))
	if r, ok := gatewaycodes.LookupAccountReason(msg); ok {
		logErrType = r.ErrorType
		logErrCode = r.ErrorCode
		logReason = r.Reason
	}
	gatewaycodes.RecordRefusal(ctx, refusalFromBifrostError(ctx, bErr, status, normType, normCode))

	if h.logger == nil {
		return
	}
	h.logger.WarnContext(ctx, "provider refused the request",
		"event", "llm_provider_refusal",
		"status", status,
		"gateway_origin", bErr.IsBifrostError,
		"error_type", refusalToken(logErrType),
		"error_code", refusalToken(logErrCode),
		"reason", refusalToken(logReason),
		"error_param", refusalToken(param),
		"provider", refusalToken(provider),
		"model", refusalToken(model))
}

func resolveBifrostProvider(ctx context.Context, bErr *schemas.BifrostError) string {
	if bErr != nil {
		ri := bErr.ExtraFields.RoutingInfo
		if ri.Provider != "" {
			return gatewaycodes.NormalizeProvider(string(ri.Provider))
		}
		if ri.IsFallback && ri.PrimaryProvider != nil && *ri.PrimaryProvider != "" {
			return gatewaycodes.NormalizeProvider(string(*ri.PrimaryProvider))
		}
		if ri.RequestedProvider != "" {
			return gatewaycodes.NormalizeProvider(string(ri.RequestedProvider))
		}
	}
	if p := gatewaycodes.ResolvedProvider(ctx); p != "" {
		return gatewaycodes.NormalizeProvider(p)
	}
	return gatewaycodes.ProviderGateway
}

func refusalFromBifrostError(ctx context.Context, bErr *schemas.BifrostError, httpStatus int, errType, code string) gatewaycodes.Refusal {
	provider := resolveBifrostProvider(ctx, bErr)
	if bErr != nil && bErr.Error != nil {
		if r, ok := gatewaycodes.LookupAccountReason(bErr.Error.Message); ok {
			return r.WithProvider(provider)
		}
	}
	reason := orDefault(code, errType)
	if bErr != nil && bErr.Error != nil && bErr.Error.Code != nil && *bErr.Error.Code != "" {
		reason = *bErr.Error.Code
	}
	return gatewaycodes.Refusal{
		HTTPStatus: httpStatus,
		ErrorType:  errType,
		ErrorCode:  orDefault(code, errType),
		Reason:     reason,
		Provider:   provider,
		GRPCCode:   grpcCodeForHTTPStatus(httpStatus),
	}
}

func grpcCodeForHTTPStatus(httpStatus int) codes.Code {
	switch httpStatus {
	case http.StatusBadRequest:
		return codes.InvalidArgument
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusPaymentRequired, http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound:
		return codes.NotFound
	case http.StatusTooManyRequests:
		return codes.ResourceExhausted
	case http.StatusNotImplemented:
		return codes.Unimplemented
	case http.StatusServiceUnavailable:
		return codes.Unavailable
	default:
		return codes.Internal
	}
}

// refusalToken keeps a provider-reported identifier only when it is a short
// token ([A-Za-z0-9_.:/[\]-], at most maxRefusalFieldBytes). Anything else is
// replaced by a fixed marker, so free text can never pass through.
func refusalToken(value string) string {
	return gatewaycodes.Token(value)
}
