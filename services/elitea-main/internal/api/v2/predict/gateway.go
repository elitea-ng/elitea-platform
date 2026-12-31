// Package predict serves POST /api/v2/elitea_core/predict_llm/prompt_lib/{projectID}
// (#194): one stateless turn against an LLM, with no agent, no tools, no
// version id and no conversation.
//
// WHAT THIS REPLACES. router.go's NOTE(#126) recorded this path among the
// routes that stood behind a nil `RouterConfig.Predictor` gate nothing ever
// assigned. Their only implementation was the prototype Redis RPC client to
// the legacy indexer, which published raw JSON onto a channel served through
// arbiter's gzip(pickle(...)) codec — every call was dropped on decode — so
// #126 deleted the transport rather than repairing it. The capability stayed
// open as this issue.
//
// BLOCKING ONLY, ON PURPOSE. The legacy runtime's predict_sio_llm has two modes: blocking
// (await_task_timeout > 0, the answer comes back in the HTTP response) and
// async (await_task_timeout == 0, a task id comes back and the tokens arrive
// over the socket.io `application_predict` event). The async half is NOT
// ported and nothing here approximates it: elitea-main has no socket.io
// transport, and inventing a task id this service could never resolve would be
// the same shape of contract fiction the deleted RPC client was. Every request
// this handler accepts is answered synchronously with the generated content in
// the response body, whatever `await_task_timeout` says — see
// resolveRequestTimeout for the bounded meaning it is given instead.
//
// THE LLM HOP. The completion is performed by services/elitea-llm-gateway
// through the same llmproxy.Gateway the /llm surface uses: GatewayService
// over gRPC with mutual TLS, the caller's identity carried as signed
// metadata (#1359). The gateway
// is the only LLM data plane: it resolves the project's provider credentials
// and model definitions itself and owns the SSRF-safe egress allowlist. There
// is no second client here, no direct provider dial, and no LiteLLM facade to
// fall back to.
package predict

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
)

// Message is one chat turn on the wire to the gateway.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// CompletionRequest is what the handler asks the LLM plane for. It is
// deliberately not the HTTP request body: the body is a legacy-shaped
// document with an `extra: allow` tail, and only these fields have a meaning
// this service can honour.
type CompletionRequest struct {
	// ProjectID is the {projectID} path parameter, already bound to the
	// caller's membership by the router's projectScoped middleware. It is
	// signed into the identity headers, so the gateway bills and authorizes
	// against it.
	ProjectID string
	// UserID is the authenticated caller, signed alongside the project.
	UserID string
	// Model is llm_settings.model_name or the catalog default resolved before dispatch.
	Model    string
	Messages []Message
	// Temperature and MaxTokens are pointers so "absent" and "explicitly 0"
	// stay distinguishable — 0 temperature is a legitimate, meaningful value.
	Temperature *float64
	MaxTokens   *int
	// ReasoningEffort is the caller's thinking setting: auto, off, low,
	// medium or high, or "" for none (ADR-0038 decision 1). A stored none
	// reads as off. PrepareReasoning checks it against the model before
	// dispatch; the completer translates it with the model's control form.
	ReasoningEffort string
	// ReasoningControl is the model's catalogue reasoning_control, set by
	// the default-model resolver. "" keeps the form from before ADR-0038.
	ReasoningControl string
	// reasoningResolved marks a request whose model and control were already
	// resolved, so a decorator does not read the catalogue twice.
	reasoningResolved bool
	// AttributionID names the work this call belongs to, for the analytics
	// reads. It is signed into the identity headers as the execution id
	// (X-Elitea-Execution-Id, signature v2), and the gateway writes it to
	// gateway.llm_request_logs.execution_id.
	//
	// Empty for a browser's /predict_llm turn: that call belongs to no run.
	// The evaluation orchestrator sets `eval:<run>:case:<case>` for an agent
	// turn and `eval:<run>:judge:<case>` for a judge call (legacy issue 6677),
	// so evaluation spend is queryable per run, per case and per role.
	//
	// It is analytics metadata and decides nothing: not routing, not
	// authorization, not billing. A value outside the edge's charset or length
	// bound is DROPPED, never sent, by the same rule the /llm edge applies
	// (internal/llmproxy/identity.go executionIDFromHeader).
	AttributionID string
}

// maxAttributionIDLen is the edge's execution id bound
// (internal/llmproxy/identity.go maxExecutionIDLen) and the width of
// gateway.llm_request_logs.execution_id (VARCHAR(128), shared 0100).
const maxAttributionIDLen = 128

