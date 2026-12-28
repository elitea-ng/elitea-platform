package nativeauth

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ADR-0064 Amendment 2, A2.6: `localhost` is a redirect host for an `mcp`
// client whose registry-file entry allows it, and for nobody else.
func TestLocalhostRedirectRegistration(t *testing.T) {
	const hosted = "https://agent.example.test/oauth/callback"
	for _, c := range []struct {
		name  string
		kind  string
		allow bool
		uri   string
		want  bool
	}{
		{"mcp with the flag", KindMCP, true, "http://localhost/callback", true},
		{"mcp with the flag, nested path", KindMCP, true, "http://localhost/oauth/cb-1_a.b~c", true},
		{"mcp with the flag keeps 127.0.0.1", KindMCP, true, "http://127.0.0.1/callback", true},
		{"mcp with the flag keeps [::1]", KindMCP, true, "http://[::1]/callback", true},
		{"mcp with the flag keeps https", KindMCP, true, hosted, true},
		{"mcp without the flag", KindMCP, false, "http://localhost/callback", false},
		{"app with the flag", KindApp, true, "http://localhost/callback", false},
		{"app without the flag", KindApp, false, "http://localhost/callback", false},
		{"unknown kind with the flag", "other", true, "http://localhost/callback", false},
		{"empty kind with the flag", "", true, "http://localhost/callback", false},
		{"app: https stays mcp-only", KindApp, true, hosted, false},
		{"mcp: private-use stays app-only", KindMCP, true, "com.example.app:/cb", false},
		{"a port is not registered", KindMCP, true, "http://localhost:8080/callback", false},
		{"an empty port is not registered", KindMCP, true, "http://localhost:/callback", false},
		{"a query", KindMCP, true, "http://localhost/callback?x=1", false},
		{"an empty query", KindMCP, true, "http://localhost/callback?", false},
		{"a fragment", KindMCP, true, "http://localhost/callback#f", false},
		{"userinfo", KindMCP, true, "http://user@localhost/callback", false},
		{"userinfo lookalike", KindMCP, true, "http://localhost@evil.example/callback", false},
		{"no path", KindMCP, true, "http://localhost", false},
		{"a percent-encoded path", KindMCP, true, "http://localhost/c%62", false},
		{"upper case", KindMCP, true, "http://LOCALHOST/callback", false},
		{"trailing dot", KindMCP, true, "http://localhost./callback", false},
		{"a subdomain", KindMCP, true, "http://foo.localhost/callback", false},
		{"a suffix lookalike", KindMCP, true, "http://localhost.example.com/callback", false},
		{"a prefix lookalike", KindMCP, true, "http://notlocalhost/callback", false},
		{"https localhost", KindMCP, true, "https://localhost/callback", false},
		{"127.0.0.2", KindMCP, true, "http://127.0.0.2/callback", false},
		{"decimal IPv4", KindMCP, true, "http://2130706433/callback", false},
		{"hex IPv4", KindMCP, true, "http://0x7f000001/callback", false},
		{"octal IPv4", KindMCP, true, "http://0177.0.0.1/callback", false},
		{"short IPv4", KindMCP, true, "http://127.1/callback", false},
		{"mapped IPv6", KindMCP, true, "http://[::ffff:127.0.0.1]/callback", false},
		{"expanded IPv6", KindMCP, true, "http://[0:0:0:0:0:0:0:1]/callback", false},
		{"0.0.0.0", KindMCP, true, "http://0.0.0.0/callback", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := ValidateRedirectURIWith(c.kind, c.uri, c.allow)
			if (err == nil) != c.want {
				t.Fatalf("ValidateRedirectURIWith(%q, %q, %v) = %v, want accepted %v", c.kind, c.uri, c.allow, err, c.want)
			}
		})
	}
	kind, err := ValidateRedirectURIWith(KindMCP, "http://localhost/callback", true)
	if err != nil || kind != RedirectLocalhost {
		t.Fatalf("kind = %v, %v", kind, err)
	}
	// The old entry points never admit it.
	if _, err := ValidateRedirectURIFor(KindMCP, "http://localhost/callback"); err == nil {
		t.Fatal("ValidateRedirectURIFor admitted localhost")
	}
	if _, err := ValidateRedirectURI("http://localhost/callback"); err == nil {
		t.Fatal("ValidateRedirectURI admitted localhost for an app")
	}
}

