// toolkit_check.go implements the connection check for TOOLKIT credentials —
// the half of #319 that check_connection.go deliberately left out.
//
// # Why this file exists beside check_connection.go
//
// check_connection.go checks the eight `ai_credentials` provider types by
// delegating to the LLM gateway, which owns the SSRF-safe egress allowlist for
// a tenant-authored api_base. Every OTHER known type — github, gitlab,
// bitbucket, jira, confluence — answered the honest "Checking connection is
// not supported yet for configuration type github", because the gateway speaks
// to LLM providers and nothing else. #920 recorded the same gap for `aha`,
// whose descriptor advertises the button: the map below grew to cover it, and
// a family still absent from it is one whose SDK check is not a single
// authenticated GET (an OAuth exchange, a POST that mints a token) or that has
// no network endpoint at all.
//
// The consequence was user visible and is recorded in the live lane's own
// header (apps/elitea-web/e2e/live/toolkits.indicators.spec.ts): the credential
// card's attention indicator could not light for ANY toolkit credential, right
// or wrong, so a token the provider refuses looked exactly like a token that
// works until the first tool run failed.
//
// # What a check is here, and what it is NOT
//
// ONE authenticated metadata GET per family, with a 5 s budget, against the
// endpoint the stored credential names. It reads the identity the credential
// belongs to and nothing else: no repository, no issue, no page. It writes
// nothing, anywhere — the same rule stored_check.go states at length for the
// LLM path, and for the same reason (status_ok records ADMISSION, not a
// provider verdict).
//
// # The four outcomes
//
// A check answers exactly one of:
//
//	ok               2xx — the provider recognised the credential
//	auth_failed      401/403 — the provider refused it
//	unreachable      no answer, a timeout, or an answer nobody can read
//	unsupported_type this build cannot check this type, or this auth method
//
// The MESSAGE for each is a fixed constant. No provider response body, no
// error text, and no part of the credential ever reaches it: a "test
// connection" control that echoes the upstream body is a way to read a secret
// back out of a project you can only write to.
//
// # Egress
//
// The base URL is tenant-authored (#13), so it is checked against an allowlist
// BEFORE the dial, with the same host-name matching rules the DeepWiki and
// Inventory facades use (internal/providerhost/material.GitEgressPolicy —
// hostnames, case-insensitive, `*.` for direct subdomains only).
// ELITEA_TOOLKIT_CHECK_ALLOWLIST replaces the default list; unset, the default
// is the vendors' PUBLIC API hosts, so a SaaS deployment works out of the box
// and a self-hosted GitLab or Jira has to be named. An empty allowlist here
// does NOT mean "refuse everything" the way DeepWiki's does, because unlike a
// clone this call reaches a host the platform itself already ships as a
// toolkit default.
//
// The host-name check is the outer bound. Every dial then goes through the
// egress guard (internal/infra/egress): the host is resolved and classified at
// dial time, the checked IP literal is dialled, no proxy is used, response
// headers are capped and the body is never read, and a redirect is never
// followed. A loopback or private-network address is refused unless a CIDR
// block, IP literal or `localhost` entry of the same variable names it, each
// entry for its own range; link-local, metadata, multicast and reserved
// addresses are refused whatever it says. A self-hosted provider on a private
// address therefore needs its name AND its range, for example
// `gitlab.corp.example, 10.20.0.0/16`. A bare `*` is not accepted: it is
// dropped, so a list holding only `*` refuses every host.
package configurations

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

// ToolkitCheckAllowlistEnv names the variable that replaces the built-in host
// list. Spelled out as a literal because the env-drift gate and the chart are
// both searched by the string.
const ToolkitCheckAllowlistEnv = "ELITEA_TOOLKIT_CHECK_ALLOWLIST"

// defaultToolkitCheckAllowlist is the public API host of every family
// toolkitCheckProbes carries.
//
// It is a DEFAULT, not a floor: setting the variable replaces it entirely, so a
// deployment that must not reach github.com can say so. `*.atlassian.net`
// covers a Jira/Confluence Cloud tenant and `*.aha.io` an Aha! one, which are
// direct subdomains by construction. A self-hosted Langfuse, like a
// self-hosted GitLab, has to be named.
//
// The web and host-intelligence providers (#1238) are listed too: their
// credentials are API keys for one fixed vendor host each.
const defaultToolkitCheckAllowlist = "api.github.com, github.com, gitlab.com, api.bitbucket.org, bitbucket.org, *.atlassian.net, *.aha.io, api.figma.com, cloud.langfuse.com, " +
	"api.tavily.com, api.firecrawl.dev, api.search.brave.com, api.duckduckgo.com, api.shodan.io, " +
	// #2143: the vendors' public hosts for the test-management families. A
	// self-hosted TestRail, qTest, Zephyr Enterprise, ReportPortal or Azure
	// DevOps Server has to be named, like a self-hosted GitLab.
	"dev.azure.com, *.visualstudio.com, *.qtestnet.com, *.testrail.io, xray.cloud.getxray.app, us.xray.cloud.getxray.app, " +
	"eu.xray.cloud.getxray.app, au.xray.cloud.getxray.app, api.zephyrscale.smartbear.com, login.microsoftonline.com, " +
	"graph.microsoft.com, api.test.io"

