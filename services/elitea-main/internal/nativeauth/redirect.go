package nativeauth

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// Redirect URI rules (RFC 8252 §7), applied by both registration layers, the
// admin PUT and boot.
//
//  1. Private-use scheme: `scheme:/path`, the scheme in reverse-domain form
//     with at least two dot-separated labels (`ca.example.app:/oauth/callback`),
//     lower case, no authority (`//`), no query, no fragment. A scheme with no
//     dot (`elitea:`) is refused, as the ADR requires.
//  2. Loopback: `http://127.0.0.1/path` or `http://[::1]/path`, registered
//     WITHOUT a port; the port is free at authorize time (RFC 8252 §7.3).
//     https and any other host are refused (§8.3). So is `localhost`, with
//     one exception (ADR-0064 Amendment 2, A2.6): an `mcp` client whose entry
//     in the client registry file sets `allow_localhost_redirect` may register
//     `http://localhost/path` under the same rules (no port, any port at
//     authorize, exact path). `localhost` never matches 127.0.0.1 or the
//     reverse, and no other spelling of loopback is admitted. A client
//     registered through the admin API or by dynamic registration cannot set
//     the flag.
//  3. HTTPS: `https://host[:port]/path`, matched byte for byte, for a hosted
//     agent client. Only a client of the kind `mcp` has one (ADR-0064 decision
//     4), and an `mcp` client has no private-use scheme: ValidateRedirectURIFor
//     is the rule per kind.
//
// The path is restricted to unreserved characters and `/`: no percent-encoding,
// no IDN, nothing whose byte form and decoded form can differ, so "matches
// exactly" means one thing.

// MaxRedirectURIBytes bounds one redirect URI.
const MaxRedirectURIBytes = 512

// MaxRedirectURIs bounds the list on one client.
const MaxRedirectURIs = 5

var (
	privateUseSchemePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9-]+)+$`)
	redirectPathPattern     = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
	deniedSchemes           = map[string]bool{
		"http": true, "https": true, "javascript": true, "data": true, "file": true, "blob": true,
		"about": true, "ftp": true, "ws": true, "wss": true, "mailto": true, "intent": true,
		"content": true, "vbscript": true,
	}
)

// RedirectKind classifies a registered redirect URI.
type RedirectKind int

const (
	RedirectPrivateUse RedirectKind = iota + 1
	RedirectLoopback
	// RedirectLocalhost is `http://localhost/path`: admitted only for an
	// `mcp` client whose registry entry allows it.
	RedirectLocalhost
	// RedirectHTTPS is the callback of a hosted client, `mcp` only.
	RedirectHTTPS
)

// ErrRedirectURI is wrapped by every refusal of ValidateRedirectURI. The
// message after the colon is the reason the admin API shows per URI.
var ErrRedirectURI = errors.New("invalid redirect URI")

func redirectError(reason string) error {
	return &redirectURIError{reason: reason}
}

// hostRefused is the refusal of a host that this client may not use.
func hostRefused(reason string) error {
	return &redirectURIError{reason: reason, code: faults.NativeAuthRedirectHostRefused}
}

type redirectURIError struct {
	reason string
	code   faults.Code
}

func (e *redirectURIError) Error() string { return ErrRedirectURI.Error() + ": " + e.reason }
func (e *redirectURIError) Unwrap() error { return ErrRedirectURI }

// RedirectRefusalCode is the registered fault code of a refusal that has one,
// "" otherwise.
func RedirectRefusalCode(err error) faults.Code {
	var typed *redirectURIError
	if errors.As(err, &typed) {
		return typed.code
	}
	return ""
}

