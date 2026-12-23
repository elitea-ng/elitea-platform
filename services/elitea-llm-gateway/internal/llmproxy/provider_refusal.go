package llmproxy

// provider_refusal.go: the provider's own safety filter result as the
// security signal content.provider_refusal (ADR-0058 section 3 and decision
// 3 "Coverage, stated", story E1.13, issue 2354).
//
// A provider refusal is a fact about the provider's answer. It changes
// nothing the caller gets: the answer or the error is passed through
// exactly as before, and the signal is only added beside it.
//
// ONE recogniser, ONE table (providerRefusalReasons). It runs behind the
// seams that already see the decoded answer: the unary chat, text,
// responses and messages answers (Chat, writeGuardedUnary, Messages), the
// final chunk of a streamed chat answer and the final event of a streamed
// responses or messages answer, and the provider error writer
// (logProviderRefusalContext) for a prompt the provider refused.
//
// The strings, verified against github.com/maximhq/bifrost/core v1.14.1,
// the version go.mod pins. Core normalises most of them before the gateway
// sees them, so the table holds both the normalised and the raw spelling:
//   - OpenAI and Azure OpenAI: finish reason content_filter; Azure's
//     prompt-level filter is an error with code content_filter.
//   - Anthropic: stop reason refusal. Core passes it through on a chat
//     answer and turns it into the incomplete reason content_filter on a
//     responses or messages answer (anthropicResponsesStatus).
//   - Gemini and Vertex AI: finish reasons SAFETY, PROHIBITED_CONTENT,
//     BLOCKLIST, SPII (and RECITATION, LANGUAGE, the IMAGE_* reasons) are
//     all content_filter after core (geminiFinishReasonToBifrost); a prompt
//     feedback block reason is an empty choice with content_filter on a chat
//     answer, and the error code invalid_prompt on a responses answer.
//   - Bedrock: stop reason content_filtered becomes content_filter;
//     guardrail_intervened passes through.
//
// The dialect (the detector name) is decided by the reason when only one
// dialect speaks it, else by the provider that served the request. The
// reason label is the reason as the gateway saw it, lower-cased.
//
// One signal per request, also when the gateway retries or falls back to
// another provider, or when several choices stop on the filter: the first
// recognition claims the request (requestlog.Enrichment.ClaimProviderRefusal)
// and the signal carries the request-log row's event id. A request without
// a request log has no event id and publishes nothing.
//
// The signal holds the provider, the model (when it fits the label
// grammar), the stage and the reason as bounded labels; never text.

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// signalProviderRefusal is the signal type of a provider refusal.
const signalProviderRefusal = "content.provider_refusal"

// providerRefusalReasons is the one table of provider filter results: the
// reason as the gateway sees it, and the dialect that alone speaks it (""
// when several do and the serving provider decides).
var providerRefusalReasons = map[string]string{
	"content_filter":           "",
	"content_filtered":         guardrailoutcome.ProviderFilterBedrock,
	"guardrail_intervened":     guardrailoutcome.ProviderFilterBedrock,
	"refusal":                  guardrailoutcome.ProviderFilterAnthropic,
	"safety":                   guardrailoutcome.ProviderFilterGemini,
	"prohibited_content":       guardrailoutcome.ProviderFilterGemini,
	"blocklist":                guardrailoutcome.ProviderFilterGemini,
	"spii":                     guardrailoutcome.ProviderFilterGemini,
	"image_safety":             guardrailoutcome.ProviderFilterGemini,
	"image_prohibited_content": guardrailoutcome.ProviderFilterGemini,
}

// providerDialects maps a serving provider to its dialect.
var providerDialects = map[string]string{
	"openai":    guardrailoutcome.ProviderFilterOpenAI,
	"azure":     guardrailoutcome.ProviderFilterOpenAI,
	"anthropic": guardrailoutcome.ProviderFilterAnthropic,
	"gemini":    guardrailoutcome.ProviderFilterGemini,
	"vertex":    guardrailoutcome.ProviderFilterGemini,
	"bedrock":   guardrailoutcome.ProviderFilterBedrock,
}

// providerRefusal is one recognised provider filter result.
type providerRefusal struct {
	// provider is the provider that served the answer.
	provider string
	dialect  string
	reason   string
	stage    signalpub.Stage
}

