package llmproxy

// guardrail_gate.go — the content guardrail pipeline on the /llm path
// (ADR-0043 decision 1, issue #1500). internal/guardrail holds the detectors
// and the stream filter; this file selects the rows of a request and applies
// them to each dialect's request and answer.
//
// # Where each stage runs
//
//	input   after mapModel and the MCP allowlist, BEFORE the budget gate: a
//	        refused request moves no counter. It reads every text part of the
//	        request messages, the Responses instructions and every tool
//	        result: a Chat `tool` message, a Responses function_call_output
//	        (string or content blocks), a shell call output, and an Anthropic
//	        tool_result (the Messages route converts it to a
//	        function_call_output). It masks them in place, so the provider
//	        never receives a masked match. A detector with `content:
//	        tool_results` (the prompt_injection slot among them) reads the
//	        tool results only (guardrail_slot.go).
//	output  non-streamed: on the decoded answer, before the gateway writes it.
//	        Streamed: per chunk, through guardrail.StreamFilter (stream.go
//	        there documents the look-behind buffer and its latency).
//	        The answer text AND the tool-call arguments are inspected: Chat
//	        tool_calls[].function.arguments, Responses function_call
//	        arguments and custom tool input, and the Anthropic tool_use input
//	        (the Messages route streams it as Responses events). See
//	        guardrail_toolargs.go for how arguments are held and masked.
//
// # Agent-scoped rows
//
// A row scoped to agents needs the agent of the request. The gateway reads it
// from the signed execution id through policy.AgentResolver, which needs only
// the database (not NATS). When the request names a run and the agent of the
// run cannot be read, an agent-scoped row that could apply is not skipped:
// its fail mode applies. A closed row refuses with 503 and an `agent_scope`
// verdict labelled `agent_unresolved`; an open row proceeds without the row
// and records the same verdict as error_open.
//
// Embeddings skip the output stage. Their input stage runs only rows with
// apply_to_embeddings. Images, audio, count_tokens and realtime carry no
// guardrail in this batch.
//
// # Refusals
//
// A block is 400 `guardrail_error` / `guardrail_blocked`. A detector failure
// on a closed row is 503 `guardrail_error` / `guardrail_unavailable`. The
// message names the kind, the stage and the refusal's support reference
// (ADR-0058 decision 10, E6.2): never the row, the detector, a label, a
// score or the content, which would teach a caller how to get past the
// control. The same stage and reference travel as `error.stage` and
// `error.reference`. An administrator resolves the reference to the verdict's
// signal, which holds the detail. A block on a streamed answer ends the
// stream with the same body as an error event. A blocked answer is still
// billed: the provider produced it.
//
// # Verdicts
//
// Every detector run is a guardrail.Verdict, merged per request in one
// collector on the request context, and handed to the request log, which
// writes gateway.guardrail_verdicts (internal/requestlog/verdicts.go), and
// each non-pass verdict becomes one security signal (guardrail_signal.go).

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"net/http"
	"strconv"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	"google.golang.org/grpc/codes"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// Refusal codes.
const (
	guardrailErrorType       = "guardrail_error"
	guardrailCodeBlocked     = "guardrail_blocked"
	guardrailCodeUnavailable = "guardrail_unavailable"
	lossReasonGuardrail      = "guardrail_blocked"
)

// GuardrailSecretResolver resolves the {{secret.NAME}} reference of an
// adapter secret field. main wires it to elitea-main's ResolveGuardrailSecret
// (issue #2974): the context names the row, the detector and the field
// (guardrail.SecretTargetFromContext), and elitea-main reads the reference
// from the stored row and resolves it in the public project's vault.
type GuardrailSecretResolver func(ctx context.Context, ref string) (string, error)

// WithGuardrailSecrets wires the adapter secret resolver. Without it an
// adapter that names auth_secret fails, and its row's fail mode applies.
func WithGuardrailSecrets(resolve GuardrailSecretResolver) HandlerOption {
	return func(h *Handler) { h.guardrailSecrets = resolve }
}

type guardrailCollectorKey struct{}

// guardrailCollector returns the request's verdict collector, creating it on
// first use.
func guardrailCollector(ctx *schemas.BifrostContext) *guardrail.Collector {
	if col, ok := ctx.Value(guardrailCollectorKey{}).(*guardrail.Collector); ok {
		return col
	}
	col := guardrail.NewCollector()
	ctx.SetValue(guardrailCollectorKey{}, col)
	return col
}

