package llmproxy

// stream_drain.go — settles billing for a streamed response whose SSE loop
// exited before the provider's authoritative usage trailer arrived (issue #9,
// DECISIONS.md 2026-08-05).
//
// The problem: all three SSE dialects bill only from the final usage chunk. Any
// early exit — client disconnect (SSE write error), mid-stream provider error,
// failed stream setup — returned before that chunk, so the whole streamed
// response was unbilled. Disconnecting just before stream end yielded free
// inference: a reachable hard-budget bypass.
//
// Why a drain alone does not fix it: the chunk producer is bifrost's stream
// goroutine, and it is bound to the context the handler hands to core. When
// that context is the request context, net/http cancels it on client
// disconnect, bifrost returns from its read loop
// (providers/openai/openai.go: `select { case <-ctx.Done(): return }`) and
// SetupStreamCancellation closes the raw provider socket. The trailer is
// destroyed by the very cancellation we are trying to bill for, and a drain
// drains a dead channel. This is what sank the first attempt (see
// wip/round5-6-unshipped).
//
// The fix, in two halves:
//  1. newStreamContext builds the provider context from
//     context.WithoutCancel(r.Context()) and hands the handler an explicit
//     cancel (streamCancel). A client disconnect no longer tears the provider
//     stream down; we decide when it dies.
//  2. On early exit the still-live channel is handed to a detached drain
//     (streamSettler.settleEarly) which waits up to the grace period for the
//     authoritative usage chunk, then cancels.
//
// Since issue #1201 a CALLER disconnect does not come here: settleDisconnect
// (stream_disconnect.go) cancels the provider at once and bills an estimate.
// The grace drain below settles the other early exits (provider error,
// guardrail block, failed stream setup).
//
// What is deliberately NOT here: any estimate. An observed-output-bytes
// estimate on the money path was the second rejected attempt: it contradicts
// the standing "no estimate ever reaches a billed amount" rule, over-bills
// inline-base64 multimodal by orders of magnitude, and cannot tell a clean
// close from a disconnect. observedOutBytes below is an OBSERVABILITY dimension
// on the loss event only; it must never reach a cost calculation.
//
// When no trailer arrives the settler falls back ONE step, to the provider's
// own accumulated count at the cut (accumulatedUsage, issue #79). That is a
// provider-reported measure of work done, not a guess, so the no-estimate rule
// stands. It is a FLOOR on the real usage, so a stream billed that way STILL
// publishes budget.unbilled_stream. Below that floor — a count that is
// indistinguishable from a provider placeholder, or no count at all — NOTHING
// is billed and the loss event is all that happens.

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

// Stream-grace bounds (DECISIONS.md 2026-08-05). At a typical 40–120 output
// tokens/sec, 5 s covers roughly the last ~400 generated tokens — the window in
// which a "disconnect just before the end" would otherwise buy free inference.
// Past ~15 s we would no longer be catching a trailer, only financing an
// abandoned generation, so the configured value is clamped.
const (
	DefaultStreamGrace = 5 * time.Second
	MaxStreamGrace     = 15 * time.Second

	// DefaultStreamDrainLimit bounds how many abandoned streams may be kept
	// alive concurrently. Each one holds a goroutine AND an open provider
	// socket for up to the grace period, so a disconnect storm without this
	// bound is a resource amplifier pointed at both us and the provider.
	DefaultStreamDrainLimit = 256

	// SaturatedStreamGrace is the (much shorter) grace given to a drain that
	// could not take a slot from the bounded pool. Saturation must NOT mean
	// "bill nothing": the resource being protected is a provider socket that is
	// about to close anyway, and the common late-disconnect case delivers its
	// trailer within a few hundred milliseconds. Cutting straight to grace=0
	// would fail OPEN — destroying a recoverable trailer — which is the very
	// bypass issue #9 exists to close (gateway-review blocker 2, human decision
	// 2026-08-05).
	SaturatedStreamGrace = 500 * time.Millisecond

	// drainPerProjectDivisor derives the per-project slot cap from the global
	// limit. Without a per-project bound the pool is a shared fate: one tenant
	// disconnecting in a storm starves every other tenant's drains down to the
	// saturated grace. Derived rather than a second env knob so operators have
	// one number to reason about.
	drainPerProjectDivisor = 8

	// drainHardTimeout bounds the wait AFTER the provider context is cancelled.
	// Cancellation makes bifrost close the socket and `defer CloseStream`, so
	// the channel closes promptly in every normal case; this is the backstop
	// for a wedged provider, and it caps how long a drain can run in total
	// (grace + drainHardTimeout).
	drainHardTimeout = 10 * time.Second

	// drainShutdownTimeout replaces drainHardTimeout once graceful shutdown has
	// started: a wedged provider must not hold the pod's termination grace for
	// grace+drainHardTimeout when we have already stopped waiting for its
	// trailer (gateway-review).
	drainShutdownTimeout = 1 * time.Second
)

// Exit reasons for a stream that produced no authoritative usage. Emitted as
// the `reason` dimension of budget.unbilled_stream — keep the set closed so it
// is alarmable.
const (
	lossReasonWriteError       = "write_error"         // SSE write failed: the client is gone
	lossReasonClientGone       = "client_disconnected" // request context cancelled while the provider was silent
	lossReasonProviderError    = "provider_error"      // mid-stream BifrostError chunk
	lossReasonBeginStreamFail  = "begin_stream_failed" // ResponseWriter could not start SSE
	lossReasonCleanCloseNoTrai = "no_trailer_on_clean_close"
	// lossReasonBillingRefused: the authoritative usage WAS recovered but the
	// billing increment was refused (billing drain already in progress), so
	// real, known spend was dropped. Distinct from the no-usage reasons above
	// because it is a gateway-side loss, not a provider-side one — alarm on it
	// separately.
	lossReasonBillingRefused = "billing_refused"
	// lossReasonPartialProviderUsage: no terminal trailer arrived, so the
	// stream settled from the provider's accumulated count at the cut (issue
	// #79). Money WAS billed on this one — the event stays because a partial
	// count is a FLOOR, not the total: the difference is unknown and unbilled.
	// Billing something is not the same as billing correctly, and only this
	// event keeps that gap visible.
	lossReasonPartialProviderUsage = "partial_provider_usage"
)

