package llmproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
)

// anthropic_named_vllm_test.go — issue #4114 conformance: a model whose NAME
// reads as Claude but whose credential is an OpenAI-compatible (vLLM-class)
// server, end to end through the /llm handler, the model resolver and REAL
// bifrost core, against a fake OpenAI-compatible backend.
//
// The fix makes the Worker call such a model over chat completions (the
// catalogue marks it openai_compatible by its provider). These tests pin the
// two halves of that path at the gateway:
//
//   - the chat-completions route reaches the backend's own
//     /v1/chat/completions, never an Anthropic surface, and answers a valid
//     OpenAI stream and a valid OpenAI JSON answer, whatever the name says;
//   - the Anthropic Messages route, which an older Worker still used for this
//     model, translates through the backend's /v1/responses into a stream of
//     well-formed Anthropic SSE events.

const anthropicNamedModel = "global.anthropic.claude-haiku-5-5"

// openAICompatibleBackend is a fake vLLM: /v1/chat/completions (stream and
// not) and /v1/responses (stream). Anything else is 404, as on a real server
// that serves no Anthropic dialect.
type openAICompatibleBackend struct {
	*httptest.Server
	mu      sync.Mutex
	paths   []string
	headers []http.Header
}

func newOpenAICompatibleBackend(t *testing.T) *openAICompatibleBackend {
	t.Helper()
	b := &openAICompatibleBackend{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		b.mu.Lock()
		b.paths = append(b.paths, r.URL.Path)
		b.headers = append(b.headers, r.Header.Clone())
		b.mu.Unlock()
		model, _ := body["model"].(string)
		switch {
		case r.URL.Path == "/v1/chat/completions" && body["stream"] == true:
			w.Header().Set("Content-Type", "text/event-stream")
			for _, chunk := range []string{
				`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{"role":"assistant","content":"Bon"},"finish_reason":null}]}`,
				`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{"content":"jour"},"finish_reason":null}]}`,
				`{"id":"c1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`,
			} {
				_, _ = fmt.Fprintf(w, "data: "+chunk+"\n\n", model)
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case r.URL.Path == "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"c2","object":"chat.completion","created":1,"model":%q,`+
				`"choices":[{"index":0,"message":{"role":"assistant","content":"Bonjour"},"finish_reason":"stop"}],`+
				`"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`, model)
		case r.URL.Path == "/v1/responses" && body["stream"] == true:
			writeResponsesStream(w, model)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
		}
	}))
	t.Cleanup(b.Close)
	return b
}

// writeResponsesStream answers one text block then one tool call, the shape
// vLLM's /v1/responses streams.
func writeResponsesStream(w http.ResponseWriter, model string) {
	w.Header().Set("Content-Type", "text/event-stream")
	seq := 0
	send := func(event map[string]any) {
		event["sequence_number"] = seq
		seq++
		data, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
	}
	resp := func(status string) map[string]any {
		return map[string]any{"id": "resp_1", "object": "response", "created_at": 1, "status": status, "model": model, "output": []any{}}
	}
	send(map[string]any{"type": "response.created", "response": resp("in_progress")})
	send(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{
		"type": "message", "id": "m", "role": "assistant", "status": "in_progress", "content": []any{}}})
	send(map[string]any{"type": "response.content_part.added", "item_id": "m", "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": ""}})
	send(map[string]any{"type": "response.output_text.delta", "item_id": "m", "output_index": 0, "content_index": 0, "delta": "Bonjour"})
	send(map[string]any{"type": "response.output_text.done", "item_id": "m", "output_index": 0, "content_index": 0, "text": "Bonjour"})
	send(map[string]any{"type": "response.content_part.done", "item_id": "m", "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": "Bonjour"}})
	send(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{
		"type": "message", "id": "m", "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "output_text", "text": "Bonjour"}}}})
	send(map[string]any{"type": "response.output_item.added", "output_index": 1, "item": map[string]any{
		"type": "function_call", "id": "fc", "call_id": "call_1", "name": "search", "arguments": "", "status": "in_progress"}})
	send(map[string]any{"type": "response.function_call_arguments.delta", "item_id": "fc", "output_index": 1, "delta": `{"q":`})
	send(map[string]any{"type": "response.function_call_arguments.delta", "item_id": "fc", "output_index": 1, "delta": `"x"}`})
	send(map[string]any{"type": "response.function_call_arguments.done", "item_id": "fc", "output_index": 1, "arguments": `{"q":"x"}`})
	send(map[string]any{"type": "response.output_item.done", "output_index": 1, "item": map[string]any{
		"type": "function_call", "id": "fc", "call_id": "call_1", "name": "search", "arguments": `{"q":"x"}`, "status": "completed"}})
	done := resp("completed")
	done["usage"] = map[string]any{"input_tokens": 9, "output_tokens": 2, "total_tokens": 11}
	send(map[string]any{"type": "response.completed", "response": done})
}

func (b *openAICompatibleBackend) seen() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.paths...)
}