// toolkitCheckTimeout bounds ONE probe. It is short on purpose: the credential
// card checks a whole project's rows at once through the batch route, whose own
// budget (batchConnectionCheckBudget) has to cover all of them.
const toolkitCheckTimeout = 5 * time.Second

// The reason vocabulary. These four strings are the contract this file
// publishes; the handler puts them on the wire beside `success`.
const (
	ToolkitCheckReasonOK              = "ok"
	ToolkitCheckReasonAuthFailed      = "auth_failed"
	ToolkitCheckReasonUnreachable     = "unreachable"
	ToolkitCheckReasonUnsupportedType = "unsupported_type"
)

// The user-facing message for each reason. Fixed constants: see the package
// doc's "what a check is NOT".
const (
	toolkitCheckOKMessage          = "Connection successful"
	toolkitCheckAuthFailedMessage  = "Authentication failed. The provider rejected this credential."
	toolkitCheckUnreachableMessage = "Could not reach the provider with this credential."
	// toolkitCheckAppKeyMessage is the ONE thing this build says about a GitHub
	// App credential it cannot sign with. It names the two fields and nothing
	// else: a parser's error text about a PEM block can quote the material it
	// was given, and this message is rendered on a credential card that a
	// project member with read access can see.
	toolkitCheckAppKeyMessage = "Authentication failed. The App ID and private key could not be used to sign a request."
	// toolkitCheckUnsupportedAuthMessage covers a credential whose METHOD this
	// build has no probe for. It is not a verdict on the credential.
	toolkitCheckUnsupportedAuthMessage = "This credential uses an authentication method this platform cannot test yet."
)

// toolkitCheckEgressRefusedMessage is the ONE user-facing answer for a
// destination the toolkit check refuses on egress grounds (issue #1460, item
// 12): a host that ELITEA_TOOLKIT_CHECK_ALLOWLIST does not name, and an
// allowlisted host that does not resolve, or resolves only to addresses the
// egress guard refuses. The text is identical for all of them on purpose. A
// tenant who can author a credential and press Test connection must not learn
// from the answer whether an internal name resolves, or to which address
// class: that would make the check a DNS and SSRF oracle.
//
// It may name the host, because the credential author typed it (egressSubject
// shows only a plain host name or address). It does not suggest an allowlist
// change, because for some refusals (cloud metadata, link-local, multicast,
// reserved and unspecified addresses) no allowlist entry helps. The
// distinguishing reason, with the address class and the resolved addresses,
// is in the elitea-main log only (logToolkitCheckEgressRefusal).
func toolkitCheckEgressRefusedMessage(host string) string {
	return egressSubject(host) + " is refused by the egress policy of the toolkit connection check (the " +
		ToolkitCheckAllowlistEnv + " setting of elitea-main and its address guard). " +
		"An operator can find the reason in the elitea-main log."
}

// Operator remedies for a refused toolkit check, logged with the refusal.
const (
	toolkitCheckRemedyAddHost = "add the host to " + ToolkitCheckAllowlistEnv
	toolkitCheckRemedyAddCIDR = "the host resolves to a private address: add the address or its range (CIDR) " +
		"next to the host name in " + ToolkitCheckAllowlistEnv
	toolkitCheckRemedyNever = "the host resolves only to an address class that elitea-main never connects to " +
		"(cloud metadata, link-local, multicast, reserved or unspecified), whatever " +
		ToolkitCheckAllowlistEnv + " says; no allowlist entry permits it"
	toolkitCheckRemedyResolve = "the host did not resolve; check its DNS name"
)

// Reasons of logToolkitCheckEgressRefusal.
const (
	toolkitCheckRefusalHostNotAllowlisted = "host_not_allowlisted"
	toolkitCheckRefusalAddressRefused     = "address_refused"
	toolkitCheckRefusalDestinationRefused = "destination_refused"
)

// logToolkitCheckEgressRefusal writes the operator half of an egress refusal:
// which rule refused the host and what, if anything, an operator can change.
// The tenant sees only toolkitCheckEgressRefusedMessage. The log carries the
// host (never the URL, whose path and query are tenant data) and, for an
// address refusal, each resolved address with its class. err is nil for a
// host off the allowlist, and the guard's error otherwise.
func logToolkitCheckEgressRefusal(ctx context.Context, configType, host string, err error) (reason string) {
	attrs := []any{"type", configType, "host", host}
	var refused *egress.AddressRefusedError
	switch {
	case err == nil:
		reason = toolkitCheckRefusalHostNotAllowlisted
		attrs = append(attrs, "remedy", toolkitCheckRemedyAddHost)
	case errors.As(err, &refused):
		reason = toolkitCheckRefusalAddressRefused
		addresses := make([]string, 0, len(refused.Addresses))
		for _, a := range refused.Addresses {
			addresses = append(addresses, a.IP.String()+" ("+a.Class.String()+")")
		}
		remedy := toolkitCheckRemedyNever
		if refused.Allowlistable() {
			remedy = toolkitCheckRemedyAddCIDR
		}
		attrs = append(attrs, "addresses", strings.Join(addresses, ", "), "remedy", remedy)
	default:
		reason = toolkitCheckRefusalDestinationRefused
		attrs = append(attrs, "remedy", toolkitCheckRemedyResolve)
	}
	slog.WarnContext(ctx, "toolkit_check: egress refused the destination", append([]any{"reason", reason}, attrs...)...)
	return reason
}