// dialectOf is the dialect of a serving provider.
func dialectOf(provider string) string {
	if d, ok := providerDialects[strings.ToLower(gatewaycodes.NormalizeProvider(provider))]; ok {
		return d
	}
	return guardrailoutcome.ProviderFilterOther
}

// recogniseFinishReason recognises a finish or stop reason of an answer.
func recogniseFinishReason(provider, reason string) (providerRefusal, bool) {
	key := strings.ToLower(strings.TrimSpace(reason))
	dialect, ok := providerRefusalReasons[key]
	if !ok {
		return providerRefusal{}, false
	}
	if dialect == "" {
		dialect = dialectOf(provider)
	}
	return providerRefusal{provider: provider, dialect: dialect, reason: key, stage: signalpub.StageOutput}, true
}

// recogniseProviderError recognises a provider error that refused the
// prompt: an error code content_filter (Azure's prompt filter), or the
// invalid_prompt code core gives a Gemini prompt block.
func recogniseProviderError(provider string, bErr *schemas.BifrostError) (providerRefusal, bool) {
	if bErr == nil || bErr.Error == nil || bErr.Error.Code == nil {
		return providerRefusal{}, false
	}
	code := strings.ToLower(strings.TrimSpace(*bErr.Error.Code))
	dialect := dialectOf(provider)
	switch {
	case code == "content_filter":
	case code == "invalid_prompt" && dialect == guardrailoutcome.ProviderFilterGemini:
	default:
		return providerRefusal{}, false
	}
	return providerRefusal{provider: provider, dialect: dialect, reason: code, stage: signalpub.StageInput}, true
}

// recogniseAnswer recognises the filter result of a decoded answer: a chat
// or text completion (unary or a streamed chunk) or a responses answer.
func recogniseAnswer(provider string, resp any) (providerRefusal, bool) {
	switch r := resp.(type) {
	case *schemas.BifrostChatResponse:
		if r != nil {
			return recogniseChoices(servedProvider(provider, r.ExtraFields), r.Choices)
		}
	case *schemas.BifrostTextCompletionResponse:
		if r != nil {
			return recogniseChoices(servedProvider(provider, r.ExtraFields), r.Choices)
		}
	case *schemas.BifrostResponsesResponse:
		if r != nil {
			return recogniseResponses(servedProvider(provider, r.ExtraFields), r)
		}
	}
	return providerRefusal{}, false
}

// servedProvider is the provider that served the answer (a fallback may
// differ from the one asked for), else the one asked for.
func servedProvider(asked string, extra schemas.BifrostResponseExtraFields) string {
	if p := extra.RoutingInfo.Provider; p != "" {
		return string(p)
	}
	return asked
}

func recogniseChoices(provider string, choices []schemas.BifrostResponseChoice) (providerRefusal, bool) {
	for i := range choices {
		if fr := choices[i].FinishReason; fr != nil {
			if pr, ok := recogniseFinishReason(provider, *fr); ok {
				return pr, true
			}
		}
	}
	return providerRefusal{}, false
}

func recogniseResponses(provider string, r *schemas.BifrostResponsesResponse) (providerRefusal, bool) {
	if r.StopReason != nil {
		if pr, ok := recogniseFinishReason(provider, *r.StopReason); ok {
			return pr, true
		}
	}
	if d := r.IncompleteDetails; d != nil {
		if pr, ok := recogniseFinishReason(provider, d.Reason); ok {
			return pr, true
		}
	}
	if e := r.Error; e != nil && strings.EqualFold(e.Code, "invalid_prompt") && dialectOf(provider) == guardrailoutcome.ProviderFilterGemini {
		return providerRefusal{provider: provider, dialect: guardrailoutcome.ProviderFilterGemini, reason: "invalid_prompt", stage: signalpub.StageInput}, true
	}
	return providerRefusal{}, false
}

// noteAnswerRefusal publishes the provider refusal of a decoded answer, if
// it is one. It never changes the answer and never blocks.
func (h *Handler) noteAnswerRefusal(ctx context.Context, provider, model string, resp any) {
	if h == nil || h.signals == nil {
		return
	}
	if pr, ok := recogniseAnswer(provider, resp); ok {
		h.publishProviderRefusal(ctx, provider, model, pr)
	}
}