// placeholderOutputTokens is the output count a provider reports before it
// generates anything. Anthropic's message_start (and the Bedrock-Anthropic
// twin, on both dialects) carries input_tokens plus output_tokens: 1, and
// accumulateAnthropicResponsesUsage MAX-merges usage while the real
// output_tokens arrives exactly once, in message_delta, at the very end. A
// mid-stream cut therefore sees the message_start value unchanged.
//
// An accumulated count at or below this floor is INDISTINGUISHABLE from that
// placeholder, so it is not evidence of work done and is never billed. The
// cost of the rule is one output token on a provider that really did stop
// after one; the cost of dropping it is an ~89% underbill across the whole
// Anthropic dialect, reported as a successful bill (issue #79).
const placeholderOutputTokens = 1

// nextChunk reads the next chunk from a stream channel while also watching the
// client. It returns more=false when the provider closed the channel OR the
// client went away.
//
// Watching clientGone is not an optimisation. Once the provider stream is
// decoupled from the request context (issue #9), a disconnect no longer closes
// the channel, and the loop only discovers it by failing a write — which needs
// a chunk to write. A provider that goes quiet after the client leaves would
// otherwise park this handler goroutine until the provider's own idle timeout
// (bifrost: 120 s by default). Watching the request context bounds that to the
// disconnect itself, and makes the disconnect path deterministic instead of
// dependent on write timing.
type streamExit int

const (
	streamExitChunk    streamExit = iota // a chunk was delivered
	streamExitChanDone                   // the provider closed the channel
	streamExitClient                     // the client went away
)

func nextChunk(
	ch chan *schemas.BifrostStreamChunk,
	clientGone <-chan struct{},
) (*schemas.BifrostStreamChunk, streamExit) {
	select {
	case c, ok := <-ch:
		if !ok {
			// A closed channel wins even when the client also vanished: the
			// provider genuinely finished, so this is a clean completion. Left
			// to select's random choice the two would be indistinguishable and
			// a completed stream could be mislabelled a disconnect (and burn a
			// drain slot for an already-closed channel).
			return nil, streamExitChanDone
		}
		return c, streamExitChunk
	case <-clientGone:
		// Re-check the channel: if the producer closed while we were being
		// woken, prefer the clean exit for the same reason.
		select {
		case c, ok := <-ch:
			if !ok {
				return nil, streamExitChanDone
			}
			return c, streamExitChunk
		default:
			return nil, streamExitClient
		}
	}
}

// Drain outcomes: what the detached drain managed to do about the exit reason.
const (
	drainOutcomeChannelClosed = "channel_closed" // producer finished within the grace
	drainOutcomeGraceExpired  = "grace_expired"  // grace elapsed, no trailer
	drainOutcomeHardTimeout   = "hard_timeout"   // provider wedged after cancellation
	drainOutcomeSaturated     = "drain_saturated"
	drainOutcomeShuttingDown  = "shutting_down"
	drainOutcomeDisabled      = "disabled" // LLM_STREAM_GRACE_MS=0
	drainOutcomeInline        = "inline"   // no drain ran (clean close / nil channel)
)

// unbilledStreamEventType is the gateway.events.* event emitted when a stream
// ends with no provider-reported usage. It is the metered counterpart of the
// billing we cannot do: the loss is explicitly observable, never silent.
const unbilledStreamEventType = "budget.unbilled_stream"

// streamCancel owns the cancellation of a decoupled stream context. Exactly one
// of the SSE loop or the detached drain settles a stream, but both may reach
// cancel on error paths, and the drain runs on another goroutine — so the call
// is made idempotent rather than relying on call-site discipline.
type streamCancel struct {
	once sync.Once
	fn   context.CancelFunc
}

// cancel tears the provider stream down. Safe to call any number of times, from
// any goroutine, and on a nil receiver (handlers built without a stream context).
func (c *streamCancel) cancel() {
	if c == nil {
		return
	}
	c.once.Do(func() {
		if c.fn != nil {
			c.fn()
		}
	})
}

// usageExtractor pulls provider-reported usage out of a stream chunk. ok=false
// means this chunk carries no usage (the overwhelming majority).
type usageExtractor func(*schemas.BifrostStreamChunk) (in, out int64, ok bool)

// chatUsageFromChunk reads usage from the OpenAI chat SSE dialect: the final
// chunk before [DONE] carries Usage; earlier chunks have Usage=nil.
func chatUsageFromChunk(c *schemas.BifrostStreamChunk) (int64, int64, bool) {
	if c == nil || c.BifrostChatResponse == nil || c.BifrostChatResponse.Usage == nil {
		return 0, 0, false
	}
	in, out := usageFromChatResponse(c.BifrostChatResponse)
	return in, out, true
}

// isTerminalResponsesEvent reports whether a Responses-API stream event is the
// one that carries FINAL usage.
//
// This gate is load-bearing. bifrost maps Anthropic's message_start to
// response.created, and message_start already carries usage — input_tokens
// plus output_tokens:1 (providers/anthropic/anthropic.go:978-982, and the
// BifrostContextKeyStreamAccumulatedUsage handle registered at :1524 exists
// precisely so a mid-stream cancel can see it). Accepting usage from any event
// therefore made gotUsage true from chunk #1 on /llm/v1/messages: a mid-stream
// disconnect billed "input + 1 output token" AS AUTHORITATIVE and, because
// gotUsage was set, suppressed the budget.unbilled_stream event entirely.
// That converts a visible, alarmable loss into an invisible underbill across
// the whole dialect — strictly worse than the bug issue #9 set out to fix.
func isTerminalResponsesEvent(t schemas.ResponsesStreamResponseType) bool {
	switch t {
	case schemas.ResponsesStreamResponseTypeCompleted,
		schemas.ResponsesStreamResponseTypeIncomplete,
		schemas.ResponsesStreamResponseTypeFailed:
		return true
	default:
		return false
	}
}