func TestLocalhostRefusalsCarryARegisteredCode(t *testing.T) {
	for _, c := range []struct {
		kind  string
		allow bool
		uri   string
	}{
		{KindMCP, false, "http://localhost/callback"},
		{KindApp, true, "http://localhost/callback"},
		{KindMCP, true, "http://evil.example/callback"},
		{KindMCP, true, "http://localhost.example.com/callback"},
	} {
		_, err := ValidateRedirectURIWith(c.kind, c.uri, c.allow)
		if err == nil || RedirectRefusalCode(err) != faults.NativeAuthRedirectHostRefused {
			t.Errorf("%s %q: %v has code %q, want %q", c.kind, c.uri, err, RedirectRefusalCode(err), faults.NativeAuthRedirectHostRefused)
		}
		if !errors.Is(err, ErrRedirectURI) || strings.Contains(RedirectReason(err), "localhost and other") {
			t.Errorf("%s %q: reason %q", c.kind, c.uri, RedirectReason(err))
		}
	}
	if _, err := ValidateRedirectURIWith(KindMCP, "http://localhost:80/cb", true); RedirectRefusalCode(err) != "" {
		t.Errorf("a port is a shape error, not a host refusal: %q", RedirectRefusalCode(err))
	}
}

func TestLocalhostRedirectMatching(t *testing.T) {
	for _, c := range []struct {
		name                  string
		registered, presented string
		allow, want           bool
	}{
		{"any port", "http://localhost/cb", "http://localhost:53123/cb", true, true},
		{"no port", "http://localhost/cb", "http://localhost/cb", true, true},
		{"highest port", "http://localhost/cb", "http://localhost:65535/cb", true, true},
		{"flag off", "http://localhost/cb", "http://localhost:53123/cb", false, false},
		{"flag off, no port", "http://localhost/cb", "http://localhost/cb", false, false},
		{"other path", "http://localhost/cb", "http://localhost:80/other", true, false},
		{"path prefix", "http://localhost/cb", "http://localhost:80/cb/x", true, false},
		{"path case", "http://localhost/cb", "http://localhost:80/CB", true, false},
		{"trailing slash", "http://localhost/cb", "http://localhost:80/cb/", true, false},
		{"query", "http://localhost/cb", "http://localhost:80/cb?x=1", true, false},
		{"empty query", "http://localhost/cb", "http://localhost:80/cb?", true, false},
		{"fragment", "http://localhost/cb", "http://localhost:80/cb#f", true, false},
		{"userinfo", "http://localhost/cb", "http://u@localhost:80/cb", true, false},
		{"https", "http://localhost/cb", "https://localhost:80/cb", true, false},
		{"port zero", "http://localhost/cb", "http://localhost:0/cb", true, false},
		{"port too large", "http://localhost/cb", "http://localhost:65536/cb", true, false},
		{"port with a sign", "http://localhost/cb", "http://localhost:+80/cb", true, false},
		{"port with a zero", "http://localhost/cb", "http://localhost:080/cb", true, false},
		{"empty port", "http://localhost/cb", "http://localhost:/cb", true, false},
		{"upper case host", "http://localhost/cb", "http://LOCALHOST:80/cb", true, false},
		{"trailing dot", "http://localhost/cb", "http://localhost.:80/cb", true, false},
		{"suffix lookalike", "http://localhost/cb", "http://localhost.example.com:80/cb", true, false},
		{"userinfo lookalike", "http://localhost/cb", "http://localhost@evil.example:80/cb", true, false},
		{"subdomain", "http://localhost/cb", "http://a.localhost:80/cb", true, false},
		{"127.0.0.1 for localhost", "http://localhost/cb", "http://127.0.0.1:80/cb", true, false},
		{"[::1] for localhost", "http://localhost/cb", "http://[::1]:80/cb", true, false},
		{"localhost for 127.0.0.1", "http://127.0.0.1/cb", "http://localhost:80/cb", true, false},
		{"localhost for [::1]", "http://[::1]/cb", "http://localhost:80/cb", true, false},
		{"127.0.0.2", "http://localhost/cb", "http://127.0.0.2:80/cb", true, false},
		{"decimal", "http://localhost/cb", "http://2130706433:80/cb", true, false},
		{"hex", "http://localhost/cb", "http://0x7f000001:80/cb", true, false},
		{"mapped IPv6", "http://localhost/cb", "http://[::ffff:127.0.0.1]:80/cb", true, false},
		{"a registered 127.0.0.1 still matches", "http://127.0.0.1/cb", "http://127.0.0.1:80/cb", true, true},
		{"a registered 127.0.0.1 without the flag", "http://127.0.0.1/cb", "http://127.0.0.1:80/cb", false, true},
		{"a registered 127.0.0.2", "http://127.0.0.2/cb", "http://127.0.0.2:80/cb", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := RedirectMatches(c.registered, c.presented, c.allow); got != c.want {
				t.Fatalf("RedirectMatches(%q, %q, %v) = %v, want %v", c.registered, c.presented, c.allow, got, c.want)
			}
		})
	}
	if got, ok := MatchingRedirect([]string{"http://127.0.0.1/cb", "http://localhost/cb"}, "http://localhost:9/cb", true); !ok || got != "http://localhost/cb" {
		t.Fatalf("MatchingRedirect = %q %v", got, ok)
	}
	if _, ok := MatchingRedirect([]string{"http://127.0.0.1/cb", "http://localhost/cb"}, "http://localhost:9/cb", false); ok {
		t.Fatal("MatchingRedirect matched localhost for a client that does not allow it")
	}
	if got := FormActionSource("http://localhost:53123/cb"); got != "http://localhost:*" {
		t.Fatalf("FormActionSource = %q", got)
	}
}

