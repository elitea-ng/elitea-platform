package secrethosts

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
)

// This file is the ONE place that says where the secrets of a toolkit type, a
// credential type or a provider type are sent. A destination is declared, not
// guessed: the URL-like scan of DestinationsIn is an extra check on top.
//
// A type is one of three kinds:
//   - fields: the settings that name the destination (an address, a host, or
//     a host and a port). Every one that is set must be on the list. A type
//     can add a default host for the case that no field is set, and hosts the
//     client reaches because of the address it was given.
//   - fixed: the vendor's own hosts. The list must cover each of them.
//   - none: the destination comes from tool arguments, code, a document the
//     platform cannot read safely, or no network at all. A bound secret is
//     refused there.
//
// A type that is not in the table is refused for a bound secret. A test fails
// when a type of the worker's capability snapshot has no row.

type declaration struct {
	// fields are the keys of the settings that name the destination.
	fields []string
	// def is the destination used when none of fields is set.
	def []string
	// fixed are vendor hosts, entries of the host-list grammar.
	fixed []string
	// requireAny: when set, one of these keys must hold a value, or the
	// destination is read from a document the platform does not read.
	requireAny []string
	// extra adds the hosts that the client reaches for an address.
	extra func(hosts []string) []string
	// tcp marks fields that name a host without a scheme, joined to `portKey`.
	tcp     bool
	portKey string
	none    bool
	// dynamic adds the hosts that the document's own choices imply (the
	// providers a toolkit is set up with).
	dynamic func(doc map[string]any) []string
}

// DeclKind says what Declare could tell.
type DeclKind int

const (
	// DeclHosts: the destinations are known (possibly none are set).
	DeclHosts DeclKind = iota
	// DeclNone: a bound secret cannot be used for this type.
	DeclNone
	// DeclUnknown: the type is not in the table.
	DeclUnknown
	// DeclUnresolved: a field that names the destination still holds a
	// secret reference, so the destination is not known yet.
	DeclUnresolved
)

func fieldsOf(fields ...string) declaration { return declaration{fields: fields} }

func fixedOf(hosts ...string) declaration { return declaration{fixed: hosts} }

var noneDecl = declaration{none: true}

func withDefault(d declaration, def string) declaration {
	d.def = []string{def}
	return d
}

func withExtra(d declaration, extra func([]string) []string) declaration {
	d.extra = extra
	return d
}

// hostSuffixExtra adds extra hosts when a listed host ends with suffix.
func hostSuffixExtra(suffix string, extra ...string) func([]string) []string {
	return func(hosts []string) []string {
		var out []string
		for _, h := range hosts {
			if strings.HasSuffix(strings.ToLower(HostOf(h)), suffix) {
				for _, e := range extra {
					out = append(out, "https://"+e)
				}
				break
			}
		}
		return out
	}
}