// WithAgentResolver wires the agent resolver for agent-scoped rows. The
// gateway builds one resolver over the database and shares it with the rate
// limiter (policy.LimiterConfig.Resolver), so agent-scoped guardrails do not
// depend on NATS.
func WithAgentResolver(r *policy.AgentResolver) HandlerOption {
	return func(h *Handler) { h.agents = r }
}

// agentResolver returns the wired resolver, or the rate limiter's, or nil.
func (h *Handler) agentResolver() *policy.AgentResolver {
	if h.agents != nil {
		return h.agents
	}
	return h.rateLimiter.Agents()
}

// MetricGuardrailAgentUnresolved counts the agent-scoped guardrail rows that
// could not be evaluated because the agent of the request could not be read.
const MetricGuardrailAgentUnresolved = "gateway_guardrail_agent_unresolved_total"

var guardrailAgentUnresolved = expvar.NewInt(MetricGuardrailAgentUnresolved)

// GuardrailAgentUnresolved returns the counter above, for /governance/status.
func GuardrailAgentUnresolved() int64 { return guardrailAgentUnresolved.Value() }

// guardrailPipeline returns the rows of stage that select the request, or
// nil. It returns a refusing verdict instead when an agent-scoped row with a
// closed fail mode cannot be evaluated.
func (h *Handler) guardrailPipeline(ctx *schemas.BifrostContext, provider, model, stage, traffic string) (*guardrail.Pipeline, *guardrail.Verdict) {
	if h.policy == nil {
		return nil, nil
	}
	snap := h.policy.Current()
	if !snap.HasGuardrails() {
		return nil, nil
	}
	sub := h.policySubject(ctx, schemas.ModelProvider(provider), model)
	if snap.HasAgentGuardrails() {
		ref, err := h.agentResolver().ResolveChecked(ctx, identityExecutionFromCtx(ctx))
		if err != nil {
			if refused := h.unresolvedAgentRows(ctx, snap.UnresolvedAgentGuardrails(sub, stage, traffic), stage, err); refused != nil {
				return nil, refused
			}
		}
		sub.Agent = ref
	}
	rows := snap.Guardrails(sub, stage, traffic)
	if len(rows) == 0 {
		return nil, nil
	}
	return &guardrail.Pipeline{Stage: stage, Rows: rows, Env: h.guardrailEnv(), Collector: guardrailCollector(ctx),
		Cache: h.verdictCache, Run: guardrailRun(ctx, sub)}, nil
}

// guardrailRun is the run whose cached detector results the request may
// reuse (guardrail/verdictcache.go): the signed tenant, project and
// execution id. A request without an execution id or a project caches
// nothing.
func guardrailRun(ctx *schemas.BifrostContext, sub policy.Subject) guardrail.RunScope {
	run := guardrail.RunScope{Tenant: sub.TenantID, Execution: identityExecutionFromCtx(ctx)}
	if sub.ProjectID > 0 {
		run.Project = strconv.Itoa(sub.ProjectID)
	}
	return run
}

// unresolvedAgentRows records a verdict for each agent-scoped row that could
// not be evaluated, and returns the first one whose fail mode is closed.
func (h *Handler) unresolvedAgentRows(ctx *schemas.BifrostContext, rows []*guardrail.Row, stage string, err error) *guardrail.Verdict {
	if len(rows) == 0 {
		return nil
	}
	if errors.Is(err, policy.ErrNoAgentLookup) {
		h.noAgentResolverLog.Do(func() {
			h.logger.Error("GUARDRAIL AGENT SCOPE UNRESOLVED: a guardrail row is scoped to agents and this gateway " +
				"has no agent resolver. Such rows apply their fail mode to every request from a run: closed rows " +
				"refuse, open rows are skipped. Wire llmproxy.WithAgentResolver.")
		})
	}
	guardrailAgentUnresolved.Add(int64(len(rows)))
	col := guardrailCollector(ctx)
	var refused *guardrail.Verdict
	for _, row := range rows {
		v := guardrail.RecordScopeUnresolved(col, stage, row)
		if refused == nil && v.Outcome == guardrail.OutcomeErrorClosed {
			refused = v
		}
	}
	return refused
}