// ToolkitCheckOutcome is one probe's verdict.
//
// Reason is always one of the four constants above, so a caller switches on a
// closed set rather than parsing Message — which exists for the browser and may
// be reworded.
type ToolkitCheckOutcome struct {
	Reason  string
	Message string
}

// Success reports the one reason that means the provider recognised the
// credential.
func (o ToolkitCheckOutcome) Success() bool { return o.Reason == ToolkitCheckReasonOK }

// ToolkitConnectionChecker probes ONE toolkit credential.
//
// Implementations MUST NOT report ok without an actual round trip, and MUST NOT
// put provider text or credential material into Message.
type ToolkitConnectionChecker interface {
	CheckToolkit(ctx context.Context, configType string, data map[string]any) ToolkitCheckOutcome
}

// WithToolkitConnectionChecker replaces the checker built from the environment.
// It exists for tests, which point it at an httptest provider; production
// composition uses the default.
func WithToolkitConnectionChecker(checker ToolkitConnectionChecker) Option {
	return func(handler *Handler) { handler.toolkitChecker = checker }
}

// authorizeOutcome is what a probe's authorize step answers.
//
// Three answers, not two. The original form was a bool, so every "I did not
// build the headers" became unsupported_type — including a GitHub App
// credential whose private key does not parse, which is not an unsupported
// METHOD but a supported method with unusable stored material, and reads to the
// operator as "the platform cannot check this" when the truth is "this
// credential will not authenticate" (#857).
type authorizeOutcome struct {
	// authorized is true when the header now carries the credential.
	authorized bool
	// rejection, when non-empty, is the fixed user-facing message for a
	// credential this probe understood and could not use. It is reported as
	// auth_failed. It never carries key material, provider text, or a parser's
	// error string — see the package doc's "what a check is NOT".
	rejection string
}

// authorizedRequest says the request now carries the credential.
func authorizedRequest() authorizeOutcome { return authorizeOutcome{authorized: true} }

// unsupportedAuth says this build has no probe for the method the credential
// carries. The credential may be perfectly good.
func unsupportedAuth() authorizeOutcome { return authorizeOutcome{} }

// rejectedAuth says the method IS supported and the stored material cannot be
// used, which is a verdict on the credential and is reported as auth_failed.
func rejectedAuth(message string) authorizeOutcome { return authorizeOutcome{rejection: message} }

// toolkitProbe describes one family's metadata GET.
//
// path is joined onto the credential's own base URL. authorize turns the stored
// data into the request headers and says which of the three answers above
// applies. path reads the same data authorize does, so a family whose endpoint
// depends on the auth shape (GitHub: /user for a user credential, /app for an
// App) must decide both from one helper — see githubAuthMode.
type toolkitProbe struct {
	// baseURLFields are read in order; the first non-empty one wins.
	baseURLFields []string
	// defaultBaseURL is the vendor's public API host, used when the credential
	// names none. It matches the SDK toolkit's own prefill, so the allowlist
	// sees the host a real call would reach rather than an empty string.
	defaultBaseURL string
	// path is appended to the base URL. It reads an identity, never content.
	path      func(data map[string]any) string
	authorize func(header http.Header, data map[string]any) authorizeOutcome
	// normalizeBase, when set, rewrites the base URL before the path is
	// joined (qtest: a pasted `/api/v3` suffix is stripped).
	normalizeBase func(base string) string
	// authFailedStatuses are statuses, beyond 401 and 403, that THIS provider
	// answers for a credential it does not recognise (ado: 203 and a sign-in
	// page). Per probe, because a 203 from any other provider through a
	// transforming proxy is not a refusal.
	authFailedStatuses []int
	// mint, when set, replaces the single authenticated GET above with a
	// token exchange (toolkit_check_mint.go). Such a probe sets neither path
	// nor authorize.
	mint *tokenMint
}