// responsesUsageFromChunk reads FINAL usage from the Responses-API dialect
// (also the Anthropic /v1/messages framing, which consumes the same chunk
// stream): only the terminal event's usage is authoritative. Partial,
// mid-stream usage is deliberately ignored — billing it would understate the
// output tokens while masking the fact that we did (see
// isTerminalResponsesEvent).
func responsesUsageFromChunk(c *schemas.BifrostStreamChunk) (int64, int64, bool) {
	if c == nil || c.BifrostResponsesStreamResponse == nil {
		return 0, 0, false
	}
	sr := c.BifrostResponsesStreamResponse
	if !isTerminalResponsesEvent(sr.Type) {
		return 0, 0, false
	}
	if sr.Response == nil || sr.Response.Usage == nil {
		return 0, 0, false
	}
	in, out := usageFromResponsesResponse(sr.Response)
	return in, out, true
}

// chatDeltaBytes counts the streamed output payload bytes on a chat chunk:
// content, refusal, reasoning and tool-call argument deltas.
//
// The count has TWO uses, and the second is on the money path:
//
//  1. observedOutBytes, the magnitude hint on budget.unbilled_stream. It is
//     not a token count and is never billed.
//  2. The disconnect estimate (issue #1201, DECISIONS.md 2026-11-02). After a
//     write to the caller SUCCEEDS, the SSE loop passes this count to
//     streamSettler.relayed, and relayedOutputTokens bills relayed bytes / 4
//     as the floor of the output estimate when the caller disconnects.
//
// So a change to what this function counts CHANGES THE BILL on a caller
// disconnect. TestDeltaBytes_CountingIsPinned pins the counting.
func chatDeltaBytes(c *schemas.BifrostStreamChunk) int64 {
	if c == nil || c.BifrostChatResponse == nil {
		return 0
	}
	var n int64
	for i := range c.BifrostChatResponse.Choices {
		sc := c.BifrostChatResponse.Choices[i].ChatStreamResponseChoice
		if sc == nil || sc.Delta == nil {
			continue
		}
		d := sc.Delta
		if d.Content != nil {
			n += int64(len(*d.Content))
		}
		if d.Refusal != nil {
			n += int64(len(*d.Refusal))
		}
		if d.Reasoning != nil {
			n += int64(len(*d.Reasoning))
		}
		for j := range d.ToolCalls {
			n += int64(len(d.ToolCalls[j].Function.Arguments))
		}
	}
	return n
}

// responsesDeltaBytes counts the streamed output payload bytes on a
// Responses-API chunk. Only the incremental Delta is counted: the *.done
// events re-carry text already streamed as deltas. It has the same two uses
// as chatDeltaBytes, so a change here also CHANGES THE BILL on a caller
// disconnect.
func responsesDeltaBytes(c *schemas.BifrostStreamChunk) int64 {
	if c == nil {
		return 0
	}
	return responsesEventDeltaBytes(c.BifrostResponsesStreamResponse)
}

// responsesEventDeltaBytes is responsesDeltaBytes for one Responses event.
// The relay loops use it on the events they wrote (relayedResponses).
func responsesEventDeltaBytes(ev *schemas.BifrostResponsesStreamResponse) int64 {
	if ev == nil || ev.Delta == nil {
		return 0
	}
	return int64(len(*ev.Delta))
}

// streamSettler accumulates billable evidence while an SSE loop — and, after an
// early exit, the detached drain — consumes a stream, and settles the stream
// exactly once.
//
// Billing evidence is provider-reported usage and nothing else. Providers emit
// cumulative counts, so a later usage chunk overrides an earlier one.
type streamSettler struct {
	h               *Handler
	loop            string
	provider, model string
	projectID       string
	// userID is captured with projectID rather than read from the context at
	// settle time: the detached drain outlives the request, and the member the
	// call is billed to must be the one who made it (issue #321).
	userID string
	// executionID is captured for the same reason userID is, and it is the
	// reason the settle below rebuilds a context instead of using
	// context.Background() directly: the drain settles from a DETACHED context,
	// so an execution id read at settle time would always be empty and every
	// streamed agent turn would be missing from the ledger's agent breakdown —
	// silently, as an absence rather than an error.
	executionID string
	ctx         *schemas.BifrostContext
	sc          *streamCancel
	ch          chan *schemas.BifrostStreamChunk
	usageFrom   usageExtractor
	deltaFrom   func(*schemas.BifrostStreamChunk) int64
	in, out     int64
	gotUsage    bool
	// cacheRead and cacheWrite are the prompt-cache counts of the usage block
	// that set in/out. They feed the request log only, never the bill.
	cacheRead, cacheWrite int64
	gotCache              bool
	// reasoning is the reasoning count of the same usage block (ADR-0038
	// decision 5). It feeds the request log only, never the bill.
	reasoning    int64
	gotReasoning bool
	// billedReasoning is the reasoning count report settled on
	// (settleBilledReasoning); the detached billing context carries it to the
	// usage ledger row.
	billedReasoning  int64
	observedOutBytes int64
	settled          bool
	// promptEstimate, seenPrompt, relayedChunks and relayedBytes feed the
	// estimate billed when the CALLER disconnects (stream_disconnect.go,
	// issue #1201). They reach the money path only there.
	promptEstimate              func() int64
	seenPrompt                  int64
	relayedChunks, relayedBytes int64
	// estimated is true when in/out are an estimate (settleDisconnect).
	estimated bool
	// logUsage is the request log's enrichment handle, captured while the
	// request context still carries it.
	//
	// It cannot be reached through billingContext(): that context is
	// context.Background() by design, so requestlog.FromContext() answers nil
	// there and the chokepoint in updateUsageUnits records nothing. Every
	// streamed request therefore logged 0 prompt and 0 completion tokens, while
	// its provider, model and call count were correct — the shape that makes an
	// analytics TOKENS tile read 0 next to a correct CALLS tile.
	logUsage *requestlog.Enrichment
	// chanClosed records that the provider channel reached closure. It gates
	// the read of the accumulated-usage handle in accumulatedUsage(): the
	// handle is a pointer the provider goroutine mutates IN PLACE, and every
	// bifrost provider closes the channel from that same goroutine, after its
	// last write (`defer { HandleStreamCancellation...; CloseStream }`). The
	// close is therefore the only happens-before edge that makes the read
	// safe. Without this gate the money path carries a data race.
	chanClosed bool
	// holds are the request's degraded-mode reservations. The settler pins
	// them when it settles (pinHolds), while the HTTP handler still runs,
	// because report() can bill after the handler returned. report() drops
	// the pin when it ends; the billing path pins on its own.
	holds *failmode.Holds
	unpin func()
	// admittedAt is the request's admission time (metrics.AdmittedAt), the
	// start of time to first token; zero when the request log middleware
	// did not run. firstToken latches the one observation (relayed).
	admittedAt time.Time
	firstToken bool
}

