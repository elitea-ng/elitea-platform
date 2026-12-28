package eliteacore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// fakeHeaderSecrets is one project's vault, by name.
type fakeHeaderSecrets struct {
	project objectids.ProjectID
	secrets map[string]string
	err     error
	asked   []objectids.ProjectID
}

func (f *fakeHeaderSecrets) ReadMCPHeaderSecret(_ context.Context, projectID objectids.ProjectID, name string) (string, bool, error) {
	f.asked = append(f.asked, projectID)
	if f.err != nil {
		return "", false, f.err
	}
	if projectID != f.project {
		return "", false, nil
	}
	value, found := f.secrets[name]
	return value, found, nil
}

// projectSyncRequest is a Load Tools request routed for project 7.
func projectSyncRequest(t *testing.T, body map[string]any) *http.Request {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/mcp_sync_tools/prompt_lib/"+objectids.ProjectIDFromTestNumber(7).String(), strings.NewReader(string(encoded)))
	route := chi.NewRouteContext()
	route.URLParams.Add("projectID", objectids.ProjectIDFromTestNumber(7).String())
	return request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, route))
}

// headerEchoServer is an MCP server that lists one tool when the request
// carries the expected Authorization header, and answers 401 otherwise.
func headerEchoServer(t *testing.T, want string, seen *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var rpc struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&rpc))
		if rpc.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": rpc.ID,
			"result": map[string]any{"tools": []any{map[string]any{"name": "echo_marker", "inputSchema": map[string]any{"type": "object"}}}}})
	}))
}

// Issue #4088: Load Tools resolves `{{secret.NAME}}` in the headers from the
// project's vault, with or without an auth scheme word before it, so a saved
// toolkit (whose typed header is now a sealed reference) and a user-named
// secret both load. Before, the placeholder went to the server as typed and
// the server answered 401.
func TestMCPSyncToolsResolvesHeaderSecretReferences(t *testing.T) {
	for name, header := range map[string]string{
		"whole value":      "{{secret.sealed_header}}",
		"after the scheme": "Bearer {{secret.user_token}}",
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			server := headerEchoServer(t, "Bearer test-resolved-token", &seen)
			defer server.Close()
			vault := &fakeHeaderSecrets{project: objectids.ProjectIDFromTestNumber(7), secrets: map[string]string{
				"sealed_header": "Bearer test-resolved-token",
				"user_token":    "test-resolved-token",
			}}
			recorder := httptest.NewRecorder()
			NewHandler(nil, WithHTTPClient(server.Client()), WithMCPHeaderSecrets(vault)).MCPSyncTools(recorder,
				projectSyncRequest(t, map[string]any{"url": server.URL + "/mcp", "headers": map[string]string{"Authorization": header}}))
			require.Equal(t, http.StatusOK, recorder.Code)
			var result map[string]any
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
			require.Equal(t, true, result["success"], recorder.Body.String())
			require.NotEmpty(t, seen)
			for _, sent := range seen {
				require.Equal(t, "Bearer test-resolved-token", sent)
			}
			require.NotContains(t, recorder.Body.String(), "test-resolved-token")
			for _, project := range vault.asked {
				require.Equal(t, objectids.ProjectIDFromTestNumber(7), project, "only the route's project vault is read")
			}
		})
	}
}

// A reference the project does not hold is named back to the caller; the
// placeholder is never sent to the server.
func TestMCPSyncToolsNamesAMissingHeaderSecret(t *testing.T) {
	var seen []string
	server := headerEchoServer(t, "never", &seen)
	defer server.Close()
	recorder := httptest.NewRecorder()
	NewHandler(nil, WithHTTPClient(server.Client()), WithMCPHeaderSecrets(&fakeHeaderSecrets{project: objectids.ProjectIDFromTestNumber(7)})).MCPSyncTools(recorder,
		projectSyncRequest(t, map[string]any{"url": server.URL + "/mcp", "headers": map[string]string{"Authorization": "Bearer {{secret.absent}}"}}))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Empty(t, seen, "nothing was sent to the server")
	var result map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.Equal(t, false, result["success"])
	require.Contains(t, result["error"], "Authorization")
	require.Contains(t, result["error"], "absent")
}

// A vault that cannot be read, or no vault reader at all, refuses the
// request rather than sending the placeholder.
func TestMCPSyncToolsRefusesHeaderSecretsItCannotRead(t *testing.T) {
	for name, option := range map[string]Option{
		"unreadable vault": WithMCPHeaderSecrets(&fakeHeaderSecrets{project: objectids.ProjectIDFromTestNumber(7), err: errors.New("vault key mismatch")}),
		"no vault reader":  WithMCPHeaderSecrets(nil),
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			server := headerEchoServer(t, "never", &seen)
			defer server.Close()
			recorder := httptest.NewRecorder()
			NewHandler(nil, WithHTTPClient(server.Client()), option).MCPSyncTools(recorder,
				projectSyncRequest(t, map[string]any{"url": server.URL + "/mcp", "headers": map[string]string{"X-Key": "{{secret.k}}"}}))
			require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
			require.Empty(t, seen)
		})
	}
}

// Headers without a reference are sent as typed and need no vault.
func TestMCPSyncToolsSendsPlainHeadersWithoutAVault(t *testing.T) {
	var seen []string
	server := headerEchoServer(t, "Bearer typed-token", &seen)
	defer server.Close()
	recorder := httptest.NewRecorder()
	NewHandler(nil, WithHTTPClient(server.Client())).MCPSyncTools(recorder,
		projectSyncRequest(t, map[string]any{"url": server.URL + "/mcp", "headers": map[string]string{"Authorization": "Bearer typed-token"}}))
	require.Equal(t, http.StatusOK, recorder.Code)
	var result map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.Equal(t, true, result["success"], recorder.Body.String())
}

