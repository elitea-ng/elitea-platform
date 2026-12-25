package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const testOrigin = "https://elitea.example.test"

type fakeAuthenticator struct {
	user auth.User
	err  error
}

func (f fakeAuthenticator) Authenticate(context.Context, string) (auth.User, error) {
	return f.user, f.err
}

type recorder struct {
	events   []audit.Event
	refusals []accesssignal.Refusal
}

func (r *recorder) Record(_ context.Context, e audit.Event) { r.events = append(r.events, e) }
func (r *recorder) AccessRefused(refusal accesssignal.Refusal) {
	r.refusals = append(r.refusals, refusal)
}

func person(scopes ...string) auth.User {
	return auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", Email: "a@autotest.local", AuthType: "token", TokenID: "00000000-0000-0000-0000-000000000009",
		NativeClientID: "test.agent", CredentialKind: auth.CredentialKindMCP, CredentialScopes: scopes}
}

const objectOnly = `{"type":"object"}`

func testTool(name, scope string, run func(context.Context, auth.User, json.RawMessage) (any, error)) Tool {
	return Tool{
		Name: name, Description: "A test tool.", Scope: scope, Annotations: &Annotations{ReadOnly: true},
		InputSchema: json.RawMessage(objectOnly), OutputSchema: json.RawMessage(objectOnly), Run: run,
	}
}

func testConfig(t *testing.T, tools ...Tool) (Config, *recorder) {
	t.Helper()
	catalogue, err := NewTools(tools...)
	if err != nil {
		t.Fatal(err)
	}
	seen := &recorder{}
	return Config{
		PublicOrigin:  testOrigin,
		Enabled:       func(context.Context) bool { return true },
		Authenticator: fakeAuthenticator{user: person("admin:platform:read")},
		Admit:         func(context.Context, nativeauth.ResourcePerson) error { return nil },
		Clients:       nativeauth.NewRegistry(nil, nil),
		Tools:         catalogue, Audit: seen,
	}, seen
}

func post(cfg Config, sink accesssignal.Sink, body string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, nativeauth.AdminMCPPath, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer elnat_x")
	for name, value := range headers {
		if value == "" {
			request.Header.Del(name)
			continue
		}
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	New(cfg).ServeHTTP(response, request.WithContext(accesssignal.WithSink(request.Context(), sink)))
	return response
}

type answer struct {
	Result map[string]any `json:"result"`
	Error  *struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	} `json:"error"`
}

func decode(t *testing.T, response *httptest.ResponseRecorder) answer {
	t.Helper()
	var a answer
	if err := json.Unmarshal(response.Body.Bytes(), &a); err != nil {
		t.Fatalf("%q: %v", response.Body.String(), err)
	}
	return a
}

// modern builds a 2026-07-28 request and its headers.
func modern(method, params string) (string, map[string]string) {
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	if params != "" {
		meta += "," + params
	}
	return `{"jsonrpc":"2.0","id":"a","method":"` + method + `","params":{` + meta + `}}`,
		map[string]string{"MCP-Protocol-Version": Version20260728, "Mcp-Method": method}
}