// newChatSettler builds the settler for the OpenAI chat SSE dialect.
func (h *Handler) newChatSettler(
	loop string,
	ctx *schemas.BifrostContext,
	sc *streamCancel,
	provider, model string,
	ch chan *schemas.BifrostStreamChunk,
) *streamSettler {
	return &streamSettler{
		h: h, loop: loop, provider: provider, model: model,
		projectID:   identityProjectFromCtx(ctx),
		userID:      identityUserFromCtx(ctx),
		executionID: identityExecutionFromCtx(ctx),
		ctx:         ctx, sc: sc, ch: ch,
		logUsage:       requestlog.FromContext(ctx),
		promptEstimate: promptEstimateFrom(ctx),
		usageFrom:      chatUsageFromChunk, deltaFrom: chatDeltaBytes,
		admittedAt: metrics.AdmittedAt(ctx),
	}
}

// newResponsesSettler builds the settler for the Responses-API dialect and for
// the Anthropic /v1/messages framing over the same chunk stream.
func (h *Handler) newResponsesSettler(
	loop string,
	ctx *schemas.BifrostContext,
	sc *streamCancel,
	provider, model string,
	ch chan *schemas.BifrostStreamChunk,
) *streamSettler {
	return &streamSettler{
		h: h, loop: loop, provider: provider, model: model,
		projectID:   identityProjectFromCtx(ctx),
		userID:      identityUserFromCtx(ctx),
		executionID: identityExecutionFromCtx(ctx),
		ctx:         ctx, sc: sc, ch: ch,
		logUsage:       requestlog.FromContext(ctx),
		promptEstimate: promptEstimateFrom(ctx),
		usageFrom:      responsesUsageFromChunk, deltaFrom: responsesDeltaBytes,
		admittedAt: metrics.AdmittedAt(ctx),
	}
}

// observe folds one consumed chunk into the accumulator. Called from the SSE
// loop and from the detached drain — never concurrently: the loop hands the
// channel over and returns.
func (s *streamSettler) observe(c *schemas.BifrostStreamChunk) {
	if c == nil {
		return
	}
	if in, out, ok := s.usageFrom(c); ok {
		s.in, s.out, s.gotUsage = in, out, true
		// The cache split rides the same usage block, so it is taken from the
		// same chunk the extractor accepted — for the Responses dialect that is
		// the terminal event, never message_start.
		s.cacheRead, s.cacheWrite, s.gotCache = cacheTokensFromChunk(c)
		s.reasoning, s.gotReasoning = reasoningTokensFromChunk(c)
	}
	if p := chunkPromptTokens(c); p > s.seenPrompt {
		s.seenPrompt = p
	}
	if s.deltaFrom != nil {
		s.observedOutBytes += s.deltaFrom(c)
	}
}

// accumulatedUsage reads the provider's own count of the tokens it had already
// processed when the gateway cut the stream (issue #79).
//
// Source. The count comes from the context handle
// (schemas.BifrostContextKeyStreamAccumulatedUsage), which every streaming
// provider registers once and mutates in place, and which the gateway already
// owns. It is deliberately NOT read from the cancellation chunk: bifrost
// delivers that chunk with `select { case ch <- chunk: ; case <-ctx.Done(): }`
// against the context the gateway has ALREADY cancelled — which is what
// produced the chunk — so both cases are ready and Go picks at random. Sourcing
// money from that select bills roughly half of the cut streams (measured: 19 of
// 40). The handle is deterministic.
//
// Safety. The handle is read ONLY after the channel closed. See chanClosed.
//
// Evidence, not estimate. These are provider-reported counts of work the
// provider did, so they do not breach the no-estimate rule (DECISIONS.md,
// Money). A count at or below the placeholder floor is rejected, because it
// reports no work at all — see placeholderOutputTokens.
func (s *streamSettler) accumulatedUsage() (int64, int64, bool) {
	if !s.chanClosed || s.ctx == nil {
		return 0, 0, false
	}
	u, ok := s.ctx.Value(schemas.BifrostContextKeyStreamAccumulatedUsage).(*schemas.BifrostLLMUsage)
	if !ok || u == nil {
		return 0, 0, false
	}
	in, out := int64(u.PromptTokens), int64(u.CompletionTokens)
	if in < 0 || out < 0 {
		// A negative count is a provider or decode fault, never a bill.
		return 0, 0, false
	}
	if out <= placeholderOutputTokens {
		return 0, 0, false
	}
	return in, out, true
}

// recordLogTokens attaches the stream's token counts to the request log row.
//
// It runs on the REQUEST goroutine, at the moment the settle starts, and that
// is the whole point. The middleware emits the row from a defer when the
// handler returns, so a count written by the detached drain arrives too late
// and is dropped by the seal. Everything this function needs is already known
// here: the trailer if one arrived, and otherwise the provider's accumulated
// count, which is readable as soon as the channel closed.
//
// A stream that the client cut records the estimate settleDisconnect billed
// (issue #1201), so the per-agent spend cap, which reads this row, sees it. A
// stream cut on another early exit records 0 when no count was known yet: the
// drain still bills, and a refused increment still publishes
// `budget.unbilled_stream`.
func (s *streamSettler) recordLogTokens() {
	in, out, ok := s.in, s.out, s.gotUsage
	cacheRead, cacheWrite, gotCache := s.cacheRead, s.cacheWrite, s.gotCache
	reasoning, gotReasoning := s.reasoning, s.gotReasoning
	if !ok {
		in, out, ok = s.accumulatedUsage()
		if ok {
			cacheRead, cacheWrite, gotCache = s.accumulatedCacheTokens()
			reasoning, gotReasoning = s.accumulatedReasoningTokens()
		}
	}
	if ok {
		s.logUsage.SetTokens(in, out)
		if gotCache {
			s.logUsage.SetCacheTokens(cacheRead, cacheWrite)
		}
		if gotReasoning {
			s.logUsage.SetReasoningTokens(reasoning)
		}
	}
	// The key bifrost selected is on the request's own BifrostContext, which
	// this settler holds; billingContext() is detached and carries none.
	if s.ctx != nil {
		s.logUsage.SetCredentialOwner(account.SelectedCredentialOwner(s.ctx))
	}
}

