package mcpregistry

import (
	"net"
	"net/url"
	"strings"
)

// OriginsChanged reports whether any of the three URLs a client secret
// can be sent through moves to another origin (scheme and host, port
// included). A path change on the same origin is not a new destination.
func OriginsChanged(existing PrebuiltServer, serverURL, baseURL, tokenURL string) bool {
	return Origin(existing.ServerURL) != Origin(serverURL) ||
		Origin(existing.BaseURL) != Origin(baseURL) ||
		Origin(existing.TokenURL) != Origin(tokenURL)
}

// Origin is the scheme, host and port of a URL, normalised: lower-case,
// no trailing dot on the host, and the scheme's default port written out, so
// `https://a.example` and `https://A.example.:443` are one origin. A value
// that does not parse to one (a template whose host is a placeholder, say) is
// compared whole, so any edit to it counts as a move: the conservative answer
// when the destination cannot be read.
func Origin(raw string) string {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Hostname() == "" {
		return "raw:" + trimmed
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	port := parsed.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}