// ValidAttributionID reports whether id may be signed as an execution id. The
// charset is the edge's: the value becomes a request header, and a CR or LF
// in it would be header injection.
func ValidAttributionID(id string) bool {
	if id == "" || len(id) > maxAttributionIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.', c == ':':
		default:
			return false
		}
	}
	return true
}

// ErrNoContent reports a 200 from the gateway that carried no assistant text.
// It is separated from a transport failure because it is not one: the hop
// worked and the answer is unusable, which the handler must not report as
// success (the caller renders the content straight into a document).
var ErrNoContent = errors.New("predict: gateway returned no completion content")

// Completer performs one blocking completion. Implementations MUST NOT
// fabricate content: every non-empty string this returns is rendered by the
// caller as model output.
type Completer interface {
	Complete(ctx context.Context, req CompletionRequest) (string, error)
}

// GatewayStatusError is a non-200 answer from the gateway. It is typed so a
// caller can tell a gateway timeout (504, 408) from other failures without
// matching the message. The message is the same text as before.
type GatewayStatusError struct {
	Status int
	// Code is the `error.code` of the gateway's OpenAI-shaped refusal, kept
	// only for a 402 (a budget refusal; its text is the gateway's own).
	Code string
	// EstimateOnly marks a 402 that refused ONE call because its estimated
	// cost did not fit the remaining budget; a cheaper call may still succeed.
	EstimateOnly bool
	// Scope is the `error.scope` of a 402: "project" or "member" for a budget
	// of this platform, "provider" for a quota or billing refusal that the
	// model provider answered. Empty for an older gateway.
	Scope string
}

func (e *GatewayStatusError) Error() string {
	return fmt.Sprintf("predict: gateway responded with status %d", e.Status)
}

// BudgetRefused reports a 402 that is a budget of this platform: the gateway
// answers 402 when the project's (or the member's) enforced budget for the
// billing period is used up. A caller that shows the failure names the budget,
// not the number (issue 4160). A 402 that the model provider answered with its
// own quota or billing refusal (scope "provider") is not one: the budget of
// this platform is not what ran out (issue 4904).
func (e *GatewayStatusError) BudgetRefused() bool {
	return e.Status == http.StatusPaymentRequired && e.Scope != "provider"
}

// BudgetExhausted reports a refusal because the enforced budget is used up. It
// is false for the refusal of one call whose estimate did not fit (a cheaper
// call may pass) and for a provider's own refusal. Asking again soon does not
// help in this case, so a caller that retries stops here.
func (e *GatewayStatusError) BudgetExhausted() bool { return e.BudgetRefused() && !e.EstimateOnly }

// GuardrailBlocked reports a 400 the gateway gave because an input guardrail
// (ADR-0043) blocked the request. The code is the gateway's fixed one.
func (e *GatewayStatusError) GuardrailBlocked() bool {
	return e.Status == http.StatusBadRequest && e.Code == "guardrail_blocked"
}

// MemberBudget reports that the refused budget is the caller's own cap in the
// project, not the project's.
func (e *GatewayStatusError) MemberBudget() bool { return e.Code == "member_budget_exceeded" }

// budgetRefusal reads the gateway's refusal body of a 402.
func budgetRefusal(status int, body io.Reader) *GatewayStatusError {
	refusal := &GatewayStatusError{Status: status}
	if status != http.StatusPaymentRequired && status != http.StatusBadRequest {
		return refusal
	}
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Scope   string `json:"scope"`
		} `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(body, 8<<10)).Decode(&parsed) == nil {
		refusal.Code = parsed.Error.Code
		refusal.Scope = parsed.Error.Scope
		refusal.EstimateOnly = strings.HasPrefix(parsed.Error.Message, "the estimated cost of this request")
	}
	return refusal
}

// GatewayCompleter is the only production implementation: a chat completion
// through elitea-llm-gateway (llmproxy.Gateway, gRPC over mutual TLS).
type GatewayCompleter struct {
	gateway llmproxy.Gateway
}

// NewGatewayCompleter builds a completer over gateway. It carries NO timeout
// of its own: the per-request deadline comes from the handler's context
// (resolveRequestTimeout), so a caller's await_task_timeout is the one bound
// that applies rather than being silently capped by a second, hidden one.
//
// It returns nil when gateway is nil. Callers MUST treat that as "no LLM
// plane is composed" and answer 503 naming LLM_GATEWAY_URL — never 404, and
// never a stub that invents content. #126 is precisely what an invisible 404
// costs.
func NewGatewayCompleter(gateway llmproxy.Gateway) *GatewayCompleter {
	if gateway == nil {
		return nil
	}
	return &GatewayCompleter{gateway: gateway}
}

// chatCompletionsRequest is the OpenAI-dialect body the gateway serves as a
// catch-all under /llm/v1/* (services/elitea-llm-gateway/internal/llmproxy/handler.go).
type chatCompletionsRequest struct {
	Model           string    `json:"model,omitempty"`
	Messages        []Message `json:"messages"`
	Temperature     *float64  `json:"temperature,omitempty"`
	MaxTokens       *int      `json:"max_tokens,omitempty"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	// ChatTemplateKwargs carries enable_thinking for a toggle model (vLLM,
	// SGLang); the gateway forwards that one key.
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
	// Stream is false for Complete (the blocking mode) and true for
	// CompleteStream (stream.go).
	Stream bool `json:"stream"`
}

type chatCompletionsResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// Complete performs one blocking chat completion.
//
// Every failure is returned as an error. It never returns ("", nil): an empty
// completion is ErrNoContent, so no caller can mistake a silent upstream for a
// successful empty answer.
func (c *GatewayCompleter) Complete(ctx context.Context, req CompletionRequest) (string, error) {
	raw, err := encodeChatCompletions(req, false)
	if err != nil {
		return "", err
	}

	// A browser's turn carries no attribution id, so the identity tuple signs
	// v1 exactly as the check-connection client does. A caller that names the
	// work (the evaluation orchestrator) signs v2 with the id as the execution
	// id, which the gateway's request log stores for the analytics reads.
	attributionID := ""
	if ValidAttributionID(req.AttributionID) {
		attributionID = req.AttributionID
	}
	resp, err := c.gateway.ChatCompletions(ctx, &llmproxy.Request{
		Header:   http.Header{"Content-Type": {"application/json"}},
		Body:     bytes.NewReader(raw),
		Identity: llmproxy.Identity{ProjectID: req.ProjectID, UserID: req.UserID, ExecutionID: attributionID},
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("predict: call gateway: %w", ctxErr)
		}
		// gRPC enforces the context's deadline on its own timer, so the call
		// can fail with DeadlineExceeded a moment before ctx.Err() reports it.
		// That is still this caller's deadline, and callers test for it with
		// errors.Is(err, context.DeadlineExceeded).
		if _, hasDeadline := ctx.Deadline(); hasDeadline && status.Code(err) == codes.DeadlineExceeded {
			return "", fmt.Errorf("predict: call gateway: %w: %w", context.DeadlineExceeded, err)
		}
		return "", fmt.Errorf("predict: call gateway: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		// The upstream body is not echoed: it can carry provider error text,
		// which is the repository's typed/safe API error boundary. The status
		// is enough for an operator reading the log line the handler writes.
		return "", budgetRefusal(resp.StatusCode, resp.Body)
	}

	var out chatCompletionsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("predict: decode gateway response: %w", err)
	}
	for _, choice := range out.Choices {
		if choice.Message.Content != "" {
			return choice.Message.Content, nil
		}
	}
	return "", ErrNoContent
}

// requestTimeoutBounds is the meaning this port gives await_task_timeout.
//
// Legacy read it as "seconds to wait before the call gives up and goes async".
// There is no async half here (see the package doc), so it is reinterpreted as
// the deadline of THIS HTTP request and nothing else — clamped, because it is
// caller-supplied and the handler holds a worker for its whole duration. 0,
// absent, or negative takes the default rather than meaning "async": a request
// this service cannot answer asynchronously must not be answered with silence.
const (
	defaultRequestTimeout = 60 * time.Second
	minRequestTimeout     = 5 * time.Second
	maxRequestTimeout     = 180 * time.Second
)

func resolveRequestTimeout(awaitTaskTimeoutSeconds *int) time.Duration {
	if awaitTaskTimeoutSeconds == nil || *awaitTaskTimeoutSeconds <= 0 {
		return defaultRequestTimeout
	}
	requested := time.Duration(*awaitTaskTimeoutSeconds) * time.Second
	if requested < minRequestTimeout {
		return minRequestTimeout
	}
	if requested > maxRequestTimeout {
		return maxRequestTimeout
	}
	return requested
}
