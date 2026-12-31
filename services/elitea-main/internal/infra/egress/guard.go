// Package egress is elitea-main's guard for outbound HTTP to a destination a
// tenant chose: webhook receivers, MCP servers and their OAuth endpoints, and
// GitHub Enterprise bases for Code workspaces. It is the one egress path future
// HTTP actions may use.
//
// # What it enforces
//
//   - Every connection re-resolves the host, refuses forbidden addresses, and
//     dials the checked IP literal, so DNS rebinding cannot swap the address
//     between the check and the connect (dialContext).
//   - Loopback and private-network addresses (RFC 1918, ULA, CGNAT,
//     benchmarking, site-local) are refused unless an operator allowlist entry
//     names that address: a CIDR entry permits its own block, an IP literal
//     that address, `localhost` loopback, each only on the entry's port when it
//     pins one (addrcheck.PrivatePermits). Unspecified, link-local, multicast, reserved,
//     IETF-protocol, discard, Teredo and cloud-metadata addresses are refused
//     whatever the allowlist says (addrcheck.Classify).
//   - IPv4 reached through an IPv6 form (IPv4-mapped, NAT64 64:ff9b::/96, 6to4)
//     is classified as the IPv4 address it reaches.
//   - The transport never uses a proxy, so the address checked is the address
//     dialled. It caps response headers at MaxResponseHeaderBytes and verifies
//     TLS against the URL host (net/http's default; the pinned IP literal is
//     only the TCP address).
//   - RoundTripper returns a transport only. A redirect is returned to the
//     caller, never followed: only http.Client follows redirects.
//
// # Allowlists are the outer bound
//
// The operator allowlists (ELITEA_WEBHOOK_EGRESS_ALLOWLIST,
// ELITEA_MCP_EGRESS_ALLOWLIST, ELITEA_MCP_OAUTH_EGRESS_ALLOWLIST, and the
// Code workspace host allowlist) use libs/go/egresslib's grammar. This guard
// asks one question of them: which private addresses does an entry name? An
// entry permits only its own range, never the other private classes, and
// never widens past the forbidden classes.
//
// The guard used to live in internal/api/webhook. It moved here so
// infrastructure adapters can use it without importing the api layer.
package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/addrcheck"
)

// ErrDestinationRefused is the sentinel every refusal wraps, so a caller can
// errors.Is it whichever reason fired. The text predates the move out of the
// webhook package and is kept because the webhook form shows it verbatim.
var ErrDestinationRefused = errors.New("webhook destination refused")

const (
	// dialTimeout bounds ONE literal-IP TCP connect. One resolution is bounded
	// by addrcheck.DNSLookupTimeout, at validation and at dial time.
	dialTimeout = addrcheck.DialTimeout

	// MaxResponseHeaderBytes bounds one response's header block. net/http's
	// default is 10 MiB, which lets a hostile destination make Main buffer
	// megabytes before any caller-side body limit applies.
	MaxResponseHeaderBytes = 64 << 10
	// MaxResolvedAddresses bounds one resolution. A larger answer is refused
	// rather than truncated, so the dial loop never walks an unbounded list.
	MaxResolvedAddresses = addrcheck.MaxResolvedAddresses
)

// Resolver is the seam the guard resolves host names through. Tests supply a
// fake so validation never depends on live DNS.
type Resolver = addrcheck.Resolver

// Guard is the SSRF gate for a tenant-chosen destination. It is safe for
// concurrent use and immutable after New.
type Guard struct {
	private   addrcheck.PermitSet
	resolver  Resolver
	httpsOnly bool
	// surface and observer report refusals (refusal.go).
	surface  Surface
	observer RefusalObserver
}

// Option configures a Guard built by New.
type Option func(*Guard)

// WithResolver replaces net.DefaultResolver. A nil resolver is ignored.
func WithResolver(resolver Resolver) Option {
	return func(g *Guard) {
		if resolver != nil {
			g.resolver = resolver
		}
	}
}

// RequireHTTPS refuses every http destination, in Validate and in every
// request sent through Transport or RoundTripper.
func RequireHTTPS() Option {
	return func(g *Guard) { g.httpsOnly = true }
}

// New builds a guard over an allowlist. A nil allowlist refuses every private
// destination.
func New(allowlist *egresslib.Allowlist, opts ...Option) *Guard {
	g := &Guard{resolver: net.DefaultResolver}
	for _, opt := range opts {
		opt(g)
	}
	g.private = privatePermits(allowlist)
	return g
}

