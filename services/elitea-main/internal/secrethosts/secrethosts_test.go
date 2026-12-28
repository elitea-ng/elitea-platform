package secrethosts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

type vectors struct {
	Entries []struct {
		In    string `json:"in"`
		Out   string `json:"out"`
		Error bool   `json:"error"`
	} `json:"entries"`
	Matches []struct {
		List    []string `json:"list"`
		URL     string   `json:"url"`
		Allowed bool     `json:"allowed"`
	} `json:"matches"`
}

func loadVectors(t *testing.T) vectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The same file is read by the web client's matcher test, so the form warning
// and the server agree.
func TestEntryVectors(t *testing.T) {
	for _, c := range loadVectors(t).Entries {
		got, err := NormalizeEntry(c.In)
		if c.Error {
			if err == nil {
				t.Errorf("%q: want an error, got %q", c.In, got)
			}
			continue
		}
		if err != nil || got != c.Out {
			t.Errorf("%q: got %q, %v; want %q", c.In, got, err, c.Out)
		}
	}
}

func TestMatchVectors(t *testing.T) {
	for _, c := range loadVectors(t).Matches {
		if got := Allows(c.List, c.URL); got != c.Allowed {
			t.Errorf("%v %q: got %v, want %v", c.List, c.URL, got, c.Allowed)
		}
	}
}

func TestNormalizeListBoundsAndDedupes(t *testing.T) {
	got, err := NormalizeList([]string{"A.example.com", "a.example.com.", "b.example.com"})
	if err != nil || !reflect.DeepEqual(got, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	many := make([]string, MaxEntries+1)
	for i := range many {
		many[i] = "h.example.com"
	}
	if _, err := NormalizeList(many); err == nil {
		t.Fatal("a list over the bound must be refused")
	}
	if empty, err := NormalizeList(nil); err != nil || len(empty) != 0 {
		t.Fatalf("an empty list is no binding: %v, %v", empty, err)
	}
}

func TestCheckNamesSecretAndHost(t *testing.T) {
	list := []string{"api.example.com"}
	if err := Check("TOKEN", list, []string{"https://api.example.com/x"}); err != nil {
		t.Fatalf("a listed host works: %v", err)
	}
	var refusal *Refusal
	err := Check("TOKEN", list, []string{"https://api.example.com/x", "https://other.example/"})
	if !errors.As(err, &refusal) || refusal.Kind != KindNotListed || refusal.Host != "other.example" || refusal.Secret != "TOKEN" {
		t.Fatalf("want a refusal naming TOKEN and other.example, got %v", err)
	}
	if err := Check("TOKEN", list, nil); !errors.As(err, &refusal) || refusal.Kind != KindNoDestination {
		t.Fatalf("no destination must refuse, got %v", err)
	}
}

func TestDestinationsInReadsAddressesNotText(t *testing.T) {
	doc := map[string]any{
		"url":         "https://a.example.com/mcp",
		"description": "see https://docs.example.com for help",
		"headers":     map[string]any{"Referer": "https://ignored.example/"},
		"nested":      map[string]any{"token_url": "auth.example.com/token", "note": "https://b.example.com"},
		"list":        []any{map[string]any{"base_url": "https://c.example.com"}},
		"unexpanded":  "https://{{secret.HOST}}/",
	}
	want := []string{"https://b.example.com", "https://c.example.com", "https://auth.example.com/token", "https://a.example.com/mcp"}
	got := DestinationsIn(doc)
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Errorf("missing %q in %v", w, got)
		}
	}
}

func TestContextCarriesDestinations(t *testing.T) {
	ctx := WithDestinations(context.Background(), "https://a.example.com")
	ctx = WithDestinations(ctx, "https://b.example.com")
	if got := DestinationsFrom(ctx); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if DestinationsFrom(context.Background()) != nil {
		t.Fatal("a bare context carries none")
	}
}

func TestCheckCoversAFixedWildcard(t *testing.T) {
	if err := Check("K", []string{"*.googleapis.com"}, []string{"*.googleapis.com"}); err != nil {
		t.Fatalf("a covering entry works: %v", err)
	}
	if err := Check("K", []string{"a.googleapis.com"}, []string{"*.googleapis.com"}); err == nil {
		t.Fatal("one host does not cover a wildcard")
	}
}

