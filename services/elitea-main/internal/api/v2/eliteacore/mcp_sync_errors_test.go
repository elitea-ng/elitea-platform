package eliteacore

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// syncFailure runs Load Tools against url with client and returns the
// failure sentence.
func syncFailure(t *testing.T, client *http.Client, body string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	NewHandler(nil, WithHTTPClient(client)).MCPSyncTools(recorder, syncRequest(body))
	require.Equal(t, http.StatusOK, recorder.Code)
	var result map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.Equal(t, false, result["success"], recorder.Body.String())
	message, _ := result["error"].(string)
	return message
}

// Issue 3954: Load Tools on a server it cannot use names what to fix, where
// it used to answer "MCP tool discovery failed" for every cause.
func TestMCPSyncToolsNamesTheCauseOfAFailedDiscovery(t *testing.T) {
	statusServer := func(status int) *httptest.Server {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		t.Cleanup(server.Close)
		return server
	}

	t.Run("wrong path", func(t *testing.T) {
		server := statusServer(http.StatusNotFound)
		message := syncFailure(t, server.Client(), `{"url":"`+server.URL+`/wrong"}`)
		require.Contains(t, message, "HTTP 404")
		require.Contains(t, message, "/mcp")
	})
	t.Run("refused credentials", func(t *testing.T) {
		server := statusServer(http.StatusForbidden)
		require.Contains(t, syncFailure(t, server.Client(), `{"url":"`+server.URL+`/mcp"}`), "HTTP 403")
	})
	t.Run("server fault", func(t *testing.T) {
		server := statusServer(http.StatusBadGateway)
		require.Contains(t, syncFailure(t, server.Client(), `{"url":"`+server.URL+`/mcp"}`), "failed to answer (HTTP 502)")
	})
	t.Run("untrusted certificate", func(t *testing.T) {
		server := statusServer(http.StatusOK)
		// A client without the test server's authority: the handshake fails.
		client := &http.Client{Transport: &http.Transport{}}
		require.Contains(t, syncFailure(t, client, `{"url":"`+server.URL+`/mcp"}`), "TLS certificate")
	})
	t.Run("https to a plain-HTTP port", func(t *testing.T) {
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		t.Cleanup(plain.Close)
		url := "https://" + strings.TrimPrefix(plain.URL, "http://") + "/mcp"
		require.Equal(t, mcpNotTLSMessage, syncFailure(t, &http.Client{Transport: &http.Transport{}}, `{"url":"`+url+`"}`))
	})
	t.Run("refused connection", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		address := listener.Addr().String()
		require.NoError(t, listener.Close())
		message := syncFailure(t, &http.Client{Transport: &http.Transport{}}, `{"url":"https://`+address+`/mcp"}`)
		require.Contains(t, message, "refused the connection")
	})
	t.Run("no answer in time", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(release) })
		message := syncFailure(t, server.Client(), `{"url":"`+server.URL+`/mcp","timeout":1}`)
		require.Contains(t, message, "did not answer within 1 seconds")
	})
	t.Run("host name that does not resolve", func(t *testing.T) {
		client := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Resolver: &net.Resolver{
			PreferGo: true,
			Dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
			},
		}}).DialContext}}
		require.Equal(t, mcpUnreachableHostMessage, syncFailure(t, client, `{"url":"https://nonexistent.invalid/mcp"}`))
	})
}

// A DNS lookup that timed out is a timeout, not a name that does not resolve.
func TestMCPDiscoveryFailureMessageReadsADNSTimeoutAsATimeout(t *testing.T) {
	err := &url.Error{Op: "Post", URL: "https://slow.example/mcp", Err: &net.OpError{Op: "dial", Net: "tcp",
		Err: &net.DNSError{Err: "i/o timeout", Name: "slow.example", IsTimeout: true}}}
	require.Contains(t, mcpDiscoveryFailureMessage(err, 5*time.Second), "did not answer within 5 seconds")
}

// A cause this file cannot name keeps the old sentence and never relays the
// cause's own text.
func TestMCPDiscoveryFailureMessageFallsBackWithoutTheCause(t *testing.T) {
	require.Equal(t, mcpDiscoveryGenericFailure,
		mcpDiscoveryFailureMessage(errors.New("dial 10.1.2.3:443: secret detail"), time.Second))
}
