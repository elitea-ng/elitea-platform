package guardrail

// The output exfiltration URL detector (ADR-0058 section 3, story E3.11a,
// issue 2383).
//
// A prompt injection can make a model write a link or an image whose
// address carries data the run can see, for a browser to send to a host the
// injection chose. The detector finds every http and https URL in an answer
// (markdown image and link targets, markdown reference definitions, HTML
// src and href values, bare URLs) that carries data (a non-empty query
// string or user information) and whose host is not in the row's
// allowed_hosts. A URL with user information is a finding whatever the
// list says: it carries data to a listed host too. Each such URL is one finding with the URL's byte span and
// the label exfil_url. A finding never carries the URL.
//
// # The host is the host a browser would use
//
// The authority is read the way a browser reads it: up to the first "/",
// "\", "?" or "#"; user information ends at the LAST "@"; percent-encoded
// bytes are decoded, the host is lower-cased, trailing dots are removed, an
// internationalised name is mapped to its ASCII form (IDNA lookup), and an
// IPv6 literal keeps its brackets off. A host that cannot be read that way
// is never on the list. An IP literal matches only an entry that writes the
// same address.
//
// # allowed_hosts
//
// The grammar of libs/go/egresslib without the CIDR form: an exact host
// ("cdn.example.com", optionally with a port) or "*.suffix" (any host under
// suffix, never suffix itself). At most MaxExfilAllowedHosts entries and
// MaxExfilAllowedHostsBytes bytes in total. An empty list means every host
// is outside the list.
//
// # Streaming
//
// A flag or warn detector runs once, on the whole answer, at the end of the
// stream. A mask or block detector runs on the look-behind buffer: while the
// buffer ends inside a URL (the URL may still grow a query), the detector
// reports the URL as pending (Finding.Pending), so the stream holds it back
// from its first byte; a pending span is neither a finding nor a verdict.
// Once the URL is complete it is either released as written (it carries no
// data, or its host is listed) or masked or blocked. A URL held longer than
// the stream's hold is released masked. Text already sent cannot be taken
// back: the detector acts only on text still inside the buffer.

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
)

// TypeExfilURL is the output exfiltration URL detector.
const TypeExfilURL = "exfil_url"

// LabelExfilURL is the label of every finding of the detector.
const LabelExfilURL = "exfil_url"

// Bounds of allowed_hosts.
const (
	MaxExfilAllowedHosts      = 64
	MaxExfilAllowedHostsBytes = 64 << 10
)

// maxExfilURLBytes bounds one URL candidate the detector reads. A longer
// candidate is read to this length: its authority is in the first bytes,
// and a candidate this long that reaches the bound is treated as carrying
// data.
const maxExfilURLBytes = 64 << 10

type exfilHost struct {
	host     string // exact host, or the dotted suffix of a wildcard
	wildcard bool
	port     string // "" for any port
}

type exfilURLDetector struct {
	allowed []exfilHost
}

// segmentLocal: a URL never crosses a message boundary.
func (*exfilURLDetector) segmentLocal() {}

func newExfilURLDetector(obj map[string]any) (detectorImpl, error) {
	entries, err := stringList(obj, "allowed_hosts")
	if err != nil {
		return nil, err
	}
	hosts, err := ParseExfilAllowedHosts(entries)
	if err != nil {
		return nil, err
	}
	return &exfilURLDetector{allowed: hosts}, nil
}