func TestProtocolVersionRules(t *testing.T) {
	list, _ := modern("tools/list", "")
	call, _ := modern("tools/call", `"name":"read_thing","arguments":{}`)
	init := func(version string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + version + `"}}`
	}
	v := func(version string, more ...string) map[string]string {
		headers := map[string]string{"MCP-Protocol-Version": version}
		for i := 0; i+1 < len(more); i += 2 {
			headers[more[i]] = more[i+1]
		}
		return headers
	}
	plain := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	cases := []struct {
		name    string
		body    string
		headers map[string]string
		status  int
		code    int // 0: a result
	}{
		{"initialize 2025-11-25", init(Version20251125), nil, 200, 0},
		{"initialize 2025-06-18", init(Version20250618), nil, 200, 0},
		{"initialize an older version", init("2025-03-26"), nil, 400, -32022},
		{"initialize the first version", init("2024-11-05"), nil, 400, -32022},
		{"initialize an unknown version", init("2099-01-01"), nil, 400, -32022},
		{"initialize no version", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, nil, 400, -32602},
		{"initialize against its header", init(Version20251125), v(Version20250618), 400, -32020},
		{"initialize 2026-07-28", init(Version20260728), v(Version20260728, "Mcp-Method", "initialize"), 404, -32601},
		{"a list, 2025-11-25", plain, v(Version20251125), 200, 0},
		{"a list, 2025-06-18", plain, v(Version20250618), 200, 0},
		{"a ping, 2025-11-25", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, v(Version20251125), 200, 0},
		{"no version header", plain, nil, 400, -32020},
		{"an older version header", plain, v("2025-03-26"), 400, -32022},
		{"a body of another version", list, v(Version20251125), 400, -32020},
		{"an unknown method, 2025-11-25", `{"jsonrpc":"2.0","id":1,"method":"completion/complete"}`, v(Version20251125), 200, -32601},
		{"discover, 2025-11-25", `{"jsonrpc":"2.0","id":1,"method":"server/discover"}`, v(Version20251125), 200, -32601},

		{"a list, 2026-07-28", list, v(Version20260728, "Mcp-Method", "tools/list"), 200, 0},
		{"no Mcp-Method", list, v(Version20260728), 400, -32020},
		{"another Mcp-Method", list, v(Version20260728, "Mcp-Method", "tools/call"), 400, -32020},
		{"Mcp-Method in another case", list, v(Version20260728, "Mcp-Method", "Tools/List"), 400, -32020},
		{"no _meta", plain, v(Version20260728, "Mcp-Method", "tools/list"), 400, -32020},
		{"_meta of another version", strings.Replace(list, Version20260728, Version20251125, 1),
			v(Version20260728, "Mcp-Method", "tools/list"), 400, -32020},
		{"no capabilities", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`,
			v(Version20260728, "Mcp-Method", "tools/list"), 400, -32602},
		{"a call", call, v(Version20260728, "Mcp-Method", "tools/call", "Mcp-Name", "read_thing"), 200, 0},
		{"a call with an encoded name", call, v(Version20260728, "Mcp-Method", "tools/call", "Mcp-Name", "=?base64?cmVhZF90aGluZw==?="), 200, 0},
		{"a call with a broken encoding", call, v(Version20260728, "Mcp-Method", "tools/call", "Mcp-Name", "=?base64?***?="), 400, -32020},
		{"a call without Mcp-Name", call, v(Version20260728, "Mcp-Method", "tools/call"), 400, -32020},
		{"a call with another Mcp-Name", call, v(Version20260728, "Mcp-Method", "tools/call", "Mcp-Name", "read_other"), 400, -32020},
		{"a ping, 2026-07-28", strings.Replace(list, "tools/list", "ping", 1), v(Version20260728, "Mcp-Method", "ping"), 404, -32601},
		{"a notification without Mcp-Method", `{"jsonrpc":"2.0","method":"notifications/cancelled"}`, v(Version20260728), 400, -32020},

		{"a batch", "[" + plain + "]", v(Version20251125), 400, -32600},
		{"not JSON", "{", v(Version20251125), 400, -32700},
		{"not JSON-RPC 2.0", `{"id":1,"method":"tools/list"}`, v(Version20251125), 400, -32600},
		{"params that are no object", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":[1]}`, v(Version20251125), 400, -32602},
		{"a body over the limit", `{"x":"` + strings.Repeat("a", mcpwire.MaxRequestBytes) + `"}`, v(Version20251125), 413, -32600},
	}
	run := func(context.Context, auth.User, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, seen := testConfig(t, testTool("read_thing", "admin:platform:read", run))
			response := post(cfg, seen, tc.body, tc.headers)
			got := decode(t, response)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if response.Header().Get("Mcp-Session-Id") != "" {
				t.Fatal("a session id was issued")
			}
			if tc.code == 0 {
				if got.Error != nil || got.Result == nil {
					t.Fatalf("answer = %s, want a result", response.Body.String())
				}
				return
			}
			if got.Error == nil || got.Error.Code != tc.code || got.Error.Data["code"] == "" {
				t.Fatalf("answer = %s, want the error %d", response.Body.String(), tc.code)
			}
			if tc.code == -32022 {
				if named, _ := json.Marshal(got.Error.Data["supported"]); string(named) != `["2026-07-28","2025-11-25","2025-06-18"]` {
					t.Fatalf("supported = %s", named)
				}
			}
		})
	}
}