func TestDeclare(t *testing.T) {
	hosts, kind := Declare("jira_configuration", map[string]any{"base_url": "https://acme.atlassian.net"})
	if kind != DeclHosts || len(hosts) != 1 || hosts[0] != "https://acme.atlassian.net" {
		t.Fatalf("jira calls the configured address only: %v %v", hosts, kind)
	}
	if hosts, kind := Declare("github", map[string]any{}); kind != DeclHosts || len(hosts) != 1 || hosts[0] != "https://api.github.com" {
		t.Fatalf("github defaults to its API host: %v %v", hosts, kind)
	}
	if _, kind := Declare("openapi", map[string]any{"token_url": "https://t.example.com/x"}); kind != DeclNone {
		t.Fatalf("openapi with no base address names no destination: %v", kind)
	}
	if _, kind := Declare("jira", map[string]any{"base_url": "https://{{secret.H}}/"}); kind != DeclUnresolved {
		t.Fatalf("a field that holds a reference is unresolved: %v", kind)
	}
	if _, kind := Declare("memory", nil); kind != DeclNone {
		t.Fatalf("a type with no network destination: %v", kind)
	}
	if _, kind := Declare("no_such_type", nil); kind != DeclUnknown {
		t.Fatalf("an unknown type: %v", kind)
	}
	hosts, _ = Declare("sql", map[string]any{"host": "db.example.com", "port": float64(5432)})
	if len(hosts) != 1 || hosts[0] != "tcp://db.example.com:5432" {
		t.Fatalf("sql joins host and port: %v", hosts)
	}
}

// Every type the worker serves has a row: a new type without one fails here.
func TestEveryServedToolkitTypeIsClassified(t *testing.T) {
	raw, err := os.ReadFile("../runtimecomposition/current_rust_worker_toolkit_capability_snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Types []string `json:"supported_tool_types"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil || len(snapshot.Types) == 0 {
		t.Fatalf("snapshot: %v", err)
	}
	for _, typ := range snapshot.Types {
		if _, ok := lookupType(typ); !ok {
			t.Errorf("toolkit type %q has no destination declaration; add it to the table", typ)
		}
	}
}

func TestRefusalCodesAreRegistered(t *testing.T) {
	raw, err := os.ReadFile("../../../../libs/go/faults/registry/main.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []Kind{KindNotListed, KindNoDestination, KindListRequired, KindUnreadable} {
		code := string((&Refusal{Secret: "s", Host: "h", Kind: kind}).Code())
		if !strings.Contains(string(raw), `"code": "`+code+`"`) {
			t.Errorf("the code %s of %s is not in the registry", code, kind)
		}
	}
}

func TestDeclareNamesWhatTheClientReallyCalls(t *testing.T) {
	// An Azure DevOps organization adds the search host, nothing else.
	hosts, _ := Declare("ado_boards", map[string]any{"organization_url": "https://dev.azure.com/acme"})
	if !reflect.DeepEqual(hosts, []string{"https://dev.azure.com/acme", "https://almsearch.dev.azure.com"}) {
		t.Fatalf("ado: %v", hosts)
	}
	// The web toolkit sends a key to the host of its provider only.
	hosts, kind := Declare("web", map[string]any{"providers": map[string]any{"brave": map[string]any{"api_key": "x"}}})
	if kind != DeclHosts || !reflect.DeepEqual(hosts, []string{"https://api.search.brave.com"}) {
		t.Fatalf("web: %v %v", hosts, kind)
	}
	// The Azure client secret goes to the sign-in host only.
	if hosts, _ := Declare("azure", nil); !reflect.DeepEqual(hosts, []string{"https://login.microsoftonline.com"}) {
		t.Fatalf("azure: %v", hosts)
	}
	// Xray reads either address field.
	hosts, _ = Declare("xray_cloud", map[string]any{"url": "https://x.example.com"})
	if !reflect.DeepEqual(hosts, []string{"https://x.example.com"}) {
		t.Fatalf("xray: %v", hosts)
	}
	// An IPv6 database host is written with brackets, so its port is not part of the address.
	hosts, _ = Declare("sql", map[string]any{"host": "2001:db8::1", "port": float64(5432)})
	if !reflect.DeepEqual(hosts, []string{"tcp://[2001:db8::1]:5432"}) || !Allows([]string{"[2001:db8::1]:5432"}, hosts[0]) {
		t.Fatalf("sql ipv6: %v", hosts)
	}
	// "-" is the stored "no value": the provider default applies.
	hosts, _ = Declare("open_ai", map[string]any{"api_base": "-"})
	if !reflect.DeepEqual(hosts, []string{"https://api.openai.com"}) {
		t.Fatalf("api_base -: %v", hosts)
	}
	for _, typ := range []string{"ai_dial", "open_ai_azure", "ollama", "vllm"} {
		if got, kind := Declare(typ, map[string]any{"api_base": "https://llm.example.com/v1"}); kind != DeclHosts || len(got) != 1 {
			t.Fatalf("%s: %v %v", typ, got, kind)
		}
	}
}