// toolkitCheckProbes is the set of types this build can check.
//
// A type that is NOT here answers unsupported_type, which is the same honest
// answer connectionCheckNotSupportedMessage already gave. Adding a family means
// adding a probe that reads an IDENTITY: a call that lists repositories or
// issues would turn a scope problem into "your credential is broken".
var toolkitCheckProbes = map[string]toolkitProbe{
	"github": {
		baseURLFields:  []string{"base_url"},
		defaultBaseURL: "https://api.github.com",
		path:           githubProbePath,
		authorize:      authorizeGitHub,
	},
	"gitlab": {
		baseURLFields:  []string{"url", "base_url"},
		defaultBaseURL: "https://gitlab.com",
		path:           func(map[string]any) string { return "/api/v4/user" },
		authorize:      authorizeGitLab,
	},
	"bitbucket": {
		baseURLFields:  []string{"url", "base_url"},
		defaultBaseURL: "https://api.bitbucket.org",
		path:           func(map[string]any) string { return "/2.0/user" },
		authorize:      authorizeBasicOrBearer("username", "password", "token", "api_key"),
	},
	"jira": {
		baseURLFields:  []string{"base_url", "url"},
		defaultBaseURL: "",
		path:           jiraMyselfPath,
		authorize:      authorizeBasicOrBearer("username", "api_key", "token", "api_key"),
	},
	"confluence": {
		baseURLFields:  []string{"base_url", "url"},
		defaultBaseURL: "",
		path:           func(map[string]any) string { return "/rest/api/user/current" },
		authorize:      authorizeBasicOrBearer("username", "api_key", "token", "api_key"),
	},
	// aha (#920). The type's descriptor has advertised has_test_connection
	// since it shipped and the form has always rendered the button, but no
	// probe existed, so EVERY input — a malformed string, an unroutable host,
	// a real tenant — answered unsupported_type. The endpoint and the header
	// are the SDK configuration's own (elitea_sdk/configurations/aha.py:
	// `GET {base_url}/api/v1/me`, bearer), so the two sides agree about what
	// a working Aha! credential is.
	//
	// There is NO default base URL: an Aha! tenant is a company subdomain
	// (https://mycompany.aha.io), so a credential that names none cannot be
	// probed at all and says so rather than dialling somebody else's tenant.
	"aha": {
		baseURLFields:  []string{"base_url", "url"},
		defaultBaseURL: "",
		path:           func(map[string]any) string { return "/api/v1/me" },
		authorize:      authorizeBearer("api_key", "token", "access_token"),
	},
	// figma. The credential carries a token and nothing else — the API host
	// is the product's, not the tenant's — so defaultBaseURL is where every
	// probe goes (elitea_sdk/configurations/figma.py). The header is Figma's
	// own X-Figma-Token: a personal access token presented as a bearer is
	// answered 403, which would read here as a refused credential.
	"figma": {
		baseURLFields:  []string{"base_url", "url"},
		defaultBaseURL: "https://api.figma.com",
		path:           func(map[string]any) string { return "/v1/me" },
		authorize:      authorizeHeaderToken("X-Figma-Token", "token", "api_key", "access_token"),
	},
	// langfuse. Basic auth over the key PAIR, against the projects endpoint
	// the SDK deliberately chose: /api/public/health is unauthenticated and
	// answers 200 for any key, which would certify every credential
	// (elitea_sdk/configurations/langfuse.py says so in its own comment).
	"langfuse": {
		baseURLFields:  []string{"base_url", "url"},
		defaultBaseURL: "",
		path:           func(map[string]any) string { return "/api/public/projects" },
		authorize:      authorizeBasicPair("public_key", "secret_key"),
	},
	// The web search and host-intelligence providers (#1238). Each has ONE
	// vendor host, so no base URL field is read: a stored credential cannot
	// point its probe anywhere else. Each probe is the cheapest authenticated
	// read the vendor documents.
	//
	// tavily: the account usage read, which spends no credit.
	"tavily": {
		defaultBaseURL: "https://api.tavily.com",
		path:           func(map[string]any) string { return "/usage" },
		authorize:      authorizeBearer("api_key"),
	},
	// firecrawl: the team's credit balance, which spends no credit.
	"firecrawl": {
		defaultBaseURL: "https://api.firecrawl.dev",
		path:           func(map[string]any) string { return "/v2/team/credit-usage" },
		authorize:      authorizeBearer("api_key"),
	},
	// brave_search: Brave has no free identity read, so the probe is one
	// one-result search (one billed request).
	"brave_search": {
		defaultBaseURL: "https://api.search.brave.com",
		path:           func(map[string]any) string { return "/res/v1/web/search?q=elitea&count=1" },
		authorize:      authorizeHeaderToken("X-Subscription-Token", "api_key"),
	},
	// duckduckgo_instant has no key: the probe is one instant-answer read,
	// which says whether the API is reachable from this deployment.
	"duckduckgo_instant": {
		defaultBaseURL: "https://api.duckduckgo.com",
		path: func(map[string]any) string {
			return "/?q=elitea&format=json&no_html=1&skip_disambig=1&t=elitea"
		},
		authorize: func(http.Header, map[string]any) authorizeOutcome { return authorizedRequest() },
	},
	// shodan: /api-info reports the plan and spends no credit. Shodan takes
	// the key ONLY as a query parameter, so it rides in the URL; this file
	// never logs or returns a URL (see CheckToolkit).
	"shodan": {
		defaultBaseURL: "https://api.shodan.io",
		path: func(data map[string]any) string {
			return "/api-info?key=" + url.QueryEscape(strVal(data, "api_key"))
		},
		authorize: func(_ http.Header, data map[string]any) authorizeOutcome {
			if strVal(data, "api_key") == "" {
				return unsupportedAuth()
			}
			return authorizedRequest()
		},
	},
}