func TestNotificationsAreAcceptedAndRunNothing(t *testing.T) {
	ran := false
	cfg, seen := testConfig(t, testTool("read_thing", "admin:platform:read",
		func(context.Context, auth.User, json.RawMessage) (any, error) { ran = true; return nil, nil }))
	for _, body := range []string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"read_thing"}}`,
	} {
		if response := post(cfg, seen, body, map[string]string{"MCP-Protocol-Version": Version20251125}); response.Code != http.StatusAccepted || response.Body.Len() != 0 {
			t.Errorf("%s = %d %q", body, response.Code, response.Body.String())
		}
	}
	if ran {
		t.Fatal("a notification ran a tool")
	}
}

func TestDiscoverAndTheToolListAreCutToTheScopes(t *testing.T) {
	run := func(context.Context, auth.User, json.RawMessage) (any, error) { return nil, nil }
	cfg, seen := testConfig(t, testTool("read_open", "admin:platform:read", run), testTool("read_closed", "admin:security:read", run))
	body, headers := modern("server/discover", "")
	discovered := decode(t, post(cfg, seen, body, headers)).Result
	meta, _ := discovered["_meta"].(map[string]any)
	info, _ := meta["io.modelcontextprotocol/serverInfo"].(map[string]any)
	if discovered["resultType"] != "complete" || info["version"] != cfg.Tools.Version() || len(discovered["supportedVersions"].([]any)) != 3 {
		t.Fatalf("discover = %v", discovered)
	}
	body, headers = modern("tools/list", "")
	listed := decode(t, post(cfg, seen, body, headers)).Result
	tools, _ := listed["tools"].([]any)
	if len(tools) != 1 || listed["cacheScope"] != "private" || listed["ttlMs"] != float64(60000) {
		t.Fatalf("tools/list = %v", listed)
	}
	tool := tools[0].(map[string]any)
	hints, _ := tool["annotations"].(map[string]any)
	if tool["name"] != "read_open" || tool["outputSchema"] == nil || len(hints) != 4 || hints["openWorldHint"] != false {
		t.Fatalf("tool = %v", tool)
	}

	empty, seen := testConfig(t)
	if tools := decode(t, post(empty, seen, body, headers)).Result["tools"]; tools == nil || len(tools.([]any)) != 0 {
		t.Fatalf("the empty catalogue lists %v, want []", tools)
	}
}

func TestAMissingScopeIsAnInsufficientScopeChallenge(t *testing.T) {
	ran := false
	cfg, seen := testConfig(t, testTool("read_closed", "admin:security:read",
		func(context.Context, auth.User, json.RawMessage) (any, error) { ran = true; return nil, nil }))
	body, headers := modern("tools/call", `"name":"read_closed"`)
	headers["Mcp-Name"] = "read_closed"
	response := post(cfg, seen, body, headers)
	challenge := response.Header().Get("WWW-Authenticate")
	if response.Code != http.StatusForbidden || !strings.Contains(challenge, `error="insufficient_scope", scope="admin:security:read"`) ||
		!strings.Contains(challenge, `resource_metadata="`+testOrigin+ProtectedResourceMetadataPath+`"`) ||
		decode(t, response).Error.Data["code"] != "admin.scope_missing" {
		t.Fatalf("%d %q %s", response.Code, challenge, response.Body.String())
	}
	if ran {
		t.Fatal("the tool ran")
	}
	if len(seen.refusals) != 1 || seen.refusals[0].Kind != accesssignal.KindAgentAdminRefused || seen.refusals[0].Reason != ReasonScopeMissing ||
		len(seen.events) != 1 || seen.events[0].Tool != "read_closed" || seen.events[0].MCPClient != "test.agent" {
		t.Fatalf("signals = %+v, rows = %+v", seen.refusals, seen.events)
	}

	// An unknown name is no refusal of a tool, and is not repeated anywhere.
	seen.refusals, seen.events = nil, nil
	body, headers = modern("tools/call", `"name":"no_such_tool"`)
	headers["Mcp-Name"] = "no_such_tool"
	if response := post(cfg, seen, body, headers); decode(t, response).Error.Data["code"] != "admin_mcp.tool_unknown" || strings.Contains(response.Body.String(), "no_such_tool") {
		t.Fatalf("an unknown tool = %s", response.Body.String())
	}
}

func TestAToolNeverSeesTheTokenAndItsErrorStaysInside(t *testing.T) {
	cfg, seen := testConfig(t, testTool("read_thing", "admin:platform:read",
		func(ctx context.Context, user auth.User, _ json.RawMessage) (any, error) {
			if caller, ok := auth.UserFromContext(ctx); !ok || caller.UserID != user.UserID {
				t.Error("the context does not carry the person")
			}
			return nil, errors.New("dsn postgres://secret")
		}))
	response := post(cfg, seen, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_thing"}}`,
		map[string]string{"MCP-Protocol-Version": Version20251125})
	if got := decode(t, response); got.Result["isError"] != true || strings.Contains(response.Body.String(), "postgres") {
		t.Fatalf("a failed tool = %s", response.Body.String())
	}
}