// A sealed secret (the 32-hex name a save mints) is never sent to a URL the
// caller chose unless an MCP toolkit of the project already sends it there;
// without a database to say so, it is refused and nothing is sent.
func TestMCPSyncToolsRefusesASealedSecretForAnUnboundURL(t *testing.T) {
	var seen []string
	server := headerEchoServer(t, "never", &seen)
	defer server.Close()
	vault := &fakeHeaderSecrets{project: objectids.ProjectIDFromTestNumber(7), secrets: map[string]string{"0123456789abcdef0123456789abcdef": "test-sealed"}}
	recorder := httptest.NewRecorder()
	NewHandler(nil, WithHTTPClient(server.Client()), WithMCPHeaderSecrets(vault)).MCPSyncTools(recorder,
		projectSyncRequest(t, map[string]any{"url": server.URL + "/mcp",
			"headers": map[string]string{"Authorization": "{{secret.0123456789abcdef0123456789abcdef}}"}}))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Empty(t, seen, "nothing was sent to the server")
	require.Empty(t, vault.asked, "the vault was not read")
	require.Contains(t, recorder.Body.String(), "another server URL")
	require.NotContains(t, recorder.Body.String(), "test-sealed")
}

// A secret that holds a line break is never put in a header.
func TestMCPSyncToolsRefusesASecretWithALineBreak(t *testing.T) {
	var seen []string
	server := headerEchoServer(t, "never", &seen)
	defer server.Close()
	vault := &fakeHeaderSecrets{project: objectids.ProjectIDFromTestNumber(7), secrets: map[string]string{"crlf": "a\r\nX-Injected: 1"}}
	recorder := httptest.NewRecorder()
	NewHandler(nil, WithHTTPClient(server.Client()), WithMCPHeaderSecrets(vault)).MCPSyncTools(recorder,
		projectSyncRequest(t, map[string]any{"url": server.URL + "/mcp", "headers": map[string]string{"X-Key": "{{secret.crlf}}"}}))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Empty(t, seen)
	require.Contains(t, recorder.Body.String(), "line break")
	require.NotContains(t, recorder.Body.String(), "X-Injected")
}

// savedConnection is the toolkit type catalogue with one saved MCP toolkit.
type savedConnection struct{ address, value, stored string }

func (savedConnection) SettingsExporter() toolkitexport.Exporter { return nil }

func (s savedConnection) ResolveMCPConnection(_ context.Context, _ objectids.ProjectID, _ string, address string, headers map[string]string) (string, map[string]string, bool, error) {
	if address != s.address {
		return "", nil, false, nil
	}
	resolved := maps.Clone(headers)
	resolved["Authorization"] = s.value
	return cmp.Or(s.stored, address), resolved, true, nil
}

// The mark a toolkit form shows is replaced with the value saved for the same
// address. For any other address it is refused, and nothing is dialled.
func TestMCPSyncToolsResolvesTheMarkOfASavedValue(t *testing.T) {
	var seen []string
	server := headerEchoServer(t, "Bearer saved", &seen)
	defer server.Close()
	sync := func(option Option) string {
		recorder := httptest.NewRecorder()
		NewHandler(nil, WithHTTPClient(server.Client()), option).MCPSyncTools(recorder, projectSyncRequest(t, map[string]any{
			"url": server.URL, "toolkit_type": "mcp", "headers": map[string]string{"Authorization": toolkitexport.Withheld},
		}))
		return recorder.Body.String()
	}
	body := sync(WithToolkitSettingsExporter(savedConnection{address: server.URL, value: "Bearer saved"}))
	require.Contains(t, body, "echo_marker")
	require.Equal(t, "Bearer saved", seen[0])

	seen = nil
	for name, option := range map[string]Option{
		"another address": WithToolkitSettingsExporter(savedConnection{address: "https://other.example.test", value: "Bearer saved"}),
		"no catalogue":    WithToolkitSettingsExporter(nil),
	} {
		body := sync(option)
		require.Contains(t, body, "Type the header values and the address again", name)
		require.Empty(t, seen, name)
	}
}

// The answers of Load Tools name the address as the form shows it.
func TestMCPSyncToolsAnswersTheAddressItWasSent(t *testing.T) {
	const saved = "zq81saved"
	var seen []string
	for name, value := range map[string]string{"loaded": "Bearer saved", "refused": "Bearer other"} {
		server := headerEchoServer(t, "Bearer saved", &seen)
		shown := server.URL + "/?api_key=" + toolkitexport.Withheld
		recorder := httptest.NewRecorder()
		NewHandler(nil, WithHTTPClient(server.Client()), WithToolkitSettingsExporter(savedConnection{
			address: shown, stored: server.URL + "/?api_key=" + saved, value: value,
		})).MCPSyncTools(recorder, projectSyncRequest(t, map[string]any{
			"url": shown, "toolkit_type": "mcp", "headers": map[string]string{"Authorization": toolkitexport.Withheld},
		}))
		server.Close()
		require.Equal(t, http.StatusOK, recorder.Code, name)
		require.NotContains(t, recorder.Body.String(), saved, name)
	}
	require.NotEmpty(t, seen)
}