// init merges the probes of toolkit_check_vendors.go. They live in their own
// file for the per-vendor commentary; a duplicate key is a programming error.
func init() {
	for configType, probe := range vendorProbes() {
		if _, dup := toolkitCheckProbes[configType]; dup {
			panic("toolkit_check: duplicate probe for " + configType)
		}
		toolkitCheckProbes[configType] = probe
	}
}

// IsToolkitCheckableType reports whether this build carries a probe for the
// type. The handlers ask before they refuse, so a toolkit type keeps the
// "not supported yet" answer it always had rather than becoming an error.
func IsToolkitCheckableType(configType string) bool {
	_, ok := toolkitCheckProbes[configType]
	return ok
}

// jiraMyselfPath honours the credential's own api_version, because a Jira
// Server deployment pinned to v2 answers 404 on the v3 path and a 404 is not a
// credential verdict.
func jiraMyselfPath(data map[string]any) string {
	version := strVal(data, "api_version")
	if version != "2" && version != "3" {
		version = "2"
	}
	return "/rest/api/" + version + "/myself"
}

// The three authentication shapes the github type's own schema declares, as its
// `auth` subsections name them (sdk_config_schemas.json): a token, a
// username/password pair, and an App id with a private key.
const (
	githubAuthToken = "token"
	githubAuthBasic = "basic"
	githubAuthApp   = "app"
)

// githubAuthMode reports which shape a stored credential carries.
//
// ONE helper, read by both path and authorize, because the endpoint and the
// credential have to agree: an App JWT presented to /user is answered 403 by
// GitHub, which this file would then report as auth_failed for a credential
// that is in fact fine. The order is the order a worker resolves them in: an
// explicit token wins, then a user pair, then the App fields.
//
// An App credential missing one of its two fields still reads as githubAuthApp.
// That is deliberate: the operator chose the App shape, so the honest answer is
// a verdict on the credential (auth_failed, "the App ID and private key could
// not be used") rather than "this platform cannot test this method".
func githubAuthMode(data map[string]any) string {
	switch {
	case firstStrVal(data, "access_token", "token", "api_key") != "":
		return githubAuthToken
	case strVal(data, "username") != "" && strVal(data, "password") != "":
		return githubAuthBasic
	case strVal(data, "app_private_key") != "" || strVal(data, "app_id") != "":
		return githubAuthApp
	default:
		return ""
	}
}

// githubProbePath picks the identity endpoint for the shape.
//
// /app is the App's own identity read — the exact counterpart of /user, and the
// one call GitHub documents as authenticated by the App JWT alone, with no
// installation chosen. Reading an INSTALLATION token instead would need an
// installation id this credential does not carry, and would turn "this App is
// not installed anywhere yet" into a credential failure.
func githubProbePath(data map[string]any) string {
	if githubAuthMode(data) == githubAuthApp {
		return "/app"
	}
	return "/user"
}

// githubAppJWTLifetime is how long the minted JWT is valid, measured from its
// own iat. GitHub refuses an App JWT whose exp is more than ten minutes after
// its iat, so ten minutes is both the documented maximum and the whole life
// this probe needs: the token is minted, spent on one GET, and dropped.
const githubAppJWTLifetime = 10 * time.Minute

// githubAppClockSkew backdates iat. GitHub refuses a JWT issued in its own
// future, and a host clock a second or two ahead of GitHub's is ordinary. The
// skew is taken OUT of the ten minutes rather than added to them, so exp - iat
// stays within the limit above.
const githubAppClockSkew = 60 * time.Second

// authorizeGitHub accepts all three shapes the type's schema declares.
//
// The App branch signs a short-lived RS256 JWT with the stored private key and
// presents it as a bearer token, which is exactly what a GitHub App does before
// it has chosen an installation. Every failure of that signing is one fixed
// message: a credential the platform understood and cannot use is auth_failed,
// and the reason it could not be used is never spelled out, because every
// specific reason is a statement about the key material.
func authorizeGitHub(header http.Header, data map[string]any) authorizeOutcome {
	switch githubAuthMode(data) {
	case githubAuthToken:
		header.Set("Authorization", "Bearer "+firstStrVal(data, "access_token", "token", "api_key"))
		return authorizedRequest()
	case githubAuthBasic:
		setBasicAuth(header, strVal(data, "username"), strVal(data, "password"))
		return authorizedRequest()
	case githubAuthApp:
		token, err := githubAppJWT(strVal(data, "app_id"), strVal(data, "app_private_key"), time.Now())
		if err != nil {
			return rejectedAuth(toolkitCheckAppKeyMessage)
		}
		header.Set("Authorization", "Bearer "+token)
		return authorizedRequest()
	default:
		return unsupportedAuth()
	}
}