// ADR-0064 decision 1: -32042 exists in 2025-11-25 only.
func TestAPersonStepHasTheFormOfItsVersion(t *testing.T) {
	step := PersonStep{ID: "approve", Message: "Approve the plan.", URL: testOrigin + "/admin/plan/1", State: "sealed"}
	needs := func(context.Context, auth.User, json.RawMessage) (any, error) { return nil, &StepRequired{Step: step} }
	cfg, seen := testConfig(t, testTool("read_thing", "admin:platform:read", needs))
	send := func(version, capabilities string) (*httptest.ResponseRecorder, answer) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_thing"}}`
		headers := map[string]string{"MCP-Protocol-Version": version}
		if version == Version20260728 {
			body, headers = modern("tools/call", `"name":"read_thing"`)
			body = strings.Replace(body, `Capabilities":{}`, `Capabilities":`+capabilities, 1)
			headers["Mcp-Name"] = "read_thing"
		}
		response := post(cfg, seen, body, headers)
		if !strings.Contains(response.Body.String(), step.URL) {
			t.Fatalf("%s does not name the page: %s", version, response.Body.String())
		}
		return response, decode(t, response)
	}
	if _, got := send(Version20260728, `{"elicitation":{"url":{}}}`); got.Error != nil || got.Result["resultType"] != "input_required" ||
		got.Result["requestState"] != "sealed" || got.Result["inputRequests"].(map[string]any)["approve"] == nil {
		t.Fatalf("2026-07-28 = %+v", got)
	}
	for _, capabilities := range []string{`{}`, `{"elicitation":{}}`, `{"elicitation":{"form":{}}}`} {
		if response, got := send(Version20260728, capabilities); got.Error != nil || got.Result["resultType"] != "complete" ||
			strings.Contains(response.Body.String(), "-32042") {
			t.Fatalf("2026-07-28 without URL elicitation = %+v", got)
		}
	}
	if _, got := send(Version20251125, ""); got.Error == nil || got.Error.Code != -32042 || got.Error.Data["elicitations"] == nil {
		t.Fatalf("2025-11-25 = %+v", got)
	}
	if _, got := send(Version20250618, ""); got.Error != nil || got.Result["content"] == nil {
		t.Fatalf("2025-06-18 = %+v", got)
	}
}

