package llmproxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
)

const (
	clientSessionHeader = "X-Elitea-Client-Session"
	clientSessionLabel  = "pi-session-label-0193f0aa"
)

// recordedCall is one request the fake provider received.
type recordedCall struct {
	path   string
	header http.Header
	body   string
}

// recordingProvider keeps every request and answers 503, a status core
// retries. So one client call reaches it once per attempt and per fallback.
type recordingProvider struct {
	*httptest.Server
	mu    sync.Mutex
	calls []recordedCall
}

func newRecordingProvider(t *testing.T) *recordingProvider {
	t.Helper()
	p := &recordingProvider{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.calls = append(p.calls, recordedCall{path: r.URL.Path, header: r.Header.Clone(), body: string(raw)})
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"type":"overloaded_error","message":"try again"}}`)
	}))
	t.Cleanup(p.Close)
	return p
}

// take returns the requests since the last call.
func (p *recordingProvider) take() []recordedCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	calls := p.calls
	p.calls = nil
	return calls
}

// retryingAccount serves an OpenAI and an Anthropic key on one fake provider,
// with one retry.
type retryingAccount struct{ url string }

func (retryingAccount) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	return []schemas.ModelProvider{schemas.OpenAI, schemas.Anthropic}, nil
}

func (retryingAccount) GetKeysForProvider(_ context.Context, provider schemas.ModelProvider) ([]schemas.Key, error) {
	return []schemas.Key{{
		ID: "cred-" + string(provider), Name: string(provider), Weight: 1,
		Value:  schemas.SecretVar{Val: "provider-key", SecretType: schemas.SecretTypePlainText},
		Models: schemas.WhiteList{"*"},
	}}, nil
}

func (a retryingAccount) GetConfigForProvider(schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	return &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			BaseURL: a.url, AllowPrivateNetwork: true, MaxRetries: 1,
			RetryBackoffInitial: time.Millisecond, RetryBackoffMax: time.Millisecond,
		},
		ConcurrencyAndBufferSize: schemas.ConcurrencyAndBufferSize{Concurrency: 1, BufferSize: 10},
	}, nil
}

// assertNoClientSession fails when a provider request carries the header or
// its value, in a header or in the body.
func assertNoClientSession(t *testing.T, call recordedCall) {
	t.Helper()
	for name, values := range call.header {
		if strings.EqualFold(name, clientSessionHeader) || strings.Contains(strings.Join(values, " "), clientSessionLabel) {
			t.Errorf("%s: the provider received %s: %q", call.path, name, values)
		}
	}
	if strings.Contains(call.body, clientSessionLabel) {
		t.Errorf("%s: the provider body carries the label", call.path)
	}
}

// TestTheClientSessionNeverReachesTheProvider: the client's session label
// (#4298) is for the request log. Through the real handler and REAL bifrost
// core, no provider request carries it: not on any route, streamed or not, nor
// on the retry. Realtime has no case here: DialRealtime takes a model and URL
// parameters and no client header.
func TestTheClientSessionNeverReachesTheProvider(t *testing.T) {
	provider := newRecordingProvider(t)
	core, err := bifrost.Init(context.Background(), schemas.BifrostConfig{
		Account: retryingAccount{url: provider.URL}, InitialPoolSize: 1,
	})
	if err != nil {
		t.Fatalf("bifrost.Init: %v", err)
	}
	t.Cleanup(core.Shutdown)
	h := newTestHandler(NewBifrostRouter(core), nil, nil).route()

	imageForm, imageType := multipartBody(t,
		map[string]string{"model": "openai/gpt-image-1", "prompt": "a cat"}, map[string][]byte{"image": []byte("\x89PNG\r\n\x1a\nnot a real picture")})
	audioForm, audioType := multipartBody(t,
		map[string]string{"model": "openai/whisper-1"}, map[string][]byte{"file": []byte("RIFFnot real sound")})
	const messages = `"messages":[{"role":"user","content":"hi"}]`
	const chat, answers, anthropic = "/v1/chat/completions", "/v1/responses", "/v1/messages"
	for _, tc := range []struct {
		name, path, contentType, body, reaches string
	}{
		{"chat", chat, "", `{"model":"openai/gpt-4o",` + messages + `}`, chat},
		{"chat stream", chat, "", `{"model":"openai/gpt-4o","stream":true,` + messages + `}`, chat},
		{"completions", "/v1/completions", "", `{"model":"openai/gpt-3.5-turbo-instruct","prompt":"hi"}`, "/v1/completions"},
		{"responses", answers, "", `{"model":"openai/gpt-4o","input":"hi"}`, answers},
		{"responses stream", answers, "", `{"model":"openai/gpt-4o","stream":true,"input":"hi"}`, answers},
		{"messages", anthropic, "", `{"model":"anthropic/claude-haiku-5-5","max_tokens":9,` + messages + `}`, anthropic},
		{"messages stream", anthropic, "", `{"model":"anthropic/claude-haiku-5-5","max_tokens":9,"stream":true,` + messages + `}`, anthropic},
		{"count tokens", anthropic + "/count_tokens", "", `{"model":"anthropic/claude-haiku-5-5",` + messages + `}`, anthropic + "/count_tokens"},
		{"embeddings", "/v1/embeddings", "", `{"model":"openai/text-embedding-3-small","input":"hi"}`, "/v1/embeddings"},
		{"image generation", "/v1/images/generations", "", `{"model":"openai/gpt-image-1","prompt":"a cat"}`, "/v1/images/generations"},
		{"image edit", "/v1/images/edits", imageType, imageForm.String(), "/v1/images/edits"},
		{"speech", "/v1/audio/speech", "", `{"model":"openai/tts-1","input":"hi","voice":"alloy"}`, "/v1/audio/speech"},
		{"transcription", "/v1/audio/transcriptions", audioType, audioForm.String(), "/v1/audio/transcriptions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider.take()
			request := httptest.NewRequest(http.MethodPost, "/llm"+tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			if tc.contentType != "" {
				request.Header.Set("Content-Type", tc.contentType)
			}
			request.Header.Set(headerProjectID, mapProjectID)
			request.Header.Set(clientSessionHeader, clientSessionLabel)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, request)

			calls := provider.take()
			if len(calls) != 2 {
				t.Fatalf("the provider got %d requests, want the call and its retry; status %d, body %s", len(calls), rec.Code, rec.Body)
			}
			for _, call := range calls {
				if call.path != tc.reaches {
					t.Errorf("the provider was called on %s, want %s", call.path, tc.reaches)
				}
				assertNoClientSession(t, call)
			}
			if strings.Contains(rec.Body.String(), clientSessionLabel) {
				t.Errorf("the error text carries the label: %s", rec.Body)
			}
		})
	}

	t.Run("fallback", func(t *testing.T) {
		provider.take()
		request := httptest.NewRequest(http.MethodPost, "/llm"+chat, strings.NewReader(
			`{"model":"openai/gpt-4o","fallbacks":["anthropic/claude-haiku-5-5"],`+messages+`}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(headerProjectID, mapProjectID)
		request.Header.Set(clientSessionHeader, clientSessionLabel)
		h.ServeHTTP(httptest.NewRecorder(), request)
		var paths []string
		for _, call := range provider.take() {
			paths = append(paths, call.path)
			assertNoClientSession(t, call)
		}
		if want := []string{chat, chat, anthropic, anthropic}; !slices.Equal(paths, want) {
			t.Fatalf("the providers got %v, want each of the two called with its retry: %v", paths, want)
		}
	})
}

// TestAMalformedClientSessionDoesNotChangeTheAnswer: a good label, a malformed
// one and none give the same model answer.
func TestAMalformedClientSessionDoesNotChangeTheAnswer(t *testing.T) {
	h, _ := anthropicNamedVLLMHandler(t)
	for _, sent := range []string{"", clientSessionLabel, clientSessionLabel + " not one identifier"} {
		request := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
			strings.NewReader(`{"model":"`+anthropicNamedModel+`","messages":[{"role":"user","content":"hi"}]}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(headerProjectID, mapProjectID)
		if sent != "" {
			request.Header.Set(clientSessionHeader, sent)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Bonjour") || strings.Contains(rec.Body.String(), clientSessionLabel) {
			t.Fatalf("label %q: status %d, body %s", sent, rec.Code, rec.Body)
		}
	}
}