// githubAppJWT mints the App's own bearer token.
//
// now is a parameter so a test can pin the window rather than assert on a clock.
// The returned error is for the caller's control flow only: it is mapped to the
// one fixed message above and never reaches a response.
func githubAppJWT(appID, privateKeyPEM string, now time.Time) (string, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return "", errors.New("the credential names no GitHub App id")
	}
	key, err := parseRSAPrivateKey(privateKeyPEM)
	if err != nil {
		return "", err
	}
	issued := now.Add(-githubAppClockSkew)
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    appID,
		IssuedAt:  jwt.NewNumericDate(issued),
		ExpiresAt: jwt.NewNumericDate(issued.Add(githubAppJWTLifetime)),
	})
	return token.SignedString(key)
}

// parseRSAPrivateKey reads the PEM GitHub hands out when an App key is created.
//
// GitHub issues PKCS#1 ("BEGIN RSA PRIVATE KEY"); a key round-tripped through
// other tooling often comes back as PKCS#8 ("BEGIN PRIVATE KEY"), so both are
// accepted. A key whose line breaks were lost on the way in (a single-line
// paste, #3900) is rebuilt first; see normalizePEM. Nothing derived from the
// input reaches an error message: every failure is one of the static errors
// below.
func parseRSAPrivateKey(privateKeyPEM string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(normalizePEM(strings.TrimSpace(privateKeyPEM))))
	if block == nil {
		return nil, errors.New("the stored GitHub App key is not a PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the stored GitHub App key is not a readable private key")
	}
	key, isRSA := parsed.(*rsa.PrivateKey)
	if !isRSA {
		// GitHub App keys are RSA. Anything else cannot sign the RS256 JWT the
		// API requires, so it is unusable rather than merely unexpected.
		return nil, errors.New("the stored GitHub App key is not an RSA key")
	}
	return key, nil
}

// authorizeGitLab uses the header GitLab documents for a personal access
// token. A Bearer header works for an OAuth token only, and the field this
// platform stores is the PAT.
func authorizeGitLab(header http.Header, data map[string]any) authorizeOutcome {
	if token := firstStrVal(data, "private_token", "token", "api_key", "access_token"); token != "" {
		header.Set("PRIVATE-TOKEN", token)
		return authorizedRequest()
	}
	return unsupportedAuth()
}

// authorizeBasicOrBearer builds the Atlassian/Bitbucket shape: a user name plus
// a token is HTTP basic (Cloud), a token alone is a bearer (Server/DC PAT).
func authorizeBasicOrBearer(userField, secretField string, bearerFields ...string) func(http.Header, map[string]any) authorizeOutcome {
	return func(header http.Header, data map[string]any) authorizeOutcome {
		user := strVal(data, userField)
		secret := strVal(data, secretField)
		if user != "" && secret != "" {
			setBasicAuth(header, user, secret)
			return authorizedRequest()
		}
		if token := firstStrVal(data, bearerFields...); token != "" {
			header.Set("Authorization", "Bearer "+token)
			return authorizedRequest()
		}
		return unsupportedAuth()
	}
}

// authorizeBearer presents the first non-empty field as a bearer token. It is
// the shape of every credential whose whole secret is one API token.
func authorizeBearer(tokenFields ...string) func(http.Header, map[string]any) authorizeOutcome {
	return func(header http.Header, data map[string]any) authorizeOutcome {
		if token := firstStrVal(data, tokenFields...); token != "" {
			header.Set("Authorization", "Bearer "+token)
			return authorizedRequest()
		}
		return unsupportedAuth()
	}
}

// authorizeHeaderToken presents the token in a VENDOR-NAMED header rather than
// Authorization. A provider that reads its own header answers 403 to a bearer,
// which this file would otherwise report as a refused credential.
func authorizeHeaderToken(headerName string, tokenFields ...string) func(http.Header, map[string]any) authorizeOutcome {
	return func(header http.Header, data map[string]any) authorizeOutcome {
		if token := firstStrVal(data, tokenFields...); token != "" {
			header.Set(headerName, token)
			return authorizedRequest()
		}
		return unsupportedAuth()
	}
}

// authorizeBasicPair is HTTP basic over two stored fields that are BOTH the
// credential — a key id and its secret — rather than a user name and a token.
// Missing either half is not a credential this build can present, and saying
// so is not a verdict on the half that is there.
func authorizeBasicPair(userField, secretField string) func(http.Header, map[string]any) authorizeOutcome {
	return func(header http.Header, data map[string]any) authorizeOutcome {
		user, secret := strVal(data, userField), strVal(data, secretField)
		if user == "" || secret == "" {
			return unsupportedAuth()
		}
		setBasicAuth(header, user, secret)
		return authorizedRequest()
	}
}