// Every dependency that is missing or does not answer closes the endpoint.
func TestAMissingOrFailingDependencyClosesTheEndpoint(t *testing.T) {
	down := errors.New("the store is down")
	for name, tc := range map[string]struct {
		change func(*Config)
		status int
	}{
		"no switch":          {func(c *Config) { c.Enabled = nil }, http.StatusNotFound},
		"no public origin":   {func(c *Config) { c.PublicOrigin = "" }, http.StatusNotFound},
		"no authenticator":   {func(c *Config) { c.Authenticator = nil }, http.StatusServiceUnavailable},
		"authenticator down": {func(c *Config) { c.Authenticator = fakeAuthenticator{err: down} }, http.StatusServiceUnavailable},
		"no admission":       {func(c *Config) { c.Admit = nil }, http.StatusServiceUnavailable},
		"admission down":     {func(c *Config) { c.Admit = func(context.Context, nativeauth.ResourcePerson) error { return down } }, http.StatusServiceUnavailable},
		"switched off meanwhile": {func(c *Config) {
			c.Admit = func(context.Context, nativeauth.ResourcePerson) error { return nativeauth.ErrResourceDisabled }
		}, http.StatusNotFound},
		"a principal of another credential": {func(c *Config) {
			user := person("admin:platform:read")
			user.CredentialKind = auth.CredentialKindToken
			c.Authenticator = fakeAuthenticator{user: user}
		}, http.StatusUnauthorized},
		"a principal without a person": {func(c *Config) {
			c.Authenticator = fakeAuthenticator{user: auth.User{CredentialKind: auth.CredentialKindMCP, NativeClientID: "x"}}
		}, http.StatusServiceUnavailable},
	} {
		cfg, seen := testConfig(t)
		tc.change(&cfg)
		response := post(cfg, seen, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"MCP-Protocol-Version": Version20251125})
		if response.Code != tc.status || strings.Contains(response.Body.String(), "store is down") {
			t.Errorf("%s = %d %s, want %d", name, response.Code, response.Body.String(), tc.status)
		}
	}
}

func TestTheCatalogueRefusesAnIncompleteTool(t *testing.T) {
	run := func(context.Context, auth.User, json.RawMessage) (any, error) { return nil, nil }
	good := testTool("read_thing", "admin:platform:read", run)
	for name, change := range map[string]func(*Tool){
		"no name":              func(tool *Tool) { tool.Name = "" },
		"no description":       func(tool *Tool) { tool.Description = "" },
		"no input schema":      func(tool *Tool) { tool.InputSchema = nil },
		"no output schema":     func(tool *Tool) { tool.OutputSchema = nil },
		"an array output":      func(tool *Tool) { tool.OutputSchema = json.RawMessage(`{"type":"array"}`) },
		"no annotations":       func(tool *Tool) { tool.Annotations = nil },
		"open world":           func(tool *Tool) { tool.Annotations = &Annotations{OpenWorld: true} },
		"read and destructive": func(tool *Tool) { tool.Annotations = &Annotations{ReadOnly: true, Destructive: true} },
		"no scope":             func(tool *Tool) { tool.Scope = "" },
		"an unknown scope":     func(tool *Tool) { tool.Scope = "admin:everything:read" },
		"no handler":           func(tool *Tool) { tool.Run = nil },
	} {
		tool := good
		change(&tool)
		if _, err := NewTools(tool); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := NewTools(good, good); err == nil {
		t.Error("a duplicate name was accepted")
	}
	one, err := NewTools(good)
	if err != nil {
		t.Fatal(err)
	}
	changed := good
	changed.Scope = "admin:security:read"
	if two, _ := NewTools(changed); two.Version() == one.Version() {
		t.Error("a changed scope keeps the catalogue version")
	}
}

func TestTheSignalReasonsAreClosed(t *testing.T) {
	if len(SignalReasons) != 8 || len(slices.Compact(slices.Sorted(slices.Values(SignalReasons)))) != 8 {
		t.Fatalf("reasons = %v", SignalReasons)
	}
}