// settleBilledReasoning takes the reasoning count the ledger row carries
// (ADR-0038 decision 5) from the same evidence report bills: the trailer,
// which may have arrived during the grace drain, after recordLogTokens ran;
// else, on the accumulated-usage path, the provider's handle. It runs in
// report, after the drain, so a trailer the drain recovered is never lost to
// the ledger. An estimate (caller disconnect) carries none.
func (s *streamSettler) settleBilledReasoning(partial bool) {
	switch {
	case partial:
		if reasoning, ok := s.accumulatedReasoningTokens(); ok {
			s.billedReasoning = reasoning
		}
	case s.gotReasoning && !s.estimated:
		s.billedReasoning = s.reasoning
	}
}

// accumulatedCacheTokens reads the cache split from the same provider handle
// accumulatedUsage reads, under the same rule: only after the channel closed.
// The caller calls it only when accumulatedUsage accepted the handle.
func (s *streamSettler) accumulatedCacheTokens() (read, write int64, ok bool) {
	if !s.chanClosed || s.ctx == nil {
		return 0, 0, false
	}
	u, _ := s.ctx.Value(schemas.BifrostContextKeyStreamAccumulatedUsage).(*schemas.BifrostLLMUsage)
	return cacheTokensFromLLMUsage(u)
}

// accumulatedReasoningTokens is accumulatedCacheTokens for the reasoning
// count, under the same rule.
func (s *streamSettler) accumulatedReasoningTokens() (int64, bool) {
	if !s.chanClosed || s.ctx == nil {
		return 0, false
	}
	u, _ := s.ctx.Value(schemas.BifrostContextKeyStreamAccumulatedUsage).(*schemas.BifrostLLMUsage)
	return reasoningTokensFromLLMUsage(u)
}

// reasoningTokensFromChunk reads the reasoning count from a usage-carrying
// stream chunk of either dialect.
func reasoningTokensFromChunk(c *schemas.BifrostStreamChunk) (int64, bool) {
	if c == nil {
		return 0, false
	}
	if chat := c.BifrostChatResponse; chat != nil {
		return reasoningTokensFromLLMUsage(chat.Usage)
	}
	if sr := c.BifrostResponsesStreamResponse; sr != nil && sr.Response != nil {
		return reasoningTokensFromResponsesUsage(sr.Response.Usage)
	}
	return 0, false
}

// cacheTokensFromChunk reads the prompt-cache counts from a usage-carrying
// stream chunk of either dialect.
func cacheTokensFromChunk(c *schemas.BifrostStreamChunk) (read, write int64, ok bool) {
	if c == nil {
		return 0, 0, false
	}
	if chat := c.BifrostChatResponse; chat != nil {
		return cacheTokensFromLLMUsage(chat.Usage)
	}
	if sr := c.BifrostResponsesStreamResponse; sr != nil && sr.Response != nil {
		return cacheTokensFromResponsesUsage(sr.Response.Usage)
	}
	return 0, 0, false
}

// settleClean settles a stream whose channel the SSE loop consumed to closure.
// The producer is finished, so there is nothing left to drain: bill the
// authoritative usage if the trailer arrived, else fall through to report(),
// which tries the provider's accumulated count and meters what it cannot bill.
//
// Note this path is also reached when a disconnect happens to surface as a
// channel close rather than a write error. That is fine and needs no
// discriminator: with the decoupled context the producer is not torn down by
// the disconnect, so a channel close here really does mean the provider
// finished.
func (s *streamSettler) settleClean() {
	if s.settled {
		return // defence in depth: a stream is billed at most once
	}
	s.settled = true
	s.pinHolds()
	// The SSE loop consumed the channel to closure, so the producer has
	// finished. That is the happens-before edge accumulatedUsage() needs.
	s.chanClosed = true
	s.sc.cancel()
	// Record the tokens BEFORE the branch below: one of its two arms hands the
	// settle to a goroutine, and the row is written by then.
	s.recordLogTokens()
	if s.gotUsage {
		// Billing is already async (spawnBillingGoroutine); nothing blocks here.
		s.report(lossReasonCleanCloseNoTrai, drainOutcomeInline)
		return
	}
	// The loss path publishes to NATS synchronously (up to the 150ms flush
	// bound). The client already has its terminal frame, so do not hang the
	// tail of the request on it.
	s.reportOffRequest(lossReasonCleanCloseNoTrai, drainOutcomeInline)
}

// reportOffRequest runs report on a goroutine tracked on drainWg, so a NATS
// publish in the settle does not hold the tail of the request. When the drain
// group is already closed (late shutdown), it reports inline: an untracked
// goroutine could outlive the billing drain and lose the settle.
func (s *streamSettler) reportOffRequest(reason, outcome string) {
	if !s.h.trackDrain() {
		s.report(reason, outcome)
		return
	}
	go func() {
		defer s.h.drainWg.Done()
		s.report(reason, outcome)
	}()
}