// setBasicAuth writes the header. Its callers have already established that
// both halves are present, so it has nothing left to report.
func setBasicAuth(header http.Header, user, secret string) {
	header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+secret)))
}

// httpToolkitConnectionChecker is the production checker: an allowlist, a
// bounded client, and one request.
type httpToolkitConnectionChecker struct {
	client  *http.Client
	policy  material.GitEgressPolicy
	private *egresslib.Allowlist
	// guard is the dial-time guard; it also reports the outer bound's
	// refusals (egress.Guard.HostNotAllowed), so both are signals.
	guard *egress.Guard
}

// NewToolkitConnectionCheckerFromEnv builds the checker every deployment gets.
//
// It never returns nil: a checker with an empty allowlist still answers, and
// what it answers is the egress refusal, which names the variable an operator
// has to set. A nil checker would instead read as "this type cannot be
// checked", which is a different and wrong statement.
func NewToolkitConnectionCheckerFromEnv() ToolkitConnectionChecker {
	raw := strings.TrimSpace(os.Getenv(ToolkitCheckAllowlistEnv))
	if raw == "" {
		raw = defaultToolkitCheckAllowlist
	}
	return NewToolkitConnectionChecker(raw)
}

// NewToolkitConnectionChecker builds a checker over the allowlist text (the
// grammar in the package doc). Every probe dials through an egress guard built
// from the same text; opts reach that guard (tests inject a resolver).
func NewToolkitConnectionChecker(allowlist string, opts ...egress.Option) ToolkitConnectionChecker {
	policy, private := parseToolkitCheckAllowlist(allowlist)
	guard := egress.NewForSurface(egress.SurfaceToolkitCheck, private, opts...)
	return &httpToolkitConnectionChecker{
		client: &http.Client{
			// The guard's transport: dial-time classification of the checked
			// IP, no proxy, capped response headers. The probe reads only the
			// status line and closes the body unread.
			Transport: guard.RoundTripper(),
			Timeout:   toolkitCheckTimeout,
			// A credential check follows no redirects. A provider that answers
			// 30x to an authenticated identity read is answering something this
			// probe cannot interpret, and following it would replay the
			// Authorization header at a host the allowlist never saw.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		policy:  policy,
		private: private,
		guard:   guard,
	}
}

// parseToolkitCheckAllowlist reads one operator list twice. Every entry except
// `*` is a host-name entry of the outer bound; the entries egresslib also
// parses are handed to the egress guard, where a CIDR block, an IP literal or
// `localhost` permits its own private range and a name permits none. `*` is
// dropped rather than honoured: with the dial-time guard it could only lift
// the host-name bound, and nothing needs that.
func parseToolkitCheckAllowlist(raw string) (material.GitEgressPolicy, *egresslib.Allowlist) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	entries := make([]string, 0, len(fields))
	for _, field := range fields {
		if entry := strings.ToLower(strings.TrimSpace(field)); entry != "" && entry != "*" {
			entries = append(entries, entry)
		}
	}
	private, _ := egresslib.ParsePartial(entries)
	return material.ParseGitEgress(strings.Join(entries, ","), ToolkitCheckAllowlistEnv), private
}

// allowsHost is the outer bound: a named host, or an IP-literal host inside a
// CIDR block or equal to an IP entry of the same list.
func (c *httpToolkitConnectionChecker) allowsHost(target *url.URL) bool {
	if c.policy.Allow(target.Hostname()) == nil {
		return true
	}
	// Allows admits everything on an empty list, so it is only asked when the
	// list names something.
	return net.ParseIP(target.Hostname()) != nil && c.private.Configured() && c.private.Allows(target.String())
}

