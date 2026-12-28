package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/proxy/providertest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/spi"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/tokenstream"
)

type busFrame struct{ channel, eventType, payload string }

type frameBus struct {
	mu     sync.Mutex
	frames []busFrame
}

func (b *frameBus) Publish(_ context.Context, channel, eventType string, payload any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	frame, _ := payload.(map[string]any)
	text, _ := frame["text"].(string)
	b.frames = append(b.frames, busFrame{channel, eventType, text})
	return nil
}

func (b *frameBus) snapshot() []busFrame {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]busFrame(nil), b.frames...)
}

// Issue #3975: with a token relay, an invoke asks the provider for its
// answer as it is written, answers the browser with the acceptance at once
// (the stream does not hold the request), and relays the fragments to the
// invoking user's project channel, ending with one end frame. Without a
// relay, or for a caller with no user id, no stream is asked for.
func TestAnInvokeRelaysTheProvidersTokenStream(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]bool{}
	cfg := mtlsProvider(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.Header.Get("X-Elitea-User-Id")] = r.Header.Get(providertest.StreamTokensHeader) == "true"
		mu.Unlock()
		w.Header().Add(providertest.TokensHeader, "Refunds ")
		w.Header().Add(providertest.TokensHeader, "live in billing.")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"invocation_id":"invocation_a","status":"Started"}`))
	})
	bus := &frameBus{}
	hop := build(t, cfg).WithTokenRelay(tokenstream.New(bus, nil, tokenstream.WithFlushEvery(time.Millisecond)), "ask")

	invokeTool := func(tool, userID string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/v2/x", strings.NewReader(`{"parameters":{}}`))
		hop.Forward(recorder, request, spi.InvokePath("Kit", tool), "7", userID)
		return recorder
	}
	invoke := func(userID string) *httptest.ResponseRecorder { return invokeTool("ask", userID) }
	if got := invoke("00000000-0000-0000-0000-000000000011"); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "invocation_a") {
		t.Fatalf("the acceptance %d %q", got.Code, got.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	var frames []busFrame
	for time.Now().Before(deadline) {
		frames = bus.snapshot()
		if len(frames) > 0 && frames[len(frames)-1].eventType == tokenstream.EventEnd {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var text strings.Builder
	for _, f := range frames {
		if f.channel != "project:7:provider_tokens" {
			t.Fatalf("a frame on %q", f.channel)
		}
		text.WriteString(f.payload)
	}
	if len(frames) == 0 || frames[len(frames)-1].eventType != tokenstream.EventEnd || text.String() != "Refunds live in billing." {
		t.Fatalf("relayed %+v", frames)
	}

	invoke("service-token")
	// A tool that writes no answer holds no relay slot (code review).
	invokeTool("generate_wiki", "00000000-0000-0000-0000-000000000013")
	unrelayed := build(t, cfg)
	recorder := httptest.NewRecorder()
	unrelayed.Forward(recorder, httptest.NewRequest(http.MethodPost, "/api/v2/x", strings.NewReader(`{}`)), spi.InvokePath("Kit", "ask"), "7", "00000000-0000-0000-0000-000000000012")
	mu.Lock()
	defer mu.Unlock()
	if !asked["00000000-0000-0000-0000-000000000011"] || asked["service-token"] || asked["00000000-0000-0000-0000-000000000012"] || asked["00000000-0000-0000-0000-000000000013"] {
		t.Fatalf("stream_tokens asked for %v; want only the relayed, addressable caller", asked)
	}
}