// noteErrorRefusal publishes the provider refusal of a provider error, if
// it is one.
func (h *Handler) noteErrorRefusal(ctx context.Context, provider, model string, bErr *schemas.BifrostError) {
	if h == nil || h.signals == nil {
		return
	}
	if pr, ok := recogniseProviderError(provider, bErr); ok {
		h.publishProviderRefusal(ctx, provider, model, pr)
	}
}

// publishProviderRefusal publishes the request's one provider refusal.
func (h *Handler) publishProviderRefusal(ctx context.Context, provider, model string, pr providerRefusal) {
	if ctx == nil {
		return
	}
	enrichment := requestlog.FromContext(ctx)
	if enrichment.EventID() == uuid.Nil {
		return
	}
	src := refusalSourceFromContext(ctx)
	if pr.provider != "" {
		provider = pr.provider
	}
	// Built before the claim: a recognition that gives no signal must not
	// use up the request's one signal for a later recognition that does.
	s, ok := providerRefusalSignal(pr, provider, model, src)
	if !ok || !enrichment.ClaimProviderRefusal() {
		return
	}
	h.signals.Publish(s)
}

// providerRefusalSignal builds the signal of one provider refusal.
func providerRefusalSignal(pr providerRefusal, provider, model string, src refusalSignalSource) (signalpub.Signal, bool) {
	if src.eventID == uuid.Nil {
		return signalpub.Signal{}, false
	}
	id, err := signalpub.ParseEventID(src.eventID.String())
	if err != nil {
		return signalpub.Signal{}, false
	}
	typ, err := signalpub.ParseType(signalProviderRefusal)
	if err != nil {
		return signalpub.Signal{}, false
	}
	disposition, err := signalpub.ParseDisposition(guardrailoutcome.DispositionBlocked)
	if err != nil {
		return signalpub.Signal{}, false
	}
	at := src.at
	if at.IsZero() {
		at = time.Now()
	}
	s := signalpub.NewSignal(id, typ, disposition, at)
	if c, ok := guardrailoutcome.RefusalConfidence(guardrailoutcome.ProviderFilterComponent, pr.dialect); ok {
		s.Confidence = signalpub.Confidence(c)
	}
	component, err1 := signalpub.ParseToken(guardrailoutcome.ProviderFilterComponent)
	name, err2 := signalpub.ParseToken(pr.dialect)
	if err1 != nil || err2 != nil {
		return signalpub.Signal{}, false
	}
	s.Detector = &signalpub.Detector{Component: component, Name: name, Type: name}
	labels := []string{labelOf("reason", pr.reason), labelOf("provider", gatewaycodes.NormalizeProvider(provider))}
	if model != "" {
		labels = append(labels, labelOf("model", model))
	}
	for _, l := range labels {
		if p, err := signalpub.ParseLabel(l); err == nil {
			s.Labels = append(s.Labels, p)
		}
	}
	s.ProjectID = objectids.ProjectIDFromInt64(positiveID(src.projectID))
	s.UserID = positiveID(src.userID)
	if e, err := signalpub.ParseExecutionID(src.executionID); err == nil {
		s.ExecutionID = e
	}
	s.Stage = pr.stage
	if rt, err := signalpub.ParseRouteTemplate(src.route); err == nil {
		s.Route = rt
	}
	return s, true
}

// labelOf renders "<key>:<value>" in the label grammar
// (^[a-z0-9][a-z0-9_.:-]{0,63}$): the value is lower-cased, "/" and "@"
// (a provider prefix, a version suffix such as Vertex's model@version)
// become ":", any other character outside the grammar becomes "-", and
// the label is cut to 64 bytes. A model id therefore keeps its label
// instead of being dropped for one character.
func labelOf(key, value string) string {
	var b strings.Builder
	b.WriteString(key)
	b.WriteByte(':')
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '.', r == ':', r == '-':
			b.WriteRune(r)
		case r == '/' || r == '@':
			b.WriteByte(':')
		default:
			b.WriteByte('-')
		}
	}
	out := b.String()
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}