// CheckToolkit performs the probe. It never returns an error: every failure is
// one of the four reasons, because every one of them is an answer the browser
// has to render.
func (c *httpToolkitConnectionChecker) CheckToolkit(ctx context.Context, configType string, data map[string]any) ToolkitCheckOutcome {
	probe, known := toolkitCheckProbes[configType]
	if !known {
		return ToolkitCheckOutcome{
			Reason:  ToolkitCheckReasonUnsupportedType,
			Message: connectionCheckNotSupportedMessage(configType),
		}
	}
	if data == nil {
		data = map[string]any{}
	}

	if probe.mint != nil {
		return c.checkMinted(ctx, configType, probe.mint, data)
	}

	target, ok := c.resolveTarget(probe, data)
	if !ok {
		return ToolkitCheckOutcome{
			Reason:  ToolkitCheckReasonUnsupportedType,
			Message: "This credential does not name an endpoint to check.",
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return ToolkitCheckOutcome{Reason: ToolkitCheckReasonUnreachable, Message: toolkitCheckUnreachableMessage}
	}
	request.Header.Set("Accept", "application/json")
	if auth := probe.authorize(request.Header, data); !auth.authorized {
		return unauthorizedOutcome(auth)
	}

	response, refused := c.send(ctx, configType, request)
	if refused != nil {
		return *refused
	}
	defer func() { _ = response.Body.Close() }()

	for _, status := range probe.authFailedStatuses {
		if response.StatusCode == status {
			return ToolkitCheckOutcome{Reason: ToolkitCheckReasonAuthFailed, Message: toolkitCheckAuthFailedMessage}
		}
	}
	return outcomeForStatus(response.StatusCode)
}

// unauthorizedOutcome answers an authorize step that did not build the header.
func unauthorizedOutcome(auth authorizeOutcome) ToolkitCheckOutcome {
	if auth.rejection != "" {
		// The method IS supported and the stored material cannot be used. That
		// is a verdict on the credential, so it is auth_failed — and it is
		// reached WITHOUT a dial, because there is nothing to ask the provider.
		return ToolkitCheckOutcome{Reason: ToolkitCheckReasonAuthFailed, Message: auth.rejection}
	}
	// The credential is not necessarily wrong — this build simply has no
	// probe for the authentication method it carries.
	return ToolkitCheckOutcome{Reason: ToolkitCheckReasonUnsupportedType, Message: toolkitCheckUnsupportedAuthMessage}
}

// send applies the egress bound and makes ONE round trip. A non-nil refusal is
// the finished outcome for a destination the policy refuses or a dial that
// failed; otherwise the caller owns (and must close) the response.
func (c *httpToolkitConnectionChecker) send(ctx context.Context, configType string, request *http.Request) (*http.Response, *ToolkitCheckOutcome) {
	host := request.URL.Hostname()
	if !c.allowsHost(request.URL) {
		c.guard.HostNotAllowed(ctx, request.URL.String())
		logToolkitCheckEgressRefusal(ctx, configType, host, nil)
		return nil, &ToolkitCheckOutcome{Reason: ToolkitCheckReasonUnreachable, Message: toolkitCheckEgressRefusedMessage(host)}
	}
	response, err := c.client.Do(request)
	if errors.Is(err, egress.ErrDestinationRefused) {
		// The name did not resolve, or resolved only to addresses the guard
		// refuses. The tenant gets the SAME answer as for a host off the
		// list, so the check is no DNS or SSRF oracle; the address class and
		// the resolved addresses go to the operator log only.
		logToolkitCheckEgressRefusal(ctx, configType, host, err)
		return nil, &ToolkitCheckOutcome{Reason: ToolkitCheckReasonUnreachable, Message: toolkitCheckEgressRefusedMessage(host)}
	}
	if err != nil {
		// The cause is deliberately dropped rather than logged with the
		// request: a transport error's text carries the full URL, which is
		// tenant data, and this function is called once per row of a list.
		return nil, &ToolkitCheckOutcome{Reason: ToolkitCheckReasonUnreachable, Message: toolkitCheckUnreachableMessage}
	}
	return response, nil
}

// resolveTarget joins the credential's base URL and the probe's path.
//
// A base URL with a path of its own is kept (a Confluence Cloud base ends in
// /wiki), which is why the join is a string concatenation of trimmed parts
// rather than url.Parse of the path alone.
func (c *httpToolkitConnectionChecker) resolveTarget(probe toolkitProbe, data map[string]any) (*url.URL, bool) {
	base := strings.TrimSpace(firstStrVal(data, probe.baseURLFields...))
	if base == "" {
		base = probe.defaultBaseURL
	}
	if base == "" {
		return nil, false
	}
	if probe.normalizeBase != nil {
		base = probe.normalizeBase(base)
	}
	parsed, err := url.Parse(strings.TrimRight(base, "/") + probe.path(data))
	if err != nil || parsed.Host == "" {
		return nil, false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		// A stored `file:` or `gopher:` base URL is tenant-authored input, and
		// a scheme nobody expected is not something to dial and find out.
		return nil, false
	}
	// A credential must not smuggle its own auth past the header this probe
	// sets, and a fragment or query on an identity read means nothing.
	parsed.User = nil
	parsed.Fragment = ""
	return parsed, true
}

// outcomeForStatus maps one HTTP status onto the closed reason vocabulary.
//
// 401 AND 403 are both auth_failed. A 403 from these five providers is a token
// that authenticated and may not do this, which for an identity read is the
// same operational answer as a token that did not authenticate: the credential
// as stored cannot be used. Splitting them would need a fifth reason nothing
// renders differently.
func outcomeForStatus(status int) ToolkitCheckOutcome {
	switch {
	case status >= 200 && status < 300:
		return ToolkitCheckOutcome{Reason: ToolkitCheckReasonOK, Message: toolkitCheckOKMessage}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ToolkitCheckOutcome{Reason: ToolkitCheckReasonAuthFailed, Message: toolkitCheckAuthFailedMessage}
	default:
		return ToolkitCheckOutcome{
			Reason: ToolkitCheckReasonUnreachable,
			Message: fmt.Sprintf(
				"Could not verify the credential: the provider answered %d.", status),
		}
	}
}