// settleEarly takes ownership of a still-open channel after an early exit and
// settles the stream on a detached goroutine.
//
// The grace period is the whole point: the provider context is NOT bound to the
// client request, so the producer is still alive and may still deliver the
// usage trailer. We wait for it, bounded, then cancel.
//
// Draining is mandatory even when the grace is zero or unavailable: bifrost's
// GateSendChunk blocks on `responseChan <- chunk` (with a ctx.Done guard), so a
// channel nobody reads and nobody cancels wedges a provider goroutine forever.
func (s *streamSettler) settleEarly(reason string) {
	if s.settled {
		return
	}
	s.settled = true
	s.pinHolds()
	// Record what is known now. The drain that follows runs after the row is
	// written, so a count it recovers cannot reach the log.
	s.recordLogTokens()

	if s.ch == nil {
		s.sc.cancel()
		s.report(reason, drainOutcomeInline)
		return
	}

	grace := s.h.streamGrace
	outcome := ""
	slotHeld := false

	switch {
	case grace <= 0:
		// Mechanism disabled by configuration (LLM_STREAM_GRACE_MS=0).
		outcome = drainOutcomeDisabled
	case s.h.drainsClosing.Load() != 0:
		// Shutting down: never hold the pod's termination grace hostage to a
		// provider trailer.
		grace = 0
		outcome = drainOutcomeShuttingDown
	case !s.h.drainLimit.acquire(s.projectID):
		// Saturated. Do NOT drop to grace=0: that fails open, destroying a
		// trailer that is often milliseconds away, which is the bypass this
		// whole mechanism exists to close. Take the short grace instead
		// (human decision 2026-08-05, gateway-review blocker 2).
		if grace > SaturatedStreamGrace {
			grace = SaturatedStreamGrace
		}
		outcome = drainOutcomeSaturated
		inUse, total, per := s.h.drainLimit.snapshot()
		s.h.logger.Warn("stream drain pool saturated; falling back to the short grace",
			"loop", s.loop, "provider", s.provider, "model", s.model,
			"project_id", s.projectID, "grace", grace,
			"in_use", inUse, "limit", total, "per_project_limit", per)
	default:
		slotHeld = true
	}

	if grace <= 0 {
		// No waiting: tear the producer down now. The goroutine below still
		// drains so the producer's pending send unblocks and CloseStream runs.
		s.sc.cancel()
	}

	// Track the drain on drainWg — NOT billingWg — so DrainBilling can wait for
	// drains to settle before it closes billing. Tracking is unconditional
	// until the drain group actually closes in phase 2: a drain spawned during
	// the HTTP-drain window (which is EVERY drain on the shutdown path, since
	// phase 1 runs first) must be waited on, or billing closes underneath it
	// and its recovered spend is dropped.
	tracked := s.h.trackDrain()
	go func() {
		defer func() {
			if tracked {
				s.h.drainWg.Done()
			}
		}()
		if slotHeld {
			defer s.h.drainLimit.release(s.projectID)
		}
		defer s.sc.cancel() // backstop: idempotent

		drained := s.drain(grace)
		if outcome == "" || outcome == drainOutcomeSaturated {
			// A saturated drain still reports what actually happened when the
			// short grace was not enough, so operators can tell "we were full"
			// from "full AND we lost the trailer".
			if outcome == drainOutcomeSaturated && drained != drainOutcomeChannelClosed {
				outcome = drainOutcomeSaturated + "/" + drained
			} else if outcome == "" {
				outcome = drained
			}
		}
		s.sc.cancel() // release the provider socket before the billing round-trip
		s.report(reason, outcome)
	}()
}

// drain consumes the channel until it closes, the grace expires, or the hard
// backstop fires. It returns the drain outcome.
func (s *streamSettler) drain(grace time.Duration) string {
	var graceC <-chan time.Time
	if grace > 0 {
		t := time.NewTimer(grace)
		defer t.Stop()
		graceC = t.C
	}
	// Absolute cap: grace (waiting for the trailer) plus the post-cancellation
	// window in which a healthy provider closes the channel.
	hard := time.NewTimer(grace + drainHardTimeout)
	defer hard.Stop()

	closingC := s.h.drainClosing
	graceExpired := false
	shutdownCut := false

	for {
		select {
		case chunk, ok := <-s.ch:
			if !ok {
				// The producer has unwound. Record the happens-before edge
				// accumulatedUsage() needs before any return below.
				s.chanClosed = true
				// Distinguish "the producer finished inside the grace" from
				// "we cut it off and it then unwound": both close the channel,
				// but only the first means the grace was sufficient. Collapsing
				// them would make grace_expired unreportable and hide a grace
				// that is too short for real traffic.
				switch {
				case shutdownCut:
					// Truncated by graceful shutdown, not by a short grace.
					// Collapsing the two would make shutdown truncation and a
					// too-short grace identical on an operator's dashboard.
					return drainOutcomeShuttingDown
				case graceExpired:
					return drainOutcomeGraceExpired
				default:
					return drainOutcomeChannelClosed
				}
			}
			s.observe(chunk)
		case <-graceC:
			// Grace elapsed with no trailer: stop paying for generation the
			// client abandoned. Keep reading until the producer unwinds.
			graceC = nil
			graceExpired = true
			s.sc.cancel()
		case <-closingC:
			// Graceful shutdown started while we were waiting. Shrink the hard
			// backstop too: a wedged provider must cost the pod's termination
			// grace at most drainShutdownTimeout, not the full grace+backstop.
			closingC = nil // a closed channel stays ready; do not spin on it
			graceC = nil
			shutdownCut = true
			hard.Reset(drainShutdownTimeout)
			s.sc.cancel()
		case <-hard.C:
			s.h.logger.Warn("stream drain: provider channel never closed after cancellation; abandoning",
				"loop", s.loop, "provider", s.provider, "model", s.model,
				"project_id", s.projectID, "grace", grace)
			return drainOutcomeHardTimeout
		}
	}
}