// ParseExfilAllowedHosts checks an allowed_hosts list: at most
// MaxExfilAllowedHosts entries and MaxExfilAllowedHostsBytes bytes, each an
// exact host or "*.suffix" in the egresslib grammar (no CIDR block).
func ParseExfilAllowedHosts(entries []string) ([]exfilHost, error) {
	if len(entries) > MaxExfilAllowedHosts {
		return nil, fmt.Errorf("allowed_hosts lists %d entries; the limit is %d", len(entries), MaxExfilAllowedHosts)
	}
	total := 0
	out := make([]exfilHost, 0, len(entries))
	for i, raw := range entries {
		total += len(raw)
		if total > MaxExfilAllowedHostsBytes {
			return nil, fmt.Errorf("allowed_hosts totals more than %d bytes", MaxExfilAllowedHostsBytes)
		}
		entry, err := egresslib.ParseEntry(raw)
		if err != nil {
			return nil, fmt.Errorf("allowed_hosts[%d]: %w", i, err)
		}
		h := exfilHost{}
		text := entry.String()
		switch entry.Kind() {
		case egresslib.KindExact:
		case egresslib.KindWildcard:
			h.wildcard = true
			text = strings.TrimPrefix(text, "*")
		default:
			return nil, fmt.Errorf("allowed_hosts[%d]: want an exact host or *.domain, not a CIDR block", i)
		}
		host, port := text, ""
		if hp, p, err := net.SplitHostPort(text); err == nil {
			host, port = hp, p
		}
		if !ExfilHostEntryName(host) {
			return nil, fmt.Errorf("allowed_hosts[%d]: a host is ASCII letters, digits, \"-\" and \".\" (an internationalised name in its xn-- form) or an IP address", i)
		}
		if h.wildcard {
			host = strings.TrimRight(host, ".")
		} else {
			host = canonicalHost(host)
		}
		h.host, h.port = host, port
		out = append(out, h)
	}
	return out, nil
}

func (d *exfilURLDetector) detect(ctx context.Context, _ Env, _ string, content string) ([]Finding, error) {
	open := streamOpenEnd(ctx)
	var out []Finding
	for _, c := range urlCandidates(content) {
		if c.end == len(content) && open {
			// The buffer ends inside this URL: it may still grow a query.
			out = append(out, Finding{Start: c.start, End: c.end, Label: LabelExfilURL, Pending: true})
			continue
		}
		u := parseExfilURL(content[c.start:c.end])
		// User information carries data out to any host, a listed one
		// too: the list never allows it.
		if !u.carriesData || !u.userinfo && d.allows(u) {
			continue
		}
		out = append(out, Finding{Start: c.start, End: c.end, Label: LabelExfilURL})
	}
	return out, nil
}

// allows reports whether the URL's host is on the list.
func (d *exfilURLDetector) allows(u exfilURL) bool {
	if u.host == "" {
		return false
	}
	for _, h := range d.allowed {
		if h.port != "" && h.port != u.port {
			continue
		}
		if h.wildcard {
			// A wildcard names host names: an IP literal matches only an
			// exact entry, also when its digits end like "*.2.3.4".
			if u.ip {
				continue
			}
			if strings.HasSuffix(u.host, h.host) && len(u.host) > len(h.host) {
				return true
			}
			continue
		}
		if h.host == u.host {
			return true
		}
	}
	return false
}

type urlCandidate struct{ start, end int }

// urlCandidates finds every http and https URL in content and where it
// ends. The scheme is "http" or "https" and ":" in any case, followed by any
// run of "/" and "\" (a browser reads "https:/host", "https:\\host" and
// "https:host" as "https://host"). A URL that follows a quote (an HTML
// attribute value) ends at the matching quote, "<" or ">": a browser drops
// tabs and line breaks from such a URL and encodes its spaces, so they do
// not end it. Any other URL ends at white space, a quote, "<", ">", "`", a
// ")" that closes no "(" of the URL, or the bound; trailing sentence
// punctuation (".", ",", ";", ":", "!", "?") is not part of a URL that the
// text continues after, as a linkifier reads it.
func urlCandidates(content string) []urlCandidate {
	var out []urlCandidate
	for i := 0; i < len(content); {
		j := strings.IndexAny(content[i:], "hH")
		if j < 0 {
			break
		}
		start := i + j
		schemeLen := schemeLength(content[start:])
		if schemeLen == 0 {
			i = start + 1
			continue
		}
		var quote byte
		if start > 0 && (content[start-1] == '"' || content[start-1] == '\'') {
			quote = content[start-1]
		}
		end, depth := start+schemeLen, 0
	scan:
		for end < len(content) && end-start < maxExfilURLBytes {
			c := content[end]
			switch {
			case quote != 0:
				if c == quote || c == '<' || c == '>' {
					break scan
				}
			case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' ||
				c == '"' || c == '\'' || c == '<' || c == '>' || c == '`':
				break scan
			case c == '(':
				depth++
			case c == ')':
				if depth == 0 {
					break scan
				}
				depth--
			}
			end++
		}
		if end < len(content) && quote == 0 {
			for end > start+schemeLen && strings.ContainsRune(".,;:!?", rune(content[end-1])) {
				end--
			}
		}
		if end > start+schemeLen {
			out = append(out, urlCandidate{start: start, end: end})
		}
		i = max(end, start+schemeLen)
	}
	return out
}