// vllmAccount serves one vLLM key on the fake backend.
type vllmAccount struct{ url string }

func (a vllmAccount) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	return []schemas.ModelProvider{schemas.VLLM}, nil
}

func (a vllmAccount) GetKeysForProvider(_ context.Context, provider schemas.ModelProvider) ([]schemas.Key, error) {
	if provider != schemas.VLLM {
		return nil, nil
	}
	return []schemas.Key{{
		ID: "cred-proxy", Name: "demo-proxy",
		Value:         schemas.SecretVar{Val: "proxy-key", SecretType: schemas.SecretTypePlainText},
		Models:        schemas.WhiteList{"*"},
		VLLMKeyConfig: &schemas.VLLMKeyConfig{URL: schemas.SecretVar{Val: a.url, SecretType: schemas.SecretTypePlainText}},
	}}, nil
}

func (a vllmAccount) GetConfigForProvider(schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	cfg := &schemas.ProviderConfig{
		ConcurrencyAndBufferSize: schemas.ConcurrencyAndBufferSize{Concurrency: 1, BufferSize: 10},
	}
	cfg.NetworkConfig.AllowPrivateNetwork = true
	return cfg, nil
}

// anthropicNamedVLLMHandler is the /llm surface for a project whose model row
// names the Claude model and links a vllm credential, as on the demo.
func anthropicNamedVLLMHandler(t *testing.T) (http.Handler, *openAICompatibleBackend) {
	t.Helper()
	// The row's credential decides the provider (#451), not the name.
	if provider, ok := account.ProviderForCredentialType("vllm"); !ok || provider != schemas.VLLM {
		t.Fatalf("vllm credential maps to %q", provider)
	}
	backend := newOpenAICompatibleBackend(t)
	core, err := bifrost.Init(context.Background(), schemas.BifrostConfig{
		Account: vllmAccount{url: backend.URL}, InitialPoolSize: 1,
	})
	if err != nil {
		t.Fatalf("bifrost.Init: %v", err)
	}
	t.Cleanup(core.Shutdown)
	db := &fakeModelDB{
		rows: []fakeModelRow{{
			title: "Claude Haiku 5.5",
			data: []byte(`{"name":"` + anthropicNamedModel + `",` +
				`"ai_credentials":{"elitea_title":"demo-proxy","private":false}}`),
		}},
		credsBySchema: map[string][]fakeCredentialRow{
			mapProjectID: {{id: "cred-proxy", typ: "vllm", title: "demo-proxy", apiBase: backend.URL + "/v1"}},
		},
	}
	h := newTestHandler(NewBifrostRouter(core), nil, nil,
		WithModelResolver(NewModelResolver(ModelResolverConfig{DB: db})))
	return h.route(), backend
}