// report settles the stream: bill the provider's numbers, or meter the loss.
// The one exception is a caller disconnect: settleDisconnect sets an estimate
// (estimated=true) before it calls report, and report bills it and publishes
// estimated_on_disconnect (issue #1201).
//
// Precedence of billable evidence is strict, and it only ever moves UP:
//
//	terminal trailer  >  provider-accumulated partial  >  nothing
//
// The partial is consulted ONLY when no trailer arrived, so a recovered
// trailer always wins and can never be overwritten downward (issue #79).
func (s *streamSettler) report(reason, outcome string) {
	// The settle's pin drops when it ends. A bill below pinned the holds on
	// its own, so they stay until that bill lands.
	if s.unpin != nil {
		defer s.unpin()
	}
	partial := false
	if !s.gotUsage {
		if in, out, ok := s.accumulatedUsage(); ok {
			s.in, s.out, s.gotUsage, partial = in, out, true, true
			s.h.logger.Info(s.loop+": no trailer; settling from the provider's accumulated count at the cut",
				"provider", s.provider, "model", s.model, "project_id", s.projectID,
				"reason", reason, "drain_outcome", outcome,
				"input_tokens", s.in, "output_tokens", s.out)
		}
	}
	s.settleBilledReasoning(partial)
	if s.gotUsage {
		// We recovered the authoritative numbers — but the increment can still
		// be refused (graceful shutdown already set billingClosing). If that
		// happens the spend is gone, and it must NOT disappear as a lone WARN:
		// it is exactly the loss this event exists to make alarmable
		// (gateway-review blocker 1, reproduced on the deploy path).
		switch s.h.updateUsage(s.billingContext(), s.provider, s.model, s.in, s.out, s.projectID, s.userID) {
		case billBilled:
			if s.estimated {
				// Billed from an estimate (caller disconnect, issue #1201).
				s.reportEstimatedBill(reason, outcome)
				return
			}
			if partial {
				// Billed, and STILL reported. A partial count is a floor on
				// the real usage, so the remainder is an underbill of unknown
				// size. Suppressing the event here is what turned the first
				// attempt at issue #79 into an invisible ~89% underbill.
				s.reportPartialBill(reason, outcome)
			}
			return
		case billNotBillable:
			// Nothing was billable in the first place (no gate wired, no
			// resolvable project, zero-priced model). Not a loss — do NOT
			// alarm, or the one signal that detects real loss drowns. That
			// holds for a partial too: no money moved, so there is no gap.
			return
		case billRefused:
		}
		s.h.logger.Warn(s.loop+": provider usage recovered but the billing increment was refused; spend dropped",
			"provider", s.provider, "model", s.model, "project_id", s.projectID,
			"reason", reason, "drain_outcome", outcome, "partial", partial,
			"input_tokens", s.in, "output_tokens", s.out)
		s.h.publishStreamLossEvent(unbilledStreamPayload{
			ProjectID:             s.projectID,
			Provider:              s.provider,
			Model:                 s.model,
			Reason:                lossReasonBillingRefused,
			DrainOutcome:          outcome,
			ObservedOutputBytes:   s.observedOutBytes,
			ExitReason:            reason,
			PartialInputTokens:    onlyIf(partial, s.in),
			PartialOutputTokens:   onlyIf(partial, s.out),
			EstimatedInputTokens:  onlyIf(s.estimated, s.in),
			EstimatedOutputTokens: onlyIf(s.estimated, s.out),
		})
		return
	}
	s.h.logger.Warn(s.loop+": stream ended with no provider usage; response unbilled",
		"provider", s.provider, "model", s.model, "project_id", s.projectID,
		"reason", reason, "drain_outcome", outcome,
		"observed_output_bytes", s.observedOutBytes)
	s.h.publishUnbilledStreamEvent(s.projectID, s.provider, s.model, reason, outcome, s.observedOutBytes)
}

// reportPartialBill records a stream that WAS billed, but only from the
// provider's accumulated count at the cut. It rides budget.unbilled_stream so
// an operator who alarms on that event sees it, and carries its own `reason`
// so the two cases stay separable on a dashboard.
func (s *streamSettler) reportPartialBill(reason, outcome string) {
	s.h.publishStreamLossEvent(unbilledStreamPayload{
		ProjectID:           s.projectID,
		Provider:            s.provider,
		Model:               s.model,
		Reason:              lossReasonPartialProviderUsage,
		DrainOutcome:        outcome,
		ObservedOutputBytes: s.observedOutBytes,
		ExitReason:          reason,
		PartialInputTokens:  s.in,
		PartialOutputTokens: s.out,
	})
}

// onlyIf returns n when cond holds, else 0. It keeps the partial and the
// estimated token fields empty on every event that is not of that kind.
func onlyIf(cond bool, n int64) int64 {
	if !cond {
		return 0
	}
	return n
}

// slotLimiter bounds a pool of long-lived slots both globally and per project.
// The global bound protects the pod; the per-project bound stops one tenant from
// consuming the whole pool and degrading everyone else (gateway-review blocker
// 2). Two pools use it, and they are deliberately SEPARATE instances: an
// abandoned-stream drain and a realtime session hold different resources for
// different lengths of time, so a disconnect storm must not consume the
// capacity a live call needs.
type slotLimiter struct {
	mu         sync.Mutex
	total      int
	inUse      int
	perProject int
	byProject  map[string]int
}

// newSlotLimiter builds a limiter for n concurrent slots, with the per-project
// cap derived as n/divisor (floor 1). n <= 0 returns nil, meaning unbounded
// (unit-test construction).
func newSlotLimiter(n, divisor int) *slotLimiter {
	if n <= 0 {
		return nil
	}
	per := n / divisor
	if per < 1 {
		per = 1
	}
	return &slotLimiter{total: n, perProject: per, byProject: make(map[string]int)}
}

// newDrainLimiter builds the abandoned-stream drain pool. Each in-flight drain
// holds a goroutine AND an open provider socket for up to the stream grace.
func newDrainLimiter(n int) *slotLimiter {
	return newSlotLimiter(n, drainPerProjectDivisor)
}

// effectiveDrainGrace reports the grace a NEW drain would receive right now:
// the configured value while the gateway is serving, 0 once shutdown has
// disarmed it. Exposed so the arm/disarm boundary is directly assertable —
// hoisting the disarm ahead of the HTTP drain silently disabled disconnect
// billing for the entire deploy window and no test could see it (round 3).
func (h *Handler) effectiveDrainGrace() time.Duration {
	if h.streamGrace <= 0 || h.drainsClosing.Load() != 0 {
		return 0
	}
	return h.streamGrace
}

// acquire takes a slot for projectID. It never blocks: a caller that cannot get
// one falls back to the saturated grace rather than queueing, because queueing
// would hold the provider socket open anyway — the resource the bound protects.
func (l *slotLimiter) acquire(projectID string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inUse >= l.total || l.byProject[projectID] >= l.perProject {
		return false
	}
	l.inUse++
	l.byProject[projectID]++
	return true
}