// guardrailEnv builds the adapter environment. The client is the probe
// client: no redirects, no keep-alive, and a private address only when the
// egress allowlist names a private destination. A handler without an egress
// policy refuses every adapter call.
func (h *Handler) guardrailEnv() guardrail.Env {
	env := guardrail.Env{}
	if h.contentDigestKeys != nil {
		env.ContentDigest = h.contentDigest
	}
	if h.egressPolicy != nil {
		env.EgressAllows = h.egressPolicy.EgressAllows
		env.HTTPClient = newCheckConnectionProbeClientWithTimeout(
			h.egressPolicy.EgressPrivateNetworkAllowed(), guardrail.MaxTimeout)
	}
	if h.guardrailSecrets != nil {
		env.ResolveSecret = h.guardrailSecrets
	}
	// A keyless model_armor detector uses the gateway's own Google identity.
	// A guardrail row is platform configuration, so it is admitted like a
	// platform credential: only when the operator armed workload identity.
	if wi := h.workloadIdentity; wi.enabled && wi.tokens != nil {
		env.GoogleAccessToken = wi.tokens.AccessToken
	}
	return env
}

// guardrailRefusalBody is what a refusing verdict tells its caller: the
// status, the code, the message and the two fields beside it. It holds the
// kind, the stage and the support reference only (ADR-0058 E6.2).
type guardrailRefusalBody struct {
	status    int
	code      string
	message   string
	stage     string
	reference string
}

// guardrailRefusal is the refusal of a verdict that refuses, with the
// support reference ref of that refusal. The message is
//
//	content guardrail blocked the request (stage input, reference <ref>)
//	content guardrail unavailable, the request was stopped (stage input, reference <ref>)
//
// and never names the row, the detector or a label: those stay in the
// verdict row and its signal, for administrators.
func guardrailRefusal(v *guardrail.Verdict, ref signalpub.NoticeReference) guardrailRefusalBody {
	b := guardrailRefusalBody{status: http.StatusBadRequest, code: guardrailCodeBlocked, stage: refusalStage(v.Stage), reference: string(ref)}
	what := "content guardrail blocked the request"
	if v.Outcome == guardrail.OutcomeErrorClosed {
		b.status, b.code = http.StatusServiceUnavailable, guardrailCodeUnavailable
		what = "content guardrail unavailable, the request was stopped"
	}
	parts := make([]string, 0, 2)
	if b.stage != "" {
		parts = append(parts, "stage "+b.stage)
	}
	if b.reference != "" {
		parts = append(parts, "reference "+b.reference)
	}
	b.message = what
	if len(parts) > 0 {
		b.message += " (" + strings.Join(parts, ", ") + ")"
	}
	return b
}

// refusalStage is the stage a refusal names: input or output. Every verdict
// that refuses is written by a pipeline of one of those two stages
// (guardrailPipeline, guardrail.RecordScopeUnresolved with the pipeline's
// stage), so any other value is a programming error; it is left out of the
// message and of error.stage rather than echoed to the caller
// (TestGuardrailRefusalNamesOnlyAKnownStage).
func refusalStage(stage string) string {
	switch stage {
	case guardrail.StageInput, guardrail.StageOutput:
		return stage
	}
	return ""
}

// guardrailNoticeKey names a guardrail refusal's verdict for its support
// reference (requestlog.Enrichment.NoticeReference).
func guardrailNoticeKey(v *guardrail.Verdict) string { return "guardrail:" + v.Key() }

// guardrailNoticeReference is the support reference of the refusal of v:
// the request's (requestlog.Enrichment.NoticeReference), so the verdict's
// signal carries the same value (guardrail_signal.go). A request without a
// request log still gets a fresh reference; it resolves to nothing.
func guardrailNoticeReference(ctx context.Context, v *guardrail.Verdict) signalpub.NoticeReference {
	if ref := requestlog.FromContext(ctx).NoticeReference(guardrailNoticeKey(v)); ref != "" {
		return ref
	}
	return signalpub.NewNoticeReference()
}

func writeGuardrailRefusal(w http.ResponseWriter, v *guardrail.Verdict, ref signalpub.NoticeReference) {
	b := guardrailRefusal(v, ref)
	if sink, ok := w.(requestlog.ErrorCodeSetter); ok {
		sink.SetErrorCode(guardrailErrorType)
	}
	setRefusalCode(w, b.code)
	writeJSON(w, b.status, openAIError{Error: b.fields()})
}

// fields is the OpenAI-shaped error object of the refusal.
func (b guardrailRefusalBody) fields() openAIErrorFields {
	return openAIErrorFields{Message: b.message, Type: guardrailErrorType, Code: b.code, Stage: b.stage, Reference: b.reference}
}

