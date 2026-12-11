package evaluation

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
)

func TestLLMPrefixRewriteKeepsTheRoutingAndForwardingHeaders(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("upstream path %q, want the /llm prefix stripped", r.URL.Path)
		}
		if r.Header.Get("X-Forwarded-For") == "" || r.Header.Get("X-Forwarded-Host") != "gateway.test" {
			t.Errorf("forwarding headers lost: %v", r.Header)
		}
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("Authorization lost: %v", r.Header)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: llmPrefixRewrite(target)})
	defer proxy.Close()

	req, err := http.NewRequest(http.MethodPost, proxy.URL+"/llm/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "gateway.test"
	req.Header.Set("Authorization", "Bearer k")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
