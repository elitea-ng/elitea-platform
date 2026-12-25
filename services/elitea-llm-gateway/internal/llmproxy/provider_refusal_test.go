package llmproxy

// The provider filter recogniser of ADR-0058 E1.13 (issue 2354): a provider
// filter stop in each dialect the gateway serves gives one
// content.provider_refusal, unary and streamed, with the provider, model,
// stage and reason and no text; the answer itself is unchanged.

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// filteredText is answer text a provider returned with its filter stop: it
// must never reach a signal.
const filteredText = "PARTIAL-ANSWER-DO-NOT-SIGNAL"

func providerRefusalHandler(t *testing.T, router *trackingRouter, c *signalCapture) *Handler {
	t.Helper()
	return newTestHandler(router, nil, nil,
		WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
		WithSignalPublisher(signalPublisher(t, c, 16)))
}

func routed(provider string) schemas.BifrostResponseExtraFields {
	return schemas.BifrostResponseExtraFields{RoutingInfo: schemas.RoutingInfo{Provider: schemas.ModelProvider(provider)}}
}

func filteredChat(provider, reason string) *schemas.BifrostChatResponse {
	return &schemas.BifrostChatResponse{
		ID: "chatcmpl-f", Object: "chat.completion", Model: "gpt-4o",
		Choices: []schemas.BifrostResponseChoice{{
			Index: 0, FinishReason: strPtr(reason),
			ChatNonStreamResponseChoice: &schemas.ChatNonStreamResponseChoice{Message: &schemas.ChatMessage{
				Role: schemas.ChatMessageRoleAssistant, Content: &schemas.ChatMessageContent{ContentStr: strPtr(filteredText)},
			}},
		}},
		ExtraFields: routed(provider),
	}
}

func filteredStream(provider, reason string) chan *schemas.BifrostStreamChunk {
	first := guardChatDelta(filteredText, false)
	last := guardChatDelta("", false)
	last.BifrostChatResponse.Choices[0].FinishReason = strPtr(reason)
	last.BifrostChatResponse.ExtraFields = routed(provider)
	return newChunkChan(first, last)
}

func providerSignals(t *testing.T, c *signalCapture) []signalpub.Signal {
	t.Helper()
	var out []signalpub.Signal
	for _, s := range c.signals(t) {
		if s.Type == signalProviderRefusal {
			out = append(out, s)
		}
	}
	return out
}

// TestProviderFilterStopGivesTheSignalPerDialect is the dialect table:
// OpenAI and Azure, Anthropic, Gemini and Vertex, Bedrock, each unary and
// streamed, as core v1.14.1 hands the answer to the gateway.
func TestProviderFilterStopGivesTheSignalPerDialect(t *testing.T) {
	cases := []struct {
		provider, reason, dialect string
	}{
		{"openai", "content_filter", guardrailoutcome.ProviderFilterOpenAI},
		{"azure", "content_filter", guardrailoutcome.ProviderFilterOpenAI},
		{"anthropic", "refusal", guardrailoutcome.ProviderFilterAnthropic},
		{"bedrock", "refusal", guardrailoutcome.ProviderFilterAnthropic}, // Claude on Bedrock
		{"gemini", "content_filter", guardrailoutcome.ProviderFilterGemini},
		{"vertex", "content_filter", guardrailoutcome.ProviderFilterGemini},
		{"gemini", "SAFETY", guardrailoutcome.ProviderFilterGemini}, // raw spelling, should core stop normalising
		{"bedrock", "guardrail_intervened", guardrailoutcome.ProviderFilterBedrock},
		{"bedrock", "content_filter", guardrailoutcome.ProviderFilterBedrock},
	}
	for _, tc := range cases {
		for _, streamed := range []bool{false, true} {
			name := tc.provider + "/" + tc.reason
			if streamed {
				name += "/streamed"
			}
			t.Run(name, func(t *testing.T) {
				c := &signalCapture{}
				router := &trackingRouter{}
				if streamed {
					router.streamChan = filteredStream(tc.provider, tc.reason)
				} else {
					router.chatResp = filteredChat(tc.provider, tc.reason)
				}
				h := providerRefusalHandler(t, router, c)
				req := chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", streamed)
				req.Header.Set(headerUserID, "00000000-0000-0000-0000-000000000007")
				req.Header.Set(headerExecutionID, "exec-1")
				resp, records := serveRecorded(t, h.Chat, req)
				if resp.Code != http.StatusOK || len(records) != 1 {
					t.Fatalf("status %d rows %d", resp.Code, len(records))
				}
				// The answer passes through unchanged.
				if !strings.Contains(resp.Body.String(), filteredText) {
					t.Fatalf("the filtered answer was changed: %s", resp.Body.String())
				}
				got := waitSignals(t, c, 1)
				if len(got) != 1 {
					t.Fatalf("signals = %+v", got)
				}
				s := got[0]
				if s.Type != signalProviderRefusal || s.Disposition != guardrailoutcome.DispositionBlocked || s.Confidence != signalpub.ConfidenceMedium {
					t.Fatalf("signal = %+v", s)
				}
				if string(s.EventID) != records[0].EventID.String() {
					t.Fatalf("event id %s, row %s", s.EventID, records[0].EventID)
				}
				want := signalpub.Detector{Component: guardrailoutcome.ProviderFilterComponent, Name: signalpub.Token(tc.dialect), Type: signalpub.Token(tc.dialect)}
				if s.Detector == nil || *s.Detector != want {
					t.Fatalf("detector = %+v, want %+v", s.Detector, want)
				}
				wantLabels := "reason:" + strings.ToLower(tc.reason) + ",provider:" + tc.provider + ",model:gpt-4o"
				if labelSet(s) != wantLabels {
					t.Fatalf("labels = %s, want %s", labelSet(s), wantLabels)
				}
				if s.Stage != signalpub.StageOutput || s.ProjectID != objectids.ProjectIDFromTestNumber(42) || s.UserID != objectids.UserIDFromTestNumber(7) || s.ExecutionID != "exec-1" {
					t.Fatalf("signal context = %+v", s)
				}
				c.mu.Lock()
				raw := string(c.msgs[0].Data)
				c.mu.Unlock()
				if strings.Contains(raw, filteredText) {
					t.Fatalf("the signal carries answer text: %s", raw)
				}
			})
		}
	}
}