// logGuardrailRefusal records the refusal of v and returns its support
// reference, which the caller writes into the refusal body.
func (h *Handler) logGuardrailRefusal(ctx context.Context, provider, model string, v *guardrail.Verdict) signalpub.NoticeReference {
	if v == nil {
		return ""
	}
	// The refusal is decided here: its support reference is minted now and
	// held for the request, so the verdict's signal carries it (E6.8).
	ref := guardrailNoticeReference(ctx, v)
	b := guardrailRefusal(v, ref)
	reason := gatewaycodes.ReasonGuardrailBlocked
	grpcCode := codes.InvalidArgument
	if b.code == guardrailCodeUnavailable {
		reason = gatewaycodes.ReasonGuardrailUnavailable
		grpcCode = codes.Unavailable
	}
	providerStr := gatewaycodes.NormalizeProvider(provider)
	gatewaycodes.RecordRefusal(ctx, gatewaycodes.Refusal{
		HTTPStatus: b.status,
		ErrorType:  guardrailErrorType,
		ErrorCode:  b.code,
		Reason:     reason,
		Provider:   providerStr,
		GRPCCode:   grpcCode,
	})
	if h != nil && h.logger != nil {
		h.logger.WarnContext(ctx, "governance: content guardrail refused the request",
			"provider", providerStr, "model", model,
			"reason", reason, "error_code", b.code,
			"row", v.Row, "detector", v.Detector, "stage", v.Stage, "outcome", string(v.Outcome),
			"reference", string(ref))
	}
	return ref
}

func (h *Handler) writeGuardrailRefusalContext(ctx context.Context, w http.ResponseWriter, provider, model string, v *guardrail.Verdict) {
	ref := h.logGuardrailRefusal(ctx, provider, model, v)
	writeGuardrailRefusal(w, v, ref)
}

// guardrailErrorJSON is the OpenAI-shaped refusal body for a stream event.
func guardrailErrorJSON(v *guardrail.Verdict, ref signalpub.NoticeReference) string {
	data, _ := json.Marshal(openAIError{Error: guardrailRefusal(v, ref).fields()})
	return string(data)
}

// anthropicGuardrailErrorJSON is the refusal in the Anthropic stream error
// frame, the frame the Messages stream already uses for a provider error.
func anthropicGuardrailErrorJSON(v *guardrail.Verdict, ref signalpub.NoticeReference) string {
	b := guardrailRefusal(v, ref)
	errObj := map[string]any{"type": guardrailErrorType, "code": b.code, "message": b.message}
	if b.stage != "" {
		errObj["stage"] = b.stage
	}
	if b.reference != "" {
		errObj["reference"] = b.reference
	}
	data, _ := json.Marshal(map[string]any{"type": "error", "error": errObj})
	return string(data)
}

// ---------------------------------------------------------------------------
// Input stage

// applyInputGuardrails runs the input stage on texts and writes the masked
// values back. tools names the texts that are tool results
// (guardrail_slot.go). It returns false after it has written a refusal.
func (h *Handler) applyInputGuardrails(w http.ResponseWriter, ctx *schemas.BifrostContext, provider, model, traffic string, texts, tools []*string) bool {
	pipe, refused := h.guardrailPipeline(ctx, provider, model, guardrail.StageInput, traffic)
	if refused != nil {
		h.writeGuardrailRefusalContext(ctx, w, provider, model, refused)
		return false
	}
	if pipe == nil || len(texts) == 0 {
		return true
	}
	// The tool results are always marked: a tool_results detector reads them
	// only, and an adapter can read them in another way (Azure Prompt
	// Shields reads them as documents). Only a trusted assembler's marks and
	// envelopes are honoured (guardrail_slot.go).
	if blocked := checkInputScoped(ctx, pipe, texts, tools, AssemblerFromContext(ctx).Trusted, h.observeInputParts); blocked != nil {
		h.writeGuardrailRefusalContext(ctx, w, provider, model, blocked)
		return false
	}
	return true
}

func chatMessageContentTexts(c *schemas.ChatMessageContent, out []*string) []*string {
	if c == nil {
		return out
	}
	if c.ContentStr != nil {
		out = append(out, c.ContentStr)
	}
	for i := range c.ContentBlocks {
		if c.ContentBlocks[i].Text != nil {
			out = append(out, c.ContentBlocks[i].Text)
		}
	}
	return out
}

func chatRequestTexts(req *schemas.BifrostChatRequest) []*string {
	var out []*string
	for i := range req.Input {
		out = chatMessageContentTexts(req.Input[i].Content, out)
	}
	return out
}