// release returns a slot. Releasing a project down to zero drops its map entry
// so the map cannot grow without bound across projects.
func (l *slotLimiter) release(projectID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inUse > 0 {
		l.inUse--
	}
	if n := l.byProject[projectID]; n <= 1 {
		delete(l.byProject, projectID)
	} else {
		l.byProject[projectID] = n - 1
	}
}

// snapshot reports current usage (tests and future gauges).
func (l *slotLimiter) snapshot() (inUse, total, perProject int) {
	if l == nil {
		return 0, 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inUse, l.total, l.perProject
}

// unbilledStreamPayload is the budget.unbilled_stream event body. It is the
// alarmable record of spend the gateway could not attribute.
//
// ObservedOutputBytes is a magnitude hint for operators — raw SSE delta bytes,
// NOT tokens and NOT a cost. Nothing may derive money from it.
type unbilledStreamPayload struct {
	ProjectID           string `json:"project_id"`
	Provider            string `json:"provider"`
	Model               string `json:"model"`
	Reason              string `json:"reason"`
	DrainOutcome        string `json:"drain_outcome"`
	ObservedOutputBytes int64  `json:"observed_output_bytes"`

	// ExitReason carries the stream's exit trigger on the events whose Reason
	// reports HOW the stream settled instead (partial_provider_usage,
	// billing_refused). It is empty on the plain loss events, where Reason is
	// already the exit trigger.
	ExitReason string `json:"exit_reason,omitempty"`
	// PartialInputTokens and PartialOutputTokens are the provider-accumulated
	// counts a stream settled from when no terminal trailer arrived (issue
	// #79). They are a FLOOR on the real usage, never the total — the
	// remainder is unknown and stays unbilled, which is what makes this event
	// necessary even on a stream that WAS billed. Zero on every other event.
	PartialInputTokens  int64 `json:"partial_input_tokens,omitempty"`
	PartialOutputTokens int64 `json:"partial_output_tokens,omitempty"`
	// EstimatedInputTokens and EstimatedOutputTokens are the estimate a
	// stream was billed from after a caller disconnect (issue #1201). Zero on
	// every other event.
	EstimatedInputTokens  int64 `json:"estimated_input_tokens,omitempty"`
	EstimatedOutputTokens int64 `json:"estimated_output_tokens,omitempty"`
}

// publishUnbilledStreamEvent emits budget.unbilled_stream onto gateway.events.*
// so a stream the gateway could not bill is externally visible and alarmable
// (issue #9 acceptance criterion: "the loss is explicitly metered and alarmed").
// Best-effort: a publish failure is logged, never fatal — the WARN log remains.
func (h *Handler) publishUnbilledStreamEvent(projectID, provider, model, reason, outcome string, outBytes int64) {
	h.publishStreamLossEvent(unbilledStreamPayload{
		ProjectID:           projectID,
		Provider:            provider,
		Model:               model,
		Reason:              reason,
		DrainOutcome:        outcome,
		ObservedOutputBytes: outBytes,
	})
}

// publishStreamLossEvent publishes one budget.unbilled_stream body. It is the
// shared body of publishUnbilledStreamEvent and the partial-bill event, so
// both normalise the project id and bound the publish the same way.
func (h *Handler) publishStreamLossEvent(p unbilledStreamPayload) {
	pub := h.budget().ops
	if pub == nil {
		return
	}
	// Normalise the identity exactly like the billing path does: projectID
	// comes from a header, and every sibling money/event path routes it through
	// parseProjectID before use. An unresolvable project has no budget row and
	// nothing to attribute, so there is nothing to publish.
	pid := parseProjectID(p.ProjectID)
	if pid < 0 {
		h.logger.Warn("unbilled-stream event: unresolvable project id; loss not attributable",
			"project_id", p.ProjectID, "provider", p.Provider, "model", p.Model, "reason", p.Reason)
		return
	}
	scopeID := strconv.Itoa(pid)
	p.ProjectID = scopeID
	payload, err := json.Marshal(p)
	if err != nil {
		h.logger.Warn("unbilled-stream event: marshal payload failed", "err", err)
		return
	}
	env, err := json.Marshal(softAlertEnvelope{
		Type:      unbilledStreamEventType,
		Source:    "elitea-llm-gateway",
		Payload:   payload,
		Timestamp: time.Now().UTC(),
	})
	if err != nil {
		h.logger.Warn("unbilled-stream event: marshal envelope failed", "err", err)
		return
	}
	// Detached context: the request context is cancelled by now, by design.
	pubCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := pub.PublishOpsEvent(pubCtx, env); err != nil {
		h.logger.Warn("unbilled-stream event: publish failed", "project_id", scopeID, "err", err)
	}
}

// billingContext is the detached context the settle path bills under.
//
// context.Background() with the captured execution id put back on it. The drain
// deliberately outlives the request — that is what makes a client disconnect
// still settle the money — so it cannot carry the request's own context. The
// execution id has to be re-attached rather than re-read, because there is
// nothing left to read it from.
func (s *streamSettler) billingContext() context.Context {
	base := context.Background()
	// The holds ride the billing context so updateUsage can take them and
	// release them after the cost is billed (human decision, DECISIONS.md
	// 2026-10-22). They are the only request state this context carries
	// besides the execution id.
	if s.holds != nil {
		base = failmode.WithHolds(base, s.holds)
	}
	if s.billedReasoning > 0 {
		base = withLedgerReasoningTokens(base, s.billedReasoning)
	}
	if s.executionID == "" {
		return base
	}
	return context.WithValue(base, contextKeyExecutionID, s.executionID)
}

// pinHolds pins the request's degraded-mode reservations for the settle. It
// runs in the HTTP handler's goroutine, before the handler returns and drops
// the request's own pin, so the holds cannot go before report() bills.
func (s *streamSettler) pinHolds() {
	if s.ctx == nil {
		return
	}
	s.holds = failmode.HoldsFrom(s.ctx)
	s.unpin = s.holds.Pin()
}