// NewWithResolver is New with an injectable resolver, for tests that must not
// depend on live DNS.
func NewWithResolver(allowlist *egresslib.Allowlist, resolver Resolver) *Guard {
	return New(allowlist, WithResolver(resolver))
}

// ParseAllowlist reads egresslib's grammar: hosts, `*.` wildcards and CIDR
// blocks. An empty list refuses every private destination.
func ParseAllowlist(raw []string) (*egresslib.Allowlist, error) {
	return egresslib.Parse(raw)
}

// Validate checks a destination URL before it is stored or used. It applies
// the same filter as dialContext, so a URL it accepts is, at the moment it
// was checked, one dialContext would also accept. DNS can change afterwards,
// which is why dialContext checks again: this is the clear-400 UX, not the
// enforcement boundary.
func (g *Guard) Validate(ctx context.Context, rawURL string) error {
	u, host, err := parseDestinationURL(rawURL)
	if err != nil {
		g.observe(ctx, addrcheck.VerdictBadTarget, "", "")
		return err
	}
	if err := g.checkScheme(u.Scheme); err != nil {
		g.observe(ctx, addrcheck.VerdictSchemeNotAllowed, host, destinationPort(u))
		return err
	}
	port := destinationPort(u)
	ips, err := g.resolveHost(ctx, host)
	if err != nil {
		g.observe(ctx, resolveVerdict(err), host, port)
		return fmt.Errorf("%w: could not resolve %q: %v", ErrDestinationRefused, host, err)
	}
	if len(g.permittedIPs(ips, port)) == 0 {
		g.observe(ctx, g.addressVerdict(ips), host, port)
		return notPermitted(host, ips)
	}
	return nil
}

// destinationPort is the port a request to u dials: the explicit port, or the
// scheme's default. A port-pinned allowlist entry is compared against it.
func destinationPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if strings.EqualFold(u.Scheme, "http") {
		return "80"
	}
	return "443"
}

// Transport returns an *http.Transport that dials only through dialContext,
// never uses a proxy, caps response headers, and enforces the scheme policy.
// An *http.Transport never follows redirects; an http.Client wrapped around
// it does, so such a client must set its own CheckRedirect (each hop still
// dials through the guard).
func (g *Guard) Transport() *http.Transport {
	var t *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		t = base.Clone()
	} else {
		// Another package wrapped DefaultTransport; start from net/http's
		// documented defaults instead of panicking.
		t = &http.Transport{
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}
	t.Proxy = nil
	if g.httpsOnly {
		// net/http asks Proxy about every request before dialling, so this
		// is where the transport sees the scheme. It never returns a proxy.
		t.Proxy = func(req *http.Request) (*url.URL, error) {
			err := g.checkScheme(req.URL.Scheme)
			if err != nil {
				g.observe(req.Context(), addrcheck.VerdictSchemeNotAllowed, req.URL.Hostname(), destinationPort(req.URL))
			}
			return nil, err
		}
	}
	t.DialContext = g.dialContext
	t.DialTLSContext = nil
	t.MaxResponseHeaderBytes = MaxResponseHeaderBytes
	// net/http keeps 2 idle connections per host unless told otherwise.
	t.MaxIdleConnsPerHost = int(idlePerHost.Load())
	return t
}

// RoundTripper returns the guarded transport as an http.RoundTripper. It is
// the constructor for any new egress path: a RoundTripper cannot follow a
// redirect, so a 3xx is returned to the caller and its Location is never
// dialled.
func (g *Guard) RoundTripper() http.RoundTripper {
	return g.Transport()
}

// DialContext is dialContext for a caller that builds its own transport, such
// as the MCP authorization proxies (eliteacore/mcp_oauth_egress.go), which
// keep their configured trust bundle and replace only the dialer.
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return g.dialContext(ctx, network, addr)
}