// TestProviderPromptFilterErrorGivesAnInputSignal: Azure's prompt-level
// content filter (an error with code content_filter) is a provider refusal
// at the input stage; the error reaches the caller as before.
func TestProviderPromptFilterErrorGivesAnInputSignal(t *testing.T) {
	c := &signalCapture{}
	router := &trackingRouter{}
	e := bErr(400, "invalid_request_error", "content_filter", "The prompt was filtered: "+filteredText)
	e.ExtraFields.RoutingInfo.Provider = "azure"
	e.ExtraFields.RoutingInfo.Model = "gpt-4o"
	router.chatErr = e
	h := providerRefusalHandler(t, router, c)
	resp, _ := serveRecorded(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false))
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want the provider's 400 passed on", resp.Code)
	}
	s := waitSignals(t, c, 1)[0]
	if s.Stage != signalpub.StageInput || s.Detector == nil || s.Detector.Name != guardrailoutcome.ProviderFilterOpenAI ||
		labelSet(s) != "reason:content_filter,provider:azure,model:gpt-4o" {
		t.Fatalf("signal = %+v labels %s", s, labelSet(s))
	}
}

// TestResponsesFilterResultsAreRecognised: the responses and messages
// answers (core turns Anthropic's refusal into the incomplete reason
// content_filter, a Gemini prompt block into the error code invalid_prompt).
func TestResponsesFilterResultsAreRecognised(t *testing.T) {
	cases := []struct {
		name    string
		resp    *schemas.BifrostResponsesResponse
		dialect string
		reason  string
		stage   signalpub.Stage
	}{
		{"anthropic incomplete", &schemas.BifrostResponsesResponse{IncompleteDetails: &schemas.ResponsesResponseIncompleteDetails{Reason: "content_filter"}, ExtraFields: routed("anthropic")},
			guardrailoutcome.ProviderFilterAnthropic, "content_filter", signalpub.StageOutput},
		{"anthropic stop reason", &schemas.BifrostResponsesResponse{StopReason: strPtr("refusal"), ExtraFields: routed("anthropic")},
			guardrailoutcome.ProviderFilterAnthropic, "refusal", signalpub.StageOutput},
		{"gemini prompt block", &schemas.BifrostResponsesResponse{Error: &schemas.ResponsesResponseError{Code: "invalid_prompt", Message: filteredText}, ExtraFields: routed("gemini")},
			guardrailoutcome.ProviderFilterGemini, "invalid_prompt", signalpub.StageInput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr, ok := recogniseAnswer("openai", tc.resp)
			if !ok || pr.dialect != tc.dialect || pr.reason != tc.reason || pr.stage != tc.stage {
				t.Fatalf("recognised %+v ok=%v", pr, ok)
			}
		})
	}
	// An OpenAI invalid_prompt is not a filter result.
	if _, ok := recogniseAnswer("openai", &schemas.BifrostResponsesResponse{Error: &schemas.ResponsesResponseError{Code: "invalid_prompt"}, ExtraFields: routed("openai")}); ok {
		t.Fatal("an OpenAI invalid_prompt was recognised as a provider filter result")
	}
	// The unary messages handler publishes it.
	c := &signalCapture{}
	router := &trackingRouter{}
	router.respResp = cases[0].resp
	h := providerRefusalHandler(t, router, c)
	req := httptest.NewRequest(http.MethodPost, "/llm/v1/messages", strings.NewReader(`{"model":"anthropic/claude","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
	if resp, _ := serveRecorded(t, h.Messages, req); resp.Code != http.StatusOK {
		t.Fatalf("messages status %d: %s", resp.Code, resp.Body.String())
	}
	if s := waitSignals(t, c, 1)[0]; s.Type != signalProviderRefusal || s.Detector.Name != guardrailoutcome.ProviderFilterAnthropic {
		t.Fatalf("signal = %+v", s)
	}
}

// TestRetriedRefusalGivesOneSignalPerRequest: a provider refusal that the
// gateway sees twice in one request (a prompt refused by one provider and
// the fallback's answer stopped by another, or two choices) is one signal.
func TestRetriedRefusalGivesOneSignalPerRequest(t *testing.T) {
	c := &signalCapture{}
	h := providerRefusalHandler(t, &trackingRouter{}, c)
	first := bErr(400, "invalid_request_error", "content_filter", "filtered")
	serve := func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		h.noteErrorRefusal(ctx, "azure", "gpt-4o", first)
		h.noteAnswerRefusal(ctx, "openai", "gpt-4o", filteredChat("bedrock", "guardrail_intervened"))
		two := filteredChat("openai", "content_filter")
		two.Choices = append(two.Choices, two.Choices[0])
		h.noteAnswerRefusal(ctx, "openai", "gpt-4o", two)
		w.WriteHeader(http.StatusOK)
	}
	if _, records := serveRecorded(t, serve, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false)); len(records) != 1 {
		t.Fatalf("rows %d", len(records))
	}
	waitSignals(t, c, 1)
	time.Sleep(50 * time.Millisecond)
	if got := providerSignals(t, c); len(got) != 1 || got[0].Stage != signalpub.StageInput {
		t.Fatalf("signals = %+v, want the first one only", got)
	}
}

// TestNoFilterResultAndNoRequestLogGiveNoSignal: an ordinary stop gives
// nothing, and a request without a request log (no event id) publishes
// nothing.
func TestNoFilterResultAndNoRequestLogGiveNoSignal(t *testing.T) {
	c := &signalCapture{}
	router := &trackingRouter{}
	router.chatResp = filteredChat("openai", "stop")
	h := providerRefusalHandler(t, router, c)
	serveRecorded(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false))
	router.chatResp = filteredChat("openai", "content_filter")
	rec := httptest.NewRecorder()
	h.Chat(rec, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false)) // no request log
	time.Sleep(50 * time.Millisecond)
	if got := c.signals(t); len(got) != 0 {
		t.Fatalf("signals = %+v", got)
	}
}

// providerRefusalFields are the fields of a recognised refusal and why none
// can carry content: each comes from a closed table or a normalised token.
var providerRefusalFields = map[string]string{
	"provider": "the serving provider, normalised by gatewaycodes.NormalizeProvider to a short token",
	"dialect":  "closed set: guardrailoutcome.ProviderFilter* (a detector name)",
	"reason":   "a key of providerRefusalReasons or a fixed error code",
	"stage":    "closed set: signalpub.Stage",
}

// TestProviderRefusalHoldsNoFreeTextField fails when the recognised refusal
// gains a field (a message, a category explanation) until it is listed above
// with the reason it cannot carry content; the signal type itself is held by
// signalpub's reflection test (TestSignalHasNoFieldContentCanReach).
func TestProviderRefusalHoldsNoFreeTextField(t *testing.T) {
	rt := reflect.TypeFor[providerRefusal]()
	for i := range rt.NumField() {
		f := rt.Field(i)
		if _, ok := providerRefusalFields[f.Name]; !ok {
			t.Errorf("providerRefusal.%s (%v) is not listed: a field that can carry provider text must never reach a signal", f.Name, f.Type)
		}
	}
	if rt.NumField() != len(providerRefusalFields) {
		t.Errorf("providerRefusal has %d fields, %d listed", rt.NumField(), len(providerRefusalFields))
	}
	s, ok := providerRefusalSignal(providerRefusal{provider: "openai", dialect: "openai", reason: "content_filter", stage: signalpub.StageOutput},
		"openai", "gpt-4o", refusalSignalSource{eventID: [16]byte{1}, at: time.Now()})
	if !ok {
		t.Fatal("no signal")
	}
	for _, l := range s.Labels {
		if !strings.HasPrefix(string(l), "reason:") && !strings.HasPrefix(string(l), "provider:") && !strings.HasPrefix(string(l), "model:") {
			t.Errorf("label %q is outside the provider, model and reason labels", l)
		}
	}
}

// TestStreamedPromptFilterErrorGivesAnInputSignal: Azure's prompt filter on
// a streamed request, both where it can arrive: as the error that refuses to
// open the stream, and as an error chunk inside the stream.
func TestStreamedPromptFilterErrorGivesAnInputSignal(t *testing.T) {
	azureFilter := func() *schemas.BifrostError {
		e := bErr(400, "invalid_request_error", "content_filter", "The prompt was filtered: "+filteredText)
		e.ExtraFields.RoutingInfo.Provider = "azure"
		e.ExtraFields.RoutingInfo.Model = "gpt-4o"
		return e
	}
	for _, at := range []string{"open", "chunk"} {
		t.Run(at, func(t *testing.T) {
			c := &signalCapture{}
			router := &trackingRouter{}
			if at == "open" {
				router.streamErr = azureFilter()
			} else {
				router.streamChan = newChunkChan(&schemas.BifrostStreamChunk{BifrostError: azureFilter()})
			}
			h := providerRefusalHandler(t, router, c)
			serveRecorded(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", true))
			got := waitSignals(t, c, 1)
			if len(got) != 1 || got[0].Stage != signalpub.StageInput || labelSet(got[0]) != "reason:content_filter,provider:azure,model:gpt-4o" {
				t.Fatalf("signals = %+v", got)
			}
		})
	}
}

// TestARecognitionWithoutASignalDoesNotUseUpTheClaim: the request's one
// provider refusal signal is claimed only once a signal was built, so a
// recognition that builds none leaves it to the next one.
func TestARecognitionWithoutASignalDoesNotUseUpTheClaim(t *testing.T) {
	c := &signalCapture{}
	h := providerRefusalHandler(t, &trackingRouter{}, c)
	serve := func(w http.ResponseWriter, r *http.Request) {
		h.publishProviderRefusal(r.Context(), "openai", "gpt-4o", providerRefusal{dialect: "", reason: "content_filter", stage: signalpub.StageOutput})
		h.noteAnswerRefusal(r.Context(), "openai", "gpt-4o", filteredChat("openai", "content_filter"))
		w.WriteHeader(http.StatusOK)
	}
	serveRecorded(t, serve, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false))
	if got := waitSignals(t, c, 1); len(got) != 1 || got[0].Detector == nil || got[0].Detector.Name != guardrailoutcome.ProviderFilterOpenAI {
		t.Fatalf("signals = %+v", got)
	}
}

// TestModelLabelKeepsAnIDOutsideTheLabelGrammar: a model id with a version
// suffix, a space or a plus keeps its model label in the label grammar
// instead of losing it.
func TestModelLabelKeepsAnIDOutsideTheLabelGrammar(t *testing.T) {
	cases := map[string]string{
		"claude-3-5-sonnet@20240620":       "model:claude-3-5-sonnet:20240620",
		"vertex_ai/Gemini 2.5 Pro+preview": "model:vertex_ai:gemini-2.5-pro-preview",
		"anthropic.claude-v2:1":            "model:anthropic.claude-v2:1",
		strings.Repeat("m", 80):            "model:" + strings.Repeat("m", 58),
	}
	for in, want := range cases {
		got := labelOf("model", in)
		if got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if _, err := signalpub.ParseLabel(got); err != nil {
			t.Errorf("%q: %q is not a label: %v", in, got, err)
		}
	}
}