var table = map[string]declaration{
	// The Atlassian toolkits call the configured address only. The media host
	// of a download is followed without the credential, and the gateway host is
	// reached only when the configured address is that host.
	"jira":         fieldsOf("base_url"),
	"analyse_jira": fieldsOf("base_url"),
	"confluence":   fieldsOf("base_url"),

	"ado_boards": withExtra(fieldsOf("organization_url"), hostSuffixExtra("dev.azure.com", "almsearch.dev.azure.com")),
	"ado_plans":  withExtra(fieldsOf("organization_url"), hostSuffixExtra("dev.azure.com", "almsearch.dev.azure.com")),
	"ado_repos":  withExtra(fieldsOf("organization_url"), hostSuffixExtra("dev.azure.com", "almsearch.dev.azure.com")),
	"ado_wiki":   withExtra(fieldsOf("organization_url"), hostSuffixExtra("dev.azure.com", "almsearch.dev.azure.com")),

	"github":     withDefault(fieldsOf("base_url"), "https://api.github.com"),
	"bitbucket":  withExtra(fieldsOf("url"), hostSuffixExtra("bitbucket.org", "api.bitbucket.org")),
	"gitlab":     fieldsOf("url"),
	"gitlab_org": fieldsOf("url"),

	"aha":               fieldsOf("base_url"),
	"postman":           fieldsOf("base_url"),
	"qtest":             fieldsOf("base_url"),
	"salesforce":        fieldsOf("base_url"),
	"service_now":       fieldsOf("base_url"),
	"zephyr":            fieldsOf("base_url"),
	"zephyr_enterprise": fieldsOf("base_url"),
	"keycloak":          fieldsOf("base_url"),
	"xray_cloud":        withDefault(fieldsOf("base_url", "url"), "https://xray.cloud.getxray.app"),
	"zephyr_essential":  withDefault(fieldsOf("base_url"), "https://prod-api.zephyr4jiracloud.com"),
	"zephyr_scale":      withDefault(fieldsOf("base_url"), "https://api.zephyrscale.smartbear.com"),
	"zephyr_squad":      fixedOf("prod-api.zephyr4jiracloud.com"),
	"testrail":          fieldsOf("url"),
	"carrier":           fieldsOf("url"),
	"elastic":           fieldsOf("url"),
	"sonar":             fieldsOf("url"),
	"k8s":               fieldsOf("url"),
	"rally":             fieldsOf("server"),
	"report_portal":     fieldsOf("endpoint"),
	"testio":            fieldsOf("endpoint"),
	"azure_search":      fieldsOf("endpoint"),
	"mcp":               fieldsOf("url"),
	"mcp_config":        fieldsOf("url"),

	// The access token is a delegated one; Main alone calls the sign-in host.
	"outlook":          {fields: []string{"oauth_discovery_endpoint"}, fixed: []string{"graph.microsoft.com", "login.microsoftonline.com"}},
	"onedrive":         {fields: []string{"oauth_discovery_endpoint"}, fixed: []string{"graph.microsoft.com", "login.microsoftonline.com"}},
	"outlook_calendar": {fields: []string{"oauth_discovery_endpoint"}, fixed: []string{"graph.microsoft.com", "login.microsoftonline.com"}},
	"sharepoint":       {fields: []string{"site_url", "oauth_discovery_endpoint"}, fixed: []string{"graph.microsoft.com", "login.microsoftonline.com"}},
	"teams":            {fields: []string{"oauth_discovery_endpoint"}, fixed: []string{"graph.microsoft.com", "login.microsoftonline.com"}},
	// The OpenAPI document may name its own servers: with no base address in
	// the settings the destination is read from a document, so none is
	// declared.
	"openapi": {fields: []string{"base_url", "base_url_override", "token_url", "oauth_discovery_endpoint"}, requireAny: []string{"base_url", "base_url_override"}},
	"sql":     {fields: []string{"host"}, tcp: true, portKey: "port"},
	"yagmail": {fields: []string{"host"}, def: []string{"tcp://smtp.gmail.com"}, tcp: true},

	// The client secret goes to the sign-in host; the management host gets the
	// token it returns.
	"azure":         fixedOf("login.microsoftonline.com"),
	"gcp":           fixedOf("*.googleapis.com"),
	"bigquery":      fixedOf("bigquery.googleapis.com", "www.googleapis.com", "oauth2.googleapis.com"),
	"google_places": fixedOf("maps.googleapis.com", "places.googleapis.com"),
	"figma":         fixedOf("api.figma.com"),
	"slack":         fixedOf("slack.com"),
	"tavily":        fixedOf("api.tavily.com"),
	"host_intel":    fixedOf("api.shodan.io"),
	// A search key goes to the host of the provider it belongs to, and only the
	// providers the toolkit is set up with count.
	"web": {dynamic: webProviderHosts},

	"artifact":         noneDecl,
	"browser":          noneDecl,
	"delta_lake":       noneDecl,
	"docx":             noneDecl,
	"imagegen":         noneDecl,
	"inventory_search": noneDecl,
	"memory":           noneDecl,
	"pptx":             noneDecl,
	"wiki_query":       noneDecl,
	"wikis_query":      noneDecl,
	"xlsx":             noneDecl,

	// Provider (credential) types of the model gateway.
	"open_ai":        withDefault(fieldsOf("api_base"), "https://api.openai.com"),
	"azure_open_ai":  fieldsOf("api_base"),
	"ai_dial":        fieldsOf("api_base"),
	"ollama":         fieldsOf("api_base"),
	"vllm":           fieldsOf("api_base"),
	"amazon_bedrock": fixedOf("*.amazonaws.com"),
	"vertex_ai":      fixedOf("*.googleapis.com"),
	"anthropic":      withDefault(fieldsOf("api_base"), "https://api.anthropic.com"),
}

var aliases = map[string]string{
	"open_ai_azure": "azure_open_ai",
	"servicenow":    "service_now",
	"xray":          "xray_cloud",
	"ado":           "ado_boards",
	"kubernetes":    "k8s",
}

// KnownTypes lists the types of the table, for the registry test.
func KnownTypes() []string {
	out := make([]string, 0, len(table))
	for name := range table {
		out = append(out, name)
	}
	return out
}

func lookupType(typ string) (declaration, bool) {
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(typ)), "_configuration")
	if alias, ok := aliases[name]; ok {
		name = alias
	}
	if strings.HasPrefix(name, "mcp_") {
		name = "mcp"
	}
	d, ok := table[name]
	return d, ok
}