// responsesMessageTexts returns the text parts of msgs: message content and
// the output of every tool result (function_call_output and
// custom_tool_call_output as a string or content blocks, shell call output).
func responsesMessageTexts(msgs []schemas.ResponsesMessage, out []*string) []*string {
	for i := range msgs {
		if c := msgs[i].Content; c != nil {
			if c.ContentStr != nil {
				out = append(out, c.ContentStr)
			}
			for j := range c.ContentBlocks {
				if c.ContentBlocks[j].Text != nil {
					out = append(out, c.ContentBlocks[j].Text)
				}
			}
		}
		out = responsesToolOutputTexts(msgs[i].ResponsesToolMessage, out)
	}
	return out
}

// responsesToolOutputTexts returns the text of a tool result item.
func responsesToolOutputTexts(tm *schemas.ResponsesToolMessage, out []*string) []*string {
	if tm == nil || tm.Output == nil {
		return out
	}
	o := tm.Output
	if o.ResponsesToolCallOutputStr != nil {
		out = append(out, o.ResponsesToolCallOutputStr)
	}
	for j := range o.ResponsesFunctionToolCallOutputBlocks {
		if o.ResponsesFunctionToolCallOutputBlocks[j].Text != nil {
			out = append(out, o.ResponsesFunctionToolCallOutputBlocks[j].Text)
		}
	}
	for j := range o.ResponsesShellCallOutput {
		out = append(out, &o.ResponsesShellCallOutput[j].Stdout, &o.ResponsesShellCallOutput[j].Stderr)
	}
	return out
}

func responsesRequestTexts(req *schemas.BifrostResponsesRequest) []*string {
	var out []*string
	if req.Params != nil && req.Params.Instructions != nil {
		out = append(out, req.Params.Instructions)
	}
	return responsesMessageTexts(req.Input, out)
}

func textRequestTexts(req *schemas.BifrostTextCompletionRequest) []*string {
	if req.Input == nil {
		return nil
	}
	var out []*string
	if req.Input.PromptStr != nil {
		out = append(out, req.Input.PromptStr)
	}
	for i := range req.Input.PromptArray {
		out = append(out, &req.Input.PromptArray[i])
	}
	return out
}