// RedirectReason extracts the human reason from a ValidateRedirectURI error.
func RedirectReason(err error) string {
	var typed *redirectURIError
	if errors.As(err, &typed) {
		return typed.reason
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// ValidateRedirectURI checks a URI of an `app` client and reports its kind.
func ValidateRedirectURI(raw string) (RedirectKind, error) {
	return ValidateRedirectURIFor(KindApp, raw)
}

// ValidateRedirectURIFor checks a URI that an administrator registers for a
// client of the kind and reports the URI's kind. An unknown client kind admits
// no URI.
func ValidateRedirectURIFor(clientKind, raw string) (RedirectKind, error) {
	return ValidateRedirectURIWith(clientKind, raw, false)
}

// ValidateRedirectURIWith is ValidateRedirectURIFor for a client whose registry
// entry may allow `localhost` (Client.AllowLocalhostRedirect). The allowance
// admits `localhost` for the kind `mcp` only.
func ValidateRedirectURIWith(clientKind, raw string, allowLocalhost bool) (RedirectKind, error) {
	kind, err := classifyRedirectURI(raw)
	if err != nil {
		return 0, err
	}
	switch {
	case kind == RedirectLocalhost && clientKind == KindMCP && allowLocalhost:
	case kind == RedirectLocalhost:
		return 0, hostRefused("localhost is not allowed for this client: use http://127.0.0.1/path or http://[::1]/path")
	case kind == RedirectLoopback && (clientKind == KindApp || clientKind == KindMCP):
	case kind == RedirectPrivateUse && clientKind == KindApp:
	case kind == RedirectHTTPS && clientKind == KindMCP:
	case kind == RedirectHTTPS:
		return 0, redirectError("the scheme https is not allowed for a native client")
	case kind == RedirectPrivateUse && clientKind == KindMCP:
		return 0, redirectError("an mcp client uses a loopback or an https redirect URI, not a private-use scheme")
	default:
		return 0, redirectError("the client kind is not known")
	}
	return kind, nil
}

func classifyRedirectURI(raw string) (RedirectKind, error) {
	if raw == "" {
		return 0, redirectError("the redirect URI is empty")
	}
	if len(raw) > MaxRedirectURIBytes {
		return 0, redirectError("the redirect URI is longer than 512 bytes")
	}
	for _, r := range raw {
		if r <= 0x20 || r >= 0x7f {
			return 0, redirectError("the redirect URI may contain only printable ASCII without spaces")
		}
	}
	if strings.ContainsAny(raw, "?#%\\") {
		return 0, redirectError("the redirect URI may not carry a query, a fragment, a backslash or percent-encoding")
	}
	scheme, rest, ok := strings.Cut(raw, ":")
	if !ok || scheme == "" {
		return 0, redirectError("the redirect URI has no scheme")
	}
	if scheme == "http" {
		return validateLoopback(raw)
	}
	if scheme == "https" {
		return validateHTTPS(raw)
	}
	if strings.ToLower(scheme) != scheme {
		return 0, redirectError("the scheme must be lower case")
	}
	if deniedSchemes[scheme] {
		return 0, redirectError("the scheme " + scheme + " is not allowed for a native client")
	}
	if !privateUseSchemePattern.MatchString(scheme) {
		return 0, redirectError("a private-use scheme must be in reverse-domain form with at least one dot, " +
			"for example com.example.app")
	}
	if strings.HasPrefix(rest, "//") {
		return 0, redirectError("a private-use redirect URI has no authority: use scheme:/path")
	}
	if !redirectPathPattern.MatchString(rest) {
		return 0, redirectError("the path must start with / and use only letters, digits and . _ ~ - /")
	}
	return RedirectPrivateUse, nil
}

func validateLoopback(raw string) (RedirectKind, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" || parsed.Opaque != "" || parsed.User != nil {
		return 0, redirectError("a loopback redirect URI is http://127.0.0.1/path or http://[::1]/path")
	}
	if parsed.Port() != "" || strings.HasSuffix(parsed.Host, ":") {
		return 0, redirectError("register a loopback redirect URI without a port; any port is accepted at sign-in")
	}
	kind := RedirectLoopback
	switch parsed.Host {
	case "127.0.0.1", "[::1]":
	case "localhost":
		kind = RedirectLocalhost
	default:
		return 0, hostRefused("only the loopback addresses 127.0.0.1 and [::1] are allowed for http; " +
			"other hosts are refused")
	}
	if !redirectPathPattern.MatchString(parsed.EscapedPath()) || parsed.EscapedPath() != parsed.Path {
		return 0, redirectError("the path must start with / and use only letters, digits and . _ ~ - /")
	}
	return kind, nil
}

var httpsRedirectHostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[1-9][0-9]{0,4})?$`)

// validateHTTPS admits one spelling of a hosted callback, because it is
// matched byte for byte and its origin is admitted by the MCP endpoint: a
// lower-case DNS name with a dot, no default port, no address literal.
func validateHTTPS(raw string) (RedirectKind, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" || parsed.User != nil || !httpsRedirectHostPattern.MatchString(parsed.Host) {
		return 0, redirectError("an https redirect URI is https://host/path with a lower-case host name and no user")
	}
	host := parsed.Hostname()
	if !strings.Contains(host, ".") || strings.Contains(host, "..") || net.ParseIP(host) != nil {
		return 0, redirectError("the host of an https redirect URI must be a full DNS name")
	}
	if port := parsed.Port(); port != "" {
		if number, convErr := strconv.Atoi(port); convErr != nil || number > 65535 || number == 443 {
			return 0, redirectError("the port of an https redirect URI must be valid and not the default 443")
		}
	}
	if !redirectPathPattern.MatchString(parsed.EscapedPath()) || parsed.EscapedPath() != parsed.Path {
		return 0, redirectError("the path must start with / and use only letters, digits and . _ ~ - /")
	}
	return RedirectHTTPS, nil
}

// HTTPSRedirectOrigin is the web origin of an https redirect URI, "" for any
// other URI.
func HTTPSRedirectOrigin(redirectURI string) string {
	if kind, err := classifyRedirectURI(redirectURI); err != nil || kind != RedirectHTTPS {
		return ""
	}
	parsed, err := url.Parse(redirectURI)
	if err != nil {
		return ""
	}
	return "https://" + parsed.Host
}

// RedirectMatches reports whether a redirect_uri presented at /authorize
// matches one registered URI: byte for byte for a private-use or an https
// URI; on scheme, host and path with any port (or none) for a loopback URI.
// The host is compared as spelled, so `localhost`, 127.0.0.1 and [::1] never
// match one another. A registered `localhost` URI matches only when
// allowLocalhost is set (the client's entry allows it). The token exchange
// does not call this: it compares the exact redirect_uri stored at authorize.
func RedirectMatches(registered, presented string, allowLocalhost bool) bool {
	kind, err := classifyRedirectURI(registered)
	if err != nil {
		return false
	}
	if kind == RedirectLocalhost && !allowLocalhost {
		return false
	}
	if kind != RedirectLoopback && kind != RedirectLocalhost {
		return registered == presented
	}
	if len(presented) > MaxRedirectURIBytes || strings.ContainsAny(presented, "?#%\\ ") {
		return false
	}
	parsed, err := url.Parse(presented)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.Opaque != "" ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return false
	}
	if port := parsed.Port(); port != "" {
		number, convErr := strconv.Atoi(port)
		if convErr != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port {
			return false
		}
	} else if strings.HasSuffix(parsed.Host, ":") {
		return false
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://"+host+parsed.EscapedPath() == registered
}

// MatchingRedirect returns the registered URI a presented one matches.
func MatchingRedirect(registered []string, presented string, allowLocalhost bool) (string, bool) {
	for _, candidate := range registered {
		if RedirectMatches(candidate, presented, allowLocalhost) {
			return candidate, true
		}
	}
	return "", false
}

// ValidRedirectURI reports whether presented is a return address this client
// may use: one of its registered URIs, as RedirectMatches compares them.
func (c Client) ValidRedirectURI(presented string) bool {
	_, ok := MatchingRedirect(c.RedirectURIs, presented, c.AllowLocalhostRedirect)
	return ok
}

// FormActionSource is the CSP `form-action` source that admits a redirect to
// this URI: `scheme:` for a private-use URI, its origin for an https URI, both loopback addresses on any port
// for a loopback URI, `localhost` on any port for a localhost URI. The consent POST answers with a 302 to the app, and
// browsers enforce form-action on the redirect.
func FormActionSource(redirectURI string) string {
	kind, err := classifyRedirectURI(redirectURIWithoutPort(redirectURI))
	if err != nil {
		return ""
	}
	if kind == RedirectHTTPS {
		return HTTPSRedirectOrigin(redirectURI)
	}
	if kind == RedirectLoopback {
		return "http://127.0.0.1:* http://[::1]:*"
	}
	if kind == RedirectLocalhost {
		return "http://localhost:*"
	}
	scheme, _, _ := strings.Cut(redirectURI, ":")
	return scheme + ":"
}

func redirectURIWithoutPort(uri string) string {
	if !strings.HasPrefix(uri, "http://") {
		return uri
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://" + host + parsed.EscapedPath()
}