// Declare answers where the secrets of a settings document of type typ are
// sent. It reads the top level of doc only: a nested credential document is
// declared by its own type.
func Declare(typ string, doc map[string]any) ([]string, DeclKind) {
	d, ok := lookupType(typ)
	if !ok {
		return nil, DeclUnknown
	}
	if d.none {
		return nil, DeclNone
	}
	var out []string
	set := map[string]bool{}
	for _, key := range d.fields {
		text := scalarText(doc[key])
		if text == "" {
			continue
		}
		if strings.Contains(text, "{{secret.") {
			return nil, DeclUnresolved
		}
		set[key] = true
		switch {
		case d.tcp:
			host := text
			if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
				host = "[" + host + "]"
			}
			if port := scalarText(doc[d.portKey]); d.portKey != "" && port != "" {
				host += ":" + port
			}
			out = append(out, "tcp://"+host)
		case strings.Contains(text, "://"):
			out = append(out, text)
		default:
			out = append(out, "https://"+text)
		}
	}
	if len(d.requireAny) > 0 {
		found := false
		for _, key := range d.requireAny {
			found = found || set[key]
		}
		if !found {
			return nil, DeclNone
		}
	}
	if d.dynamic != nil {
		out = append(out, d.dynamic(doc)...)
	}
	if len(out) == 0 {
		out = append(out, d.def...)
	}
	if d.extra != nil {
		out = append(out, d.extra(out)...)
	}
	for _, host := range d.fixed {
		if strings.HasPrefix(host, "*.") {
			out = append(out, host)
		} else {
			out = append(out, "https://"+host)
		}
	}
	return out, DeclHosts
}

// Covered reports whether the list covers a declared pattern such as
// "*.example.com": a list entry that matches every name the pattern matches.
func Covered(list []string, pattern string) bool {
	want, err := egresslib.ParseHostEntry(pattern)
	if err != nil {
		return false
	}
	for _, item := range list {
		entry, err := egresslib.ParseHostEntry(item)
		if err == nil && entry.Covers(want) {
			return true
		}
	}
	return false
}

// Scope tells the resolver which type a document belongs to and the
// destinations its enclosing document declared.
type Scope struct {
	// Type is the toolkit, credential or provider type of the document.
	Type string
	// Inherited are the destinations the enclosing toolkit declared, for a
	// credential document nested in it.
	Inherited []string
	// Refuse is set when the enclosing document cannot name its destination.
	Refuse bool
	// Complete is set when Inherited already holds every declared destination,
	// so the resolver does not declare again from the (partial) document it
	// expands.
	Complete bool
}

type scopeKey struct{}

// WithScope returns a context that carries scope.
func WithScope(ctx context.Context, scope Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

// ScopeFrom returns what WithScope stored, and false when nothing was.
func ScopeFrom(ctx context.Context) (Scope, bool) {
	if ctx == nil {
		return Scope{}, false
	}
	scope, ok := ctx.Value(scopeKey{}).(Scope)
	return scope, ok
}

// Inherit returns a context for the documents nested in doc: it keeps the
// destinations doc declares for scope's type, so a credential document that
// holds the secret is checked against the address its toolkit holds.
func Inherit(ctx context.Context, doc map[string]any) context.Context {
	scope, ok := ScopeFrom(ctx)
	if !ok {
		return ctx
	}
	hosts, kind := Declare(scope.Type, doc)
	next := scope
	next.Inherited = append(append([]string{}, scope.Inherited...), hosts...)
	if kind == DeclNone || kind == DeclUnknown || kind == DeclUnresolved {
		next.Refuse = true
	}
	return context.WithValue(ctx, scopeKey{}, next)
}

func scalarText(value any) string {
	switch typed := value.(type) {
	case string:
		// "-" is the stored "no value" of a credential field.
		if text := strings.TrimSpace(typed); text != "-" {
			return text
		}
		return ""
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case json.Number:
		return typed.String()
	}
	return ""
}

// WithType returns a context that names the type of the document that is
// resolved next. What an enclosing document declared stays in the scope.
func WithType(ctx context.Context, typ string) context.Context {
	scope, _ := ScopeFrom(ctx)
	scope.Type, scope.Complete = typ, false
	return WithScope(ctx, scope)
}

// ForSettings returns a context for resolving secret fields of the settings of
// a document of type typ, where the document that is expanded holds only the
// secret fields: the destinations are declared from settings.
func ForSettings(ctx context.Context, typ string, settings map[string]any) context.Context {
	scope, _ := ScopeFrom(ctx)
	scope.Type, scope.Complete = typ, true
	hosts, kind := Declare(typ, settings)
	if kind != DeclHosts {
		scope.Refuse = true
	} else {
		scope.Inherited = append(append([]string{}, scope.Inherited...), hosts...)
	}
	return WithScope(ctx, scope)
}

// providerHosts is the host each provider of the web toolkit sends its key to.
var providerHosts = map[string]string{
	"tavily":      "https://api.tavily.com",
	"brave":       "https://api.search.brave.com",
	"ddg_instant": "https://api.duckduckgo.com",
	"firecrawl":   "https://api.firecrawl.dev",
	"shodan":      "https://api.shodan.io",
}

// webProviderHosts reads the providers the toolkit is set up with.
func webProviderHosts(doc map[string]any) []string {
	providers, _ := doc["providers"].(map[string]any)
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []string
	for _, name := range names {
		if host, ok := providerHosts[name]; ok {
			out = append(out, host)
		}
	}
	return out
}