func embeddingRequestTexts(req *schemas.BifrostEmbeddingRequest) []*string {
	var out []*string
	for i := range req.Input {
		for j := range req.Input[i].Content {
			if req.Input[i].Content[j].Text != nil {
				out = append(out, req.Input[i].Content[j].Text)
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Output stage, non-streamed

// applyOutputGuardrails runs the output stage on the answer's texts and
// tool-call arguments in place. It returns the refusing verdict, or nil.
func (h *Handler) applyOutputGuardrails(ctx *schemas.BifrostContext, provider, model string, t guardTargets) *guardrail.Verdict {
	pipe, refused := h.guardrailPipeline(ctx, provider, model, guardrail.StageOutput, policy.TrafficGeneration)
	if refused != nil {
		return refused
	}
	if pipe == nil {
		return nil
	}
	return checkTargets(ctx, pipe, t)
}

func chatResponseTargets(resp *schemas.BifrostChatResponse) guardTargets {
	var t guardTargets
	if resp == nil {
		return t
	}
	for i := range resp.Choices {
		c := &resp.Choices[i]
		if c.ChatNonStreamResponseChoice != nil && c.Message != nil {
			t.texts = chatMessageContentTexts(c.Message.Content, t.texts)
			if am := c.Message.ChatAssistantMessage; am != nil {
				for j := range am.ToolCalls {
					t.args = append(t.args, &am.ToolCalls[j].Function.Arguments)
				}
			}
		}
		if c.TextCompletionResponseChoice != nil && c.Text != nil {
			t.texts = append(t.texts, c.Text)
		}
	}
	return t
}

func textResponseTargets(resp *schemas.BifrostTextCompletionResponse) guardTargets {
	var t guardTargets
	if resp == nil {
		return t
	}
	for i := range resp.Choices {
		c := &resp.Choices[i]
		if c.TextCompletionResponseChoice != nil && c.Text != nil {
			t.texts = append(t.texts, c.Text)
		}
	}
	return t
}

func responsesResponseTargets(resp *schemas.BifrostResponsesResponse) guardTargets {
	var t guardTargets
	if resp == nil {
		return t
	}
	t.texts = responsesMessageTexts(resp.Output, nil)
	for i := range resp.Output {
		t = responsesToolCallTargets(resp.Output[i].ResponsesToolMessage, t)
	}
	return t
}

// responsesToolCallTargets adds the arguments of a function_call item (JSON)
// and the input of a custom_tool_call item (free text).
func responsesToolCallTargets(tm *schemas.ResponsesToolMessage, t guardTargets) guardTargets {
	if tm == nil {
		return t
	}
	if tm.Arguments != nil {
		t.args = append(t.args, tm.Arguments)
	}
	if tm.ResponsesCustomToolCall != nil {
		t.texts = append(t.texts, &tm.ResponsesCustomToolCall.Input)
	}
	return t
}

// ---------------------------------------------------------------------------
// Output stage, streamed

// guardedStream filters the text and the tool-call arguments of one streamed
// answer. Each text channel (a chat choice, a Responses content part) has its
// own filter; each tool call has its own argument buffer
// (guardrail_toolargs.go).
type guardedStream struct {
	pipe *guardrail.Pipeline
	// refused is set when an agent-scoped row with a closed fail mode could
	// not be evaluated: the first event ends the stream with it.
	refused *guardrail.Verdict
	filters map[string]*guardrail.StreamFilter
	order   []string
	// args holds the tool-call arguments of the answer, by call.
	args      map[string]*argsBuffer
	argsOrder []string
	// chat: the last chunk's id, model and object, for the synthetic chunk
	// that carries the held text when the stream closes without a finish.
	lastChat *schemas.BifrostChatResponse
	// responses: the coordinates of each filter's channel.
	coords map[string]responsesCoord
}

type responsesCoord struct {
	outputIndex  *int
	contentIndex *int
	itemID       *string
}

// newGuardedStream returns nil when no output row selects the request.
func (h *Handler) newGuardedStream(ctx *schemas.BifrostContext, provider, model string) *guardedStream {
	pipe, refused := h.guardrailPipeline(ctx, provider, model, guardrail.StageOutput, policy.TrafficGeneration)
	if refused != nil {
		return &guardedStream{refused: refused}
	}
	if pipe == nil {
		return nil
	}
	return &guardedStream{
		pipe: pipe, filters: map[string]*guardrail.StreamFilter{}, coords: map[string]responsesCoord{},
		args: map[string]*argsBuffer{},
	}
}

func (g *guardedStream) filter(key string) *guardrail.StreamFilter {
	f, ok := g.filters[key]
	if !ok {
		f = g.pipe.NewStream()
		g.filters[key] = f
		g.order = append(g.order, key)
	}
	return f
}

// chatChunk filters the content deltas and the tool-call argument deltas of
// a chat chunk in place. A nil stream (no output row) changes nothing.
func (g *guardedStream) chatChunk(ctx context.Context, resp *schemas.BifrostChatResponse) *guardrail.Verdict {
	if g == nil || resp == nil {
		return nil
	}
	if g.refused != nil {
		return g.refused
	}
	g.lastChat = resp
	for i := range resp.Choices {
		c := &resp.Choices[i]
		if c.ChatStreamResponseChoice == nil {
			continue
		}
		if c.Delta != nil && len(c.Delta.ToolCalls) > 0 {
			c.Delta.ToolCalls = g.chatToolDeltas(c.Index, c.Delta.ToolCalls)
		}
		f := g.filter("chat:" + strconv.Itoa(c.Index))
		text := ""
		if c.Delta != nil && c.Delta.Content != nil {
			text = *c.Delta.Content
		}
		out, blocked := f.Push(ctx, text)
		if blocked != nil {
			return blocked
		}
		var calls []schemas.ChatAssistantMessageToolCall
		if c.FinishReason != nil {
			tail, b := f.Finish(ctx)
			if b != nil {
				return b
			}
			out += tail
			if calls, b = g.finishChatTools(ctx, c.Index); b != nil {
				return b
			}
		}
		if len(calls) > 0 {
			if c.Delta == nil {
				c.Delta = &schemas.ChatStreamResponseChoiceDelta{}
			}
			c.Delta.ToolCalls = append(c.Delta.ToolCalls, calls...)
		}
		if out == "" && (c.Delta == nil || c.Delta.Content == nil) {
			continue
		}
		if c.Delta == nil {
			c.Delta = &schemas.ChatStreamResponseChoiceDelta{}
		}
		c.Delta.Content = &out
	}
	return nil
}

// finishChat releases the text and the tool-call arguments still held when
// the provider closed the stream without a finish reason. It returns a
// synthetic chunk carrying them (or nil), or the refusing verdict.
func (g *guardedStream) finishChat(ctx context.Context) (*schemas.BifrostChatResponse, *guardrail.Verdict) {
	if g == nil {
		return nil, nil
	}
	if g.refused != nil {
		return nil, g.refused
	}
	var choices []schemas.BifrostResponseChoice
	byIndex := map[int]int{}
	choice := func(index int) *schemas.ChatStreamResponseChoiceDelta {
		pos, ok := byIndex[index]
		if !ok {
			pos = len(choices)
			byIndex[index] = pos
			choices = append(choices, schemas.BifrostResponseChoice{
				Index:                    index,
				ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{Delta: &schemas.ChatStreamResponseChoiceDelta{}},
			})
		}
		return choices[pos].Delta
	}
	for _, key := range g.order {
		tail, blocked := g.filters[key].Finish(ctx)
		if blocked != nil {
			return nil, blocked
		}
		if tail == "" {
			continue
		}
		index, _ := strconv.Atoi(strings.TrimPrefix(key, "chat:"))
		content := tail
		choice(index).Content = &content
	}
	for _, key := range g.argsOrder {
		b := g.args[key]
		if b.chat == nil {
			continue
		}
		calls, blocked := g.finishChatTools(ctx, b.chat.choice)
		if blocked != nil {
			return nil, blocked
		}
		if len(calls) > 0 {
			d := choice(b.chat.choice)
			d.ToolCalls = append(d.ToolCalls, calls...)
		}
	}
	if len(choices) == 0 {
		return nil, nil
	}
	out := &schemas.BifrostChatResponse{Choices: choices, Object: "chat.completion.chunk"}
	if g.lastChat != nil {
		out.ID, out.Model, out.Created = g.lastChat.ID, g.lastChat.Model, g.lastChat.Created
	}
	return out, nil
}

func responsesKey(outputIndex, contentIndex *int) string {
	o, c := 0, 0
	if outputIndex != nil {
		o = *outputIndex
	}
	if contentIndex != nil {
		c = *contentIndex
	}
	return "resp:" + strconv.Itoa(o) + ":" + strconv.Itoa(c)
}

func guardrailIndex(v int) *int { return &v }

// responsesEvent filters one Responses stream event in place. It returns the
// events to send before it (a delta that releases held text or held
// arguments ahead of a done event), whether to drop the event itself (an
// argument delta the stream holds), or the refusing verdict.
func (g *guardedStream) responsesEvent(ctx context.Context, sr *schemas.BifrostResponsesStreamResponse) ([]*schemas.BifrostResponsesStreamResponse, bool, *guardrail.Verdict) {
	if g == nil || sr == nil {
		return nil, false, nil
	}
	if g.refused != nil {
		return nil, false, g.refused
	}
	switch sr.Type {
	case schemas.ResponsesStreamResponseTypeOutputTextDelta:
		key := responsesKey(sr.OutputIndex, sr.ContentIndex)
		if _, seen := g.coords[key]; !seen {
			g.coords[key] = responsesCoord{outputIndex: sr.OutputIndex, contentIndex: sr.ContentIndex, itemID: sr.ItemID}
		}
		text := ""
		if sr.Delta != nil {
			text = *sr.Delta
		}
		out, blocked := g.filter(key).Push(ctx, text)
		if blocked != nil {
			return nil, false, blocked
		}
		sr.Delta = &out
		return nil, false, nil

	case schemas.ResponsesStreamResponseTypeOutputTextDone:
		key := responsesKey(sr.OutputIndex, sr.ContentIndex)
		before, full, blocked := g.finishKey(ctx, key, sr.Text)
		if blocked != nil {
			return nil, false, blocked
		}
		if full != nil {
			sr.Text = full
		}
		return before, false, nil

	case schemas.ResponsesStreamResponseTypeContentPartDone:
		if sr.Part == nil || sr.Part.Text == nil {
			return nil, false, nil
		}
		key := responsesKey(sr.OutputIndex, sr.ContentIndex)
		before, full, blocked := g.finishKey(ctx, key, sr.Part.Text)
		if blocked != nil {
			return nil, false, blocked
		}
		sr.Part.Text = full
		return before, false, nil

	case schemas.ResponsesStreamResponseTypeOutputItemAdded:
		g.responsesItemAdded(sr)
		return nil, false, nil

	case schemas.ResponsesStreamResponseTypeFunctionCallArgumentsDelta,
		schemas.ResponsesStreamResponseTypeCustomToolCallInputDelta:
		return nil, g.responsesArgsDelta(sr), nil

	case schemas.ResponsesStreamResponseTypeFunctionCallArgumentsDone:
		before, blocked := g.resolveResponsesArgs(ctx, sr.OutputIndex, sr.ItemID, true, &sr.Arguments)
		return before, false, blocked

	case schemas.ResponsesStreamResponseTypeCustomToolCallInputDone:
		before, blocked := g.resolveResponsesArgs(ctx, sr.OutputIndex, sr.ItemID, false, &sr.Input)
		return before, false, blocked

	case schemas.ResponsesStreamResponseTypeOutputItemDone:
		if sr.Item == nil {
			return nil, false, nil
		}
		before, blocked := g.responsesItemArgs(ctx, sr.OutputIndex, sr.Item)
		if blocked != nil {
			return nil, false, blocked
		}
		if sr.Item.Content == nil {
			return before, false, nil
		}
		for ci := range sr.Item.Content.ContentBlocks {
			block := &sr.Item.Content.ContentBlocks[ci]
			if block.Text == nil {
				continue
			}
			ev, full, blocked := g.finishKey(ctx, responsesKey(sr.OutputIndex, guardrailIndex(ci)), block.Text)
			if blocked != nil {
				return nil, false, blocked
			}
			block.Text = full
			before = append(before, ev...)
		}
		return before, false, nil

	case schemas.ResponsesStreamResponseTypeCompleted, schemas.ResponsesStreamResponseTypeIncomplete:
		if sr.Response == nil {
			return nil, false, nil
		}
		var before []*schemas.BifrostResponsesStreamResponse
		for oi := range sr.Response.Output {
			item := &sr.Response.Output[oi]
			ev, blocked := g.responsesItemArgs(ctx, guardrailIndex(oi), item)
			if blocked != nil {
				return nil, false, blocked
			}
			before = append(before, ev...)
			c := item.Content
			if c == nil {
				continue
			}
			for ci := range c.ContentBlocks {
				block := &c.ContentBlocks[ci]
				if block.Text == nil {
					continue
				}
				ev, full, blocked := g.finishKey(ctx, responsesKey(guardrailIndex(oi), guardrailIndex(ci)), block.Text)
				if blocked != nil {
					return nil, false, blocked
				}
				block.Text = full
				before = append(before, ev...)
			}
		}
		return before, false, nil
	}
	return nil, false, nil
}

// finishKey ends the channel key. It returns a delta event carrying the
// released tail (when the channel held text) and the masked full text to put
// in a done event. A done event for a channel that streamed no delta is
// checked whole.
func (g *guardedStream) finishKey(ctx context.Context, key string, full *string) ([]*schemas.BifrostResponsesStreamResponse, *string, *guardrail.Verdict) {
	f, ok := g.filters[key]
	if !ok {
		if full == nil {
			return nil, nil, nil
		}
		masked, blocked := g.pipe.Check(ctx, *full)
		if blocked != nil {
			return nil, nil, blocked
		}
		return nil, &masked, nil
	}
	tail, blocked := f.Finish(ctx)
	if blocked != nil {
		return nil, nil, blocked
	}
	released := f.Released()
	var before []*schemas.BifrostResponsesStreamResponse
	if tail != "" {
		before = append(before, g.deltaEvent(key, tail))
	}
	return before, &released, nil
}

func (g *guardedStream) deltaEvent(key, text string) *schemas.BifrostResponsesStreamResponse {
	coord := g.coords[key]
	return &schemas.BifrostResponsesStreamResponse{
		Type:         schemas.ResponsesStreamResponseTypeOutputTextDelta,
		OutputIndex:  coord.outputIndex,
		ContentIndex: coord.contentIndex,
		ItemID:       coord.itemID,
		Delta:        &text,
	}
}

// finishResponses releases the text and the tool-call arguments of channels
// that never got a done event before the provider closed the stream.
func (g *guardedStream) finishResponses(ctx context.Context) ([]*schemas.BifrostResponsesStreamResponse, *guardrail.Verdict) {
	if g == nil {
		return nil, nil
	}
	if g.refused != nil {
		return nil, g.refused
	}
	var out []*schemas.BifrostResponsesStreamResponse
	for _, key := range g.order {
		tail, blocked := g.filters[key].Finish(ctx)
		if blocked != nil {
			return nil, blocked
		}
		if tail != "" {
			out = append(out, g.deltaEvent(key, tail))
		}
	}
	for _, key := range g.argsOrder {
		b := g.args[key]
		if b.resp == nil || b.resolved != nil {
			continue
		}
		before, blocked := g.resolveResponsesArgs(ctx, b.resp.outputIndex, b.resp.itemID, b.json, nil)
		if blocked != nil {
			return nil, blocked
		}
		out = append(out, before...)
	}
	return out, nil
}