func TestMetadataDocumentAdmitsLocalhostOnlyWhenAllowed(t *testing.T) {
	document := MetadataDocument{RedirectURIs: []string{"http://localhost/cb"}}
	if !document.AdmitsRedirect("http://localhost:4000/cb", true) {
		t.Error("a listed localhost redirect on any port is refused for an allowing client")
	}
	if document.AdmitsRedirect("http://localhost:4000/cb", false) {
		t.Error("a listed localhost redirect is admitted for a client that does not allow it")
	}
	if document.AdmitsRedirect("http://127.0.0.1:4000/cb", true) {
		t.Error("a document that lists localhost admits 127.0.0.1")
	}
}

func TestLocalhostFlagInTheRegistryFile(t *testing.T) {
	clients, err := ParseClientsFile([]byte(`
- client_id: coding.agent.cli
  display_name: Coding agent
  kind: mcp
  allow_localhost_redirect: true
  redirect_uris: ["http://localhost/callback", "http://127.0.0.1/callback"]
- client_id: coding.agent.plain
  display_name: Plain
  kind: mcp
  redirect_uris: ["http://127.0.0.1/callback"]
`))
	if err != nil || len(clients) != 2 || !clients[0].AllowLocalhostRedirect || clients[1].AllowLocalhostRedirect {
		t.Fatalf("clients = %+v, err = %v", clients, err)
	}
	for name, content := range map[string]string{
		"localhost without the flag": `
- {client_id: coding.agent.cli, display_name: A, kind: mcp, redirect_uris: ["http://localhost/cb"]}`,
		"the flag on an app": `
- {client_id: coding.agent.cli, display_name: A, allow_localhost_redirect: true, redirect_uris: ["http://localhost/cb"]}`,
		"the flag on an app with other URIs": `
- {client_id: coding.agent.cli, display_name: A, kind: app, allow_localhost_redirect: true, redirect_uris: ["com.example.app:/cb"]}`,
		"the flag with a port": `
- {client_id: coding.agent.cli, display_name: A, kind: mcp, allow_localhost_redirect: true, redirect_uris: ["http://localhost:80/cb"]}`,
		"the flag with a lookalike": `
- {client_id: coding.agent.cli, display_name: A, kind: mcp, allow_localhost_redirect: true, redirect_uris: ["http://localhost.example.com/cb"]}`,
	} {
		if _, err := ParseClientsFile([]byte(content)); err == nil {
			t.Errorf("%s: the file was accepted", name)
		}
	}
}

func TestTheDatabaseLayerCannotCarryTheLocalhostFlag(t *testing.T) {
	client := Client{
		ClientID: "coding.agent.cli", DisplayName: "A", Kind: KindMCP, Enabled: true,
		RedirectURIs: []string{"http://localhost/callback"}, AllowLocalhostRedirect: true,
	}
	// The refusal comes before any database access.
	_, err := (&Store{}).UpsertClient(context.Background(), client, objectids.UserIDFromTestNumber(1))
	var invalid *ClientValidationError
	if !errors.As(err, &invalid) || invalid.Reasons["allow_localhost_redirect"] == "" {
		t.Fatalf("UpsertClient = %v, want a validation refusal", err)
	}
	// Without the flag the same URI is refused by the redirect rule.
	client.AllowLocalhostRedirect = false
	if err := ValidateClient(client); err == nil {
		t.Fatal("a client without the flag registered localhost")
	}
}

func TestClientValidRedirectURI(t *testing.T) {
	client := Client{RedirectURIs: []string{"com.example.app:/cb", "http://127.0.0.1/cb", "http://localhost/cb"}}
	for presented, want := range map[string]bool{
		"com.example.app:/cb":        true,
		"http://127.0.0.1:49152/cb":  true,
		"http://localhost:49152/cb":  false,
		"https://other.example/cb":   false,
		"http://127.0.0.1@other/cb":  false,
		"com.example.app:/cb/deeper": false,
	} {
		if got := client.ValidRedirectURI(presented); got != want {
			t.Errorf("ValidRedirectURI(%q) = %t, want %t", presented, got, want)
		}
	}
	client.AllowLocalhostRedirect = true
	if !client.ValidRedirectURI("http://localhost:49152/cb") {
		t.Error("a client that allows localhost is refused its localhost address")
	}
}
