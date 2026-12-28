package mcpclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/conformance/adminmcp/mcpclient"
	"github.com/elitea-ng/elitea-platform/conformance/nativeclient/browser"
)

const (
	accessToken  = "elnat_" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	refreshToken = "elnrt_" + "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	codeValue    = "elnac_" + "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
)

// fake is an endpoint that follows the contract the client holds it to. A test
// breaks one rule by setting a field.
type fake struct {
	refuse      bool
	ask         bool
	leak        bool
	server      *httptest.Server
	badIssuer   bool
	noChallenge bool
	stateOf     func(string) string
	seen        []seenRequest
}

type seenRequest struct {
	method string
	header http.Header
	body   map[string]any
	form   url.Values
	bearer string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{stateOf: func(state string) string { return state }}
	mux := http.NewServeMux()
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	origin := f.server.URL
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp/console", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": origin + "/mcp/console", "authorization_servers": []string{origin},
			"scopes_supported": []string{"admin:platform:read"}, "bearer_methods_supported": []string{"header"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		issuer := origin
		if f.badIssuer {
			issuer = "https://elsewhere.example"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": origin + "/authorize", "token_endpoint": origin + "/token",
			"revocation_endpoint": origin + "/revoke", "code_challenge_methods_supported": []string{"S256"},
			"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("resource") != origin+"/mcp/console" || query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		back := url.Values{"code": {codeValue}, "state": {f.stateOf(query.Get("state"))}, "iss": {origin}}
		http.Redirect(w, r, query.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.seen = append(f.seen, seenRequest{method: r.URL.Path, form: r.PostForm})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": accessToken, "refresh_token": refreshToken, "token_type": "Bearer",
			"scope": "admin:platform:read admin:personal_data", "device_id": "dev-1", "expires_in": 3600,
		})
	})
	mux.HandleFunc("/mcp/console", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			if !f.noChallenge {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+origin+`/.well-known/oauth-protected-resource/mcp/console"`)
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if f.refuse {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"admin_mcp.session_ended","message":"The session has ended."}}`))
			return
		}
		var message map[string]any
		_ = json.NewDecoder(r.Body).Decode(&message)
		params, _ := message["params"].(map[string]any)
		f.seen = append(f.seen, seenRequest{method: message["method"].(string), header: r.Header.Clone(), body: params, bearer: r.Header.Get("Authorization")})
		w.Header().Set("Content-Type", "application/json")
		if _, has := message["id"]; !has {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := map[string]any{"capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}}}
		switch message["method"] {
		case "server/discover":
			result["supportedVersions"], result["resultType"] = []string{"2026-07-28", "2025-06-18"}, "complete"
		case "initialize":
			result["protocolVersion"] = params["protocolVersion"]
		case "tools/list":
			result = map[string]any{"cacheScope": "private", "tools": []any{map[string]any{"name": "whoami"}}}
		case "tools/call":
			if f.ask {
				result = map[string]any{"resultType": "input_required", "requestState": "state-1", "inputRequests": map[string]any{
					"pl_1": map[string]any{"method": "elicitation/create", "params": map[string]any{"mode": "url", "url": origin + "/page"}},
				}}
				break
			}
			shown := "x"
			if f.leak {
				shown = accessToken
			}
			result = map[string]any{"isError": false, "structuredContent": map[string]any{"view": shown}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": message["id"], "result": result})
	})
	return f
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestDiscoverFollowsTheChallengeToTheTwoDocuments(t *testing.T) {
	f := newFake(t)
	found, err := mcpclient.New(f.server.URL, "c").Discover(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if found.TokenEndpoint != f.server.URL+"/token" || found.Issuer != f.server.URL {
		t.Fatalf("discovery found %+v", found)
	}
}

func TestDiscoverFailsOnEachRuleItChecks(t *testing.T) {
	cases := map[string]func(*fake){
		"a 401 with no resource_metadata":  func(f *fake) { f.noChallenge = true },
		"an issuer that is not the server": func(f *fake) { f.badIssuer = true },
	}
	for name, break1 := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			break1(f)
			if _, err := mcpclient.New(f.server.URL, "c").Discover(ctx(t)); err == nil {
				t.Fatal("discovery passed a deployment that breaks the rule")
			}
		})
	}
}

func signedIn(t *testing.T, f *fake, version string) (*mcpclient.Agent, *mcpclient.Session) {
	t.Helper()
	agent := mcpclient.New(f.server.URL, "e2e.admin.agent")
	found, err := agent.Discover(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	done, err := agent.Authorize(ctx(t), found, mcpclient.SignIn{Browser: browser.New(), Persona: "p@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := agent.Exchange(ctx(t), found, done, version)
	if err != nil {
		t.Fatal(err)
	}
	return agent, session
}

func TestSignInSendsPKCEResourceAndTheVerifier(t *testing.T) {
	f := newFake(t)
	_, session := signedIn(t, f, mcpclient.Version20260728)
	form := f.seen[0].form
	for name, want := range map[string]string{
		"grant_type": "authorization_code", "client_id": "e2e.admin.agent", "resource": f.server.URL + "/mcp/console",
	} {
		if form.Get(name) != want {
			t.Errorf("token request %s = %q, want %q", name, form.Get(name), want)
		}
	}
	if len(form.Get("code_verifier")) < 43 || !strings.HasPrefix(form.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Errorf("token request has no verifier or no loopback redirect: %v", form)
	}
	if len(session.Scopes) != 2 || session.DeviceID != "dev-1" {
		t.Errorf("session %v", session)
	}
}

func TestSignInRefusesAnAnswerWithTheWrongState(t *testing.T) {
	f := newFake(t)
	f.stateOf = func(string) string { return "another" }
	agent := mcpclient.New(f.server.URL, "e2e.admin.agent")
	found, err := agent.Discover(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Authorize(ctx(t), found, mcpclient.SignIn{Browser: browser.New(), Persona: "p@example.test"}); err == nil {
		t.Fatal("a callback with another state was accepted")
	}
}

func TestEachVersionSpeaksItsOwnRules(t *testing.T) {
	for _, version := range []string{mcpclient.Version20260728, mcpclient.Version20250618} {
		t.Run(version, func(t *testing.T) {
			f := newFake(t)
			_, session := signedIn(t, f, version)
			f.seen = nil
			if err := session.Handshake(ctx(t)); err != nil {
				t.Fatal(err)
			}
			if _, err := session.CallTool(ctx(t), "whoami", nil); err != nil {
				t.Fatal(err)
			}
			call := f.seen[len(f.seen)-1]
			if call.header.Get("MCP-Protocol-Version") != version || call.bearer == "" {
				t.Fatalf("headers %v", call.header)
			}
			_, hasMeta := call.body["_meta"]
			if modern := version == mcpclient.Version20260728; modern != hasMeta ||
				modern != (call.header.Get("Mcp-Method") == "tools/call" && call.header.Get("Mcp-Name") == "whoami") {
				t.Fatalf("the request is not of %s: meta %v, headers %v", version, hasMeta, call.header)
			}
			opening := f.seen[0].method
			if (version == mcpclient.Version20260728) != (opening == "server/discover") ||
				(version == mcpclient.Version20250618) != (opening == "initialize") {
				t.Fatalf("the session opened with %s", opening)
			}
			if version == mcpclient.Version20250618 && f.seen[1].method != "notifications/initialized" {
				t.Fatalf("no initialized notification: %s", f.seen[1].method)
			}
		})
	}
}

func TestSecretsNamesThePageAndNeverTheValue(t *testing.T) {
	secrets := mcpclient.NewSecrets()
	secrets.Add("held-value-not-in-the-token-shape")
	if err := secrets.Scan("a page", []byte("nothing here")); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"a held value":          "<p>held-value-not-in-the-token-shape</p>",
		"an access token shape": `{"x":"` + accessToken + `"}`,
		"a refresh token shape": refreshToken,
		"a code shape":          codeValue,
	} {
		err := secrets.Scan("page "+name, []byte(body))
		if err == nil {
			t.Errorf("%s was not found", name)
			continue
		}
		for _, value := range []string{accessToken, refreshToken, codeValue, "held-value-not-in-the-token-shape"} {
			if strings.Contains(err.Error(), value) {
				t.Errorf("the failure for %s prints a value", name)
			}
		}
	}
}

func TestAnAnswerThatShowsATokenFails(t *testing.T) {
	f := newFake(t)
	f.leak = true
	_, session := signedIn(t, f, mcpclient.Version20260728)
	_, err := session.CallTool(ctx(t), "whoami", nil)
	if err == nil {
		t.Fatal("an answer that shows the access token was accepted")
	}
	if strings.Contains(err.Error(), accessToken) {
		t.Fatal("the failure prints the token")
	}
}

func TestARefusalOfTheAPIIsAReplyWithItsCode(t *testing.T) {
	f := newFake(t)
	_, session := signedIn(t, f, mcpclient.Version20260728)
	f.refuse = true
	reply, err := session.Post(ctx(t), "tools/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Status != http.StatusUnauthorized || reply.Fault() != "admin_mcp.session_ended" {
		t.Fatalf("reply %d %q", reply.Status, reply.Fault())
	}
}

func TestAnInputRequiredAnswerIsReadAndItsRetryCarriesTheState(t *testing.T) {
	f := newFake(t)
	f.ask = true
	_, session := signedIn(t, f, mcpclient.Version20260728)
	session.Capabilities = map[string]any{"elicitation": map[string]any{"url": map[string]any{}}}
	result, err := session.CallTool(ctx(t), "apply_plan", map[string]any{"plan_id": "pl_1"})
	if err != nil {
		t.Fatal(err)
	}
	question, has := result.Input.Requests["pl_1"]
	if result.Input.State != "state-1" || !has || question.Mode() != "url" || question.URL() != f.server.URL+"/page" {
		t.Fatalf("the question was read as %+v", result.Input)
	}
	if _, err := session.CallToolAfter(ctx(t), "apply_plan", map[string]any{"plan_id": "pl_1"}, mcpclient.Retry{
		State: result.Input.State, Answers: map[string]map[string]any{"pl_1": {"action": "accept"}},
	}); err != nil {
		t.Fatal(err)
	}
	last := f.seen[len(f.seen)-1]
	if last.body["requestState"] != "state-1" || last.body["inputResponses"] == nil {
		t.Fatalf("the retry carried %v", last.body)
	}
	meta, _ := last.body["_meta"].(map[string]any)
	declared, _ := meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
	if declared["elicitation"] == nil {
		t.Fatalf("the request declared %v, want the elicitation capability", declared)
	}
}