// dialContext is the enforcement boundary: it runs once per TCP connection.
// It resolves the host itself, filters the answers, and dials the checked IP
// literal, so net/http never resolves the name again after the check (the
// DNS-rebinding bypass). TLS still verifies the URL's host name: net/http
// sets ServerName from the request, not from the address dialled.
func (g *Guard) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		g.observe(ctx, addrcheck.VerdictBadTarget, "", "")
		return nil, fmt.Errorf("%w: network %q is not tcp", ErrDestinationRefused, network)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		g.observe(ctx, addrcheck.VerdictBadTarget, "", "")
		return nil, fmt.Errorf("%w: %v", ErrDestinationRefused, err)
	}
	ips, err := g.resolveHost(ctx, host)
	if err != nil {
		g.observe(ctx, resolveVerdict(err), host, port)
		return nil, fmt.Errorf("%w: could not resolve %q: %v", ErrDestinationRefused, host, err)
	}
	allowed := g.permittedIPs(ips, port)
	if len(allowed) == 0 {
		g.observe(ctx, g.addressVerdict(ips), host, port)
		return nil, notPermitted(host, ips)
	}

	return addrcheck.DialFirst(ctx, &net.Dialer{Timeout: dialTimeout}, network, allowed, port)
}

// RefusedAddress is one resolved address of a refused destination, for an
// operator log. Class is addrcheck.Private for an address that an allowlist
// entry naming it (or its block) would permit, and addrcheck.Forbidden for an
// address that is never dialled, whatever the allowlist says.
type RefusedAddress struct {
	IP    net.IP
	Class addrcheck.Class
}

// AddressRefusedError is the refusal of a host whose every resolved address
// the guard refuses. It wraps ErrDestinationRefused, and its text is the one
// the guard has always returned (no address in it). Addresses is resolver
// output: a caller may log it for an operator, but must not show it to the
// tenant who named the host, or the guard becomes a DNS oracle for internal
// names.
type AddressRefusedError struct {
	Host      string
	Addresses []RefusedAddress
}

func (e *AddressRefusedError) Error() string {
	return fmt.Sprintf(
		"%v: %q does not resolve to a permitted destination "+
			"(loopback, private-network, link-local, multicast and reserved addresses are refused)",
		ErrDestinationRefused, e.Host)
}

func (e *AddressRefusedError) Unwrap() error { return ErrDestinationRefused }

// Allowlistable reports whether an allowlist entry could permit at least one
// of the refused addresses: true when one is of the Private class, false when
// every one is Forbidden.
func (e *AddressRefusedError) Allowlistable() bool {
	for _, a := range e.Addresses {
		if a.Class == addrcheck.Private {
			return true
		}
	}
	return false
}

func notPermitted(host string, ips []net.IP) error {
	addresses := make([]RefusedAddress, 0, len(ips))
	for _, ip := range ips {
		addresses = append(addresses, RefusedAddress{IP: ip, Class: classify(ip)})
	}
	return &AddressRefusedError{Host: host, Addresses: addresses}
}

// permittedIPs is the ONE filter Validate and dialContext both apply. It keeps
// public addresses, and a private one only when an allowlist entry names it
// (on this port, when the entry pins one). Forbidden addresses are never kept
// (addrcheck.Filter).
func (g *Guard) permittedIPs(ips []net.IP, port string) []net.IP {
	return addrcheck.Filter(ips, port, g.private)
}

// resolveHost resolves host to at most MaxResolvedAddresses addresses. An IP
// literal resolves to itself. "localhost" is pinned to 127.0.0.1 so a hosts
// file cannot make it mean something else. Zoned answers are dropped
// (addrcheck.Resolve).
func (g *Guard) resolveHost(ctx context.Context, host string) ([]net.IP, error) {
	return addrcheck.Resolve(ctx, g.resolver, host)
}

func (g *Guard) checkScheme(scheme string) error {
	switch strings.ToLower(scheme) {
	case "https":
		return nil
	case "http":
		if g.httpsOnly {
			return fmt.Errorf("%w: this destination must use https", ErrDestinationRefused)
		}
		return nil
	default:
		return fmt.Errorf("%w: scheme %q is not http or https", ErrDestinationRefused, scheme)
	}
}

// parseDestinationURL validates the syntactic shape a destination must have,
// independent of where it resolves: a non-empty URL with a host. Validate
// checks the scheme against the guard's policy.
func parseDestinationURL(raw string) (*url.URL, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "", fmt.Errorf("%w: the destination URL is empty", ErrDestinationRefused)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		// Never echo the input: it may carry userinfo or a token, and
		// refusals are logged and stored.
		return nil, "", fmt.Errorf("%w: the destination is not a valid URL", ErrDestinationRefused)
	}
	host := u.Hostname()
	if host == "" {
		return nil, "", fmt.Errorf("%w: the destination URL has no host", ErrDestinationRefused)
	}
	return u, host, nil
}