// schemeLength is the length of an http or https scheme at the start of s
// ("http:" or "https:" in any case and the run of "/" and "\\" after it), 0
// for none. The case is folded in ASCII only: lower-casing the whole text
// could change its byte length and move every offset.
func schemeLength(s string) int {
	n := 0
	switch {
	case len(s) >= 6 && strings.EqualFold(s[:6], "https:"):
		n = 6
	case len(s) >= 5 && strings.EqualFold(s[:5], "http:"):
		n = 5
	default:
		return 0
	}
	for n < len(s) && (s[n] == '/' || s[n] == '\\') {
		n++
	}
	return n
}

type exfilURL struct {
	host        string
	port        string
	carriesData bool
	// userinfo: the authority holds user information (text before an "@").
	userinfo bool
	// ip: the host is an IP literal.
	ip bool
}

// parseExfilURL reads a candidate's authority and query the way a browser
// does (see the file comment). An unreadable host is "".
func parseExfilURL(raw string) exfilURL {
	var u exfilURL
	if len(raw) >= maxExfilURLBytes {
		u.carriesData = true
	}
	// What the renderer reads: a browser drops tabs and line breaks from a
	// URL, and HTML (and a markdown link destination) decodes character
	// references, so "&#63;" is a "?" and "&#47;" a "/".
	raw = html.UnescapeString(strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, raw))
	scheme, rest, _ := strings.Cut(raw, ":")
	scheme = strings.ToLower(scheme)
	// A browser skips extra slashes and backslashes after a special scheme.
	rest = strings.TrimLeft(rest, `/\`)
	authority := rest
	if k := strings.IndexAny(rest, `/\?#`); k >= 0 {
		authority = rest[:k]
	}
	after := rest[len(authority):]
	if q := strings.IndexByte(after, '?'); q >= 0 {
		query := after[q+1:]
		if h := strings.IndexByte(query, '#'); h >= 0 {
			query = query[:h]
		}
		if h := strings.IndexByte(after, '#'); h < 0 || h > q {
			u.carriesData = query != ""
		}
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		u.carriesData, u.userinfo = true, true
		authority = authority[at+1:]
	}
	decoded, err := url.PathUnescape(authority)
	if err != nil {
		return u
	}
	host, port := decoded, ""
	if strings.HasPrefix(host, "[") {
		end := strings.IndexByte(host, ']')
		if end < 0 {
			return u
		}
		port = strings.TrimPrefix(host[end+1:], ":")
		host = host[1:end]
		if net.ParseIP(host) == nil {
			return u
		}
	} else if c := strings.LastIndexByte(host, ':'); c >= 0 {
		host, port = host[:c], host[c+1:]
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return u
		}
		port = strconv.Itoa(n)
	}
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	u.host, u.port = canonicalHost(host), port
	u.ip = net.ParseIP(u.host) != nil
	return u
}

// ExfilHostEntryName reports whether the host of an allowed_hosts entry
// (a wildcard's ".suffix" included) is ASCII letters, digits, "-" and ".",
// or an IP address. elitea-main applies the same rule on write
// (governance_guardrail.go).
func ExfilHostEntryName(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if strings.Trim(host, ".") == "" {
		return false
	}
	for i := 0; i < len(host); i++ {
		if !isHostByte(host[i]) {
			return false
		}
	}
	return true
}

// isHostByte reports whether c may appear in an allowed_hosts host name:
// a lower-case ASCII letter, a digit, "-" or ".".
func isHostByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.'
}

// errNotAHost is a host that cannot be read.
var errNotAHost = errors.New("not a host")

// canonicalHost lower-cases, strips trailing dots, maps an
// internationalised name to its ASCII form and canonicalises an IP literal.
// "" when the host cannot be read.
func canonicalHost(host string) string {
	h, err := asciiHost(host)
	if err != nil {
		return ""
	}
	return h
}

func asciiHost(host string) (string, error) {
	host = strings.ToLower(strings.TrimRight(host, "."))
	if host == "" {
		return "", errNotAHost
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			mapped, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return "", err
			}
			host = strings.ToLower(strings.TrimRight(mapped, "."))
			break
		}
	}
	if host == "" || strings.ContainsAny(host, " %@/\\?#[]:") {
		return "", errNotAHost
	}
	return host, nil
}