// Every credential type the gateway probes has a row: a type that was added
// to the gateway without one would be refused for a bound secret, and this
// test says so before it ships.
func TestEveryGatewayProviderTypeIsDeclared(t *testing.T) {
	raw, err := os.ReadFile("../../../elitea-llm-gateway/internal/llmproxy/checkconnection_model.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	start := strings.Index(text, "var modelCompletionProbes = map[string]modelCompletionProbe{")
	if start < 0 {
		t.Fatal("the gateway's list of provider types moved")
	}
	block := text[start:]
	block = block[:strings.Index(block, "\n}\n")]
	types := regexp.MustCompile(`(?m)^\s*"([a-z_]+)":`).FindAllStringSubmatch(block, -1)
	if len(types) < 8 {
		t.Fatalf("read %d provider types from the gateway", len(types))
	}
	for _, m := range types {
		if _, kind := Declare(m[1], map[string]any{"api_base": "https://llm.example.com"}); kind != DeclHosts {
			t.Errorf("the gateway provider type %q has no declaration (%v)", m[1], kind)
		}
	}
}

// A settings document as the web app saves a web toolkit (its served schema has
// no key field: the provider keys are the platform's) names no host, so a
// secret with a list is refused there with the type named. The shape the
// runtime parses, with a providers map, names the host of each provider.
func TestWebToolkitDestinationsFollowTheRealShapes(t *testing.T) {
	saved := map[string]any{
		"default_search_provider": "tavily", "default_fetch_backend": "direct",
		"strict_options": true, "selected_tools": []any{"web_search", "web_fetch"},
	}
	hosts, kind := Declare("web", saved)
	if kind != DeclHosts || len(hosts) != 0 {
		t.Fatalf("a saved web toolkit names no host: %v %v", hosts, kind)
	}
	err := Check("key", []string{"api.tavily.com"}, hosts)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Kind != KindNoDestination {
		t.Fatalf("a bound secret has no destination here: %v", err)
	}
	withProviders := map[string]any{"providers": map[string]any{"tavily": map[string]any{"api_key": "x"}, "brave": map[string]any{"api_key": "y"}}}
	hosts, _ = Declare("web", withProviders)
	if !reflect.DeepEqual(hosts, []string{"https://api.search.brave.com", "https://api.tavily.com"}) {
		t.Fatalf("providers: %v", hosts)
	}
}

// Jira and Confluence send a project secret to the configured address. A
// governed OAuth token reaches api.atlassian.com/ex/... but it is the broker's
// token, not a project secret; when the configured address itself is the
// gateway form, the destination is that host.
func TestAtlassianSecretsGoToTheConfiguredAddress(t *testing.T) {
	for _, typ := range []string{"jira", "confluence"} {
		site, _ := Declare(typ, map[string]any{"base_url": "https://acme.atlassian.net"})
		if !reflect.DeepEqual(site, []string{"https://acme.atlassian.net"}) {
			t.Fatalf("%s site: %v", typ, site)
		}
		gateway, _ := Declare(typ, map[string]any{"base_url": "https://api.atlassian.com/ex/" + typ + "/11223344-a1b2-c3d4-e5f6-77889900aabb"})
		if len(gateway) != 1 || HostOf(gateway[0]) != "api.atlassian.com" {
			t.Fatalf("%s gateway: %v", typ, gateway)
		}
		if err := Check("token", []string{"acme.atlassian.net"}, gateway); err == nil {
			t.Fatalf("%s: a secret limited to the site must not go to the gateway", typ)
		}
	}
}