func TestAnthropicNamedModelOnVLLMStreamsOverChatCompletions(t *testing.T) {
	h, backend := anthropicNamedVLLMHandler(t)
	rec := postAs(t, h, "/llm/v1/chat/completions", mapProjectID,
		`{"model":"`+anthropicNamedModel+`","stream":true,"stream_options":{"include_usage":true},`+
			`"messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if paths := backend.seen(); len(paths) != 1 || paths[0] != "/v1/chat/completions" {
		t.Fatalf("backend received %v, want exactly one /v1/chat/completions", paths)
	}
	chunks, done := sseChatFrames(t, rec.Body.String())
	if !done {
		t.Error("the stream did not end with data: [DONE]")
	}
	var text, finish string
	for _, chunk := range chunks {
		if chunk["object"] != "chat.completion.chunk" {
			t.Fatalf("frame object = %v, want chat.completion.chunk", chunk["object"])
		}
		choices, _ := chunk["choices"].([]any)
		for _, c := range choices {
			choice, _ := c.(map[string]any)
			if reason, _ := choice["finish_reason"].(string); reason != "" {
				finish = reason
			}
			if delta, _ := choice["delta"].(map[string]any); delta != nil {
				content, _ := delta["content"].(string)
				text += content
			}
		}
	}
	if text != "Bonjour" || finish != "stop" {
		t.Fatalf("assembled %q finish %q, want %q stop", text, finish, "Bonjour")
	}
}

func TestAnthropicNamedModelOnVLLMAnswersOverChatCompletions(t *testing.T) {
	h, backend := anthropicNamedVLLMHandler(t)
	rec := postAs(t, h, "/llm/v1/chat/completions", mapProjectID,
		`{"model":"`+anthropicNamedModel+`","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if paths := backend.seen(); len(paths) != 1 || paths[0] != "/v1/chat/completions" {
		t.Fatalf("backend received %v, want exactly one /v1/chat/completions", paths)
	}
	var answer struct {
		Object  string `json:"object"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("answer is not JSON: %v; body=%s", err, rec.Body.String())
	}
	if answer.Object != "chat.completion" || len(answer.Choices) != 1 ||
		answer.Choices[0].Message.Content != "Bonjour" || answer.Choices[0].FinishReason != "stop" {
		t.Fatalf("answer = %+v", answer)
	}
}

// anthropicEvent is one parsed Anthropic SSE event.
type anthropicEvent struct {
	name string
	data map[string]any
}

func anthropicEvents(t *testing.T, body string) []anthropicEvent {
	t.Helper()
	var events []anthropicEvent
	var name string
	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			var data map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &data); err != nil {
				t.Fatalf("event %q data is not JSON: %q", name, line)
			}
			if name == "" {
				t.Fatalf("data line without an event name: %q", line)
			}
			events = append(events, anthropicEvent{name: name, data: data})
			name = ""
		}
	}
	return events
}

func TestAnthropicMessagesOverVLLMIsWellFormedAnthropicSSE(t *testing.T) {
	h, backend := anthropicNamedVLLMHandler(t)
	rec := postAs(t, h, "/llm/v1/messages", mapProjectID,
		`{"model":"`+anthropicNamedModel+`","max_tokens":256,"stream":true,`+
			`"tools":[{"name":"search","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}],`+
			`"messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if paths := backend.seen(); len(paths) != 1 || paths[0] != "/v1/responses" {
		t.Fatalf("backend received %v, want exactly one /v1/responses (never /v1/messages)", paths)
	}
	events := anthropicEvents(t, rec.Body.String())
	if len(events) == 0 {
		t.Fatalf("no events; body=%s", rec.Body.String())
	}
	// The rules a strict Anthropic client checks: the type matches the event
	// name; message_start first and message_stop last; blocks open, take
	// deltas of their own kind and close in index order; one message_delta
	// with a stop reason before the stop.
	open := -1
	next := 0
	var text, args, stop string
	for position, event := range events {
		if event.data["type"] != event.name {
			t.Fatalf("event %d: data.type %v under event %q", position, event.data["type"], event.name)
		}
		switch event.name {
		case "message_start":
			message, _ := event.data["message"].(map[string]any)
			if position != 0 || message["role"] != "assistant" || message["type"] != "message" {
				t.Fatalf("message_start at %d = %v", position, event.data)
			}
			if content, _ := message["content"].([]any); len(content) != 0 {
				t.Fatalf("message_start carries content: %v", content)
			}
		case "content_block_start":
			index := int(event.data["index"].(float64))
			if open != -1 || index != next {
				t.Fatalf("block %d opened while %d open, want index %d", index, open, next)
			}
			open = index
		case "content_block_delta":
			if int(event.data["index"].(float64)) != open {
				t.Fatalf("delta for block %v while %d open", event.data["index"], open)
			}
			delta, _ := event.data["delta"].(map[string]any)
			switch delta["type"] {
			case "text_delta":
				text += delta["text"].(string)
			case "input_json_delta":
				args += delta["partial_json"].(string)
			default:
				t.Fatalf("unexpected delta %v", delta)
			}
		case "content_block_stop":
			if int(event.data["index"].(float64)) != open {
				t.Fatalf("stop for block %v while %d open", event.data["index"], open)
			}
			open = -1
			next++
		case "message_delta":
			delta, _ := event.data["delta"].(map[string]any)
			stop, _ = delta["stop_reason"].(string)
		case "message_stop":
			if position != len(events)-1 {
				t.Fatalf("message_stop at %d of %d", position, len(events))
			}
		default:
			t.Fatalf("unexpected event %q", event.name)
		}
	}
	if open != -1 || next != 2 || text != "Bonjour" || args != `{"q":"x"}` || stop != "tool_use" {
		t.Fatalf("open=%d blocks=%d text=%q args=%q stop=%q", open, next, text, args, stop)
	}
}
