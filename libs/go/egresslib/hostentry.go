package egresslib

import (
	"errors"
	"net"
	"strings"
)

// ParseHostEntry parses one entry of a HOST list: the grammar above without
// a CIDR block, whose host is ASCII letters, digits, "-" and "." (an
// internationalised name in its xn-- form) or an IP address.
//
// Two lists use it: the allowed_hosts of the gateway's exfil_url detector
// (elitea-main checks them on write, the gateway parses them the same way)
// and the platform's markdown image host list that the clients read. Both
// are matched against the host of a URL, not dialled, so a CIDR block
// (which names addresses, never names) has no meaning there. A matcher of
// either list holds the rule of KindWildcard: "*.example.com" matches host
// names under example.com, never example.com itself and never an IP literal.
func ParseHostEntry(raw string) (Entry, error) {
	entry, err := ParseEntry(raw)
	if err != nil {
		return Entry{}, err
	}
	switch entry.Kind() {
	case KindExact:
	case KindWildcard:
		// ParseEntry strips the trailing dot of an exact host only; a
		// wildcard keeps it ("*.example.com."), and no URL host a client
		// compares ends in a dot. Normalise it the same way.
		if trimmed := strings.TrimRight(entry.host, "."); trimmed != entry.host {
			entry = Entry{kind: KindWildcard, text: joinPort("*"+trimmed, entry.port), host: trimmed, port: entry.port}
		}
	default:
		return Entry{}, errors.New("want an exact host or *.domain, not a CIDR block")
	}
	host := entry.host
	if host == "." || !HostEntryName(host) {
		return Entry{}, errors.New(`a host is ASCII letters, digits, "-" and "." (an internationalised name in its xn-- form) or an IP address`)
	}
	return entry, nil
}

// Covers reports whether every URL host this host-list entry matches is
// also matched by e: a list that gains other is no wider for it. An exact
// host covers itself; "*.example.com" covers the names under example.com
// (never an IP literal) and every narrower wildcard; an entry with a port
// covers only entries with that port, one without a port covers any port.
// A CIDR entry covers nothing (a host list has none).
func (e Entry) Covers(other Entry) bool {
	if e.port != "" && e.port != other.port {
		return false
	}
	switch e.kind {
	case KindExact:
		return other.kind == KindExact && other.host == e.host
	case KindWildcard:
		switch other.kind {
		case KindExact:
			return len(other.host) > len(e.host) && strings.HasSuffix(other.host, e.host) &&
				net.ParseIP(other.host) == nil
		case KindWildcard:
			return strings.HasSuffix(other.host, e.host)
		}
	}
	return false
}

// HostEntryName reports whether the host of a host-list entry (a wildcard's
// ".suffix" included) is lower-case ASCII letters, digits, "-" and ".", or an
// IP address. It is the gateway's ExfilHostEntryName (exfil_url.go).
func HostEntryName(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if strings.Trim(host, ".") == "" {
		return false
	}
	for i := 0; i < len(host); i++ {
		if !isHostEntryByte(host[i]) {
			return false
		}
	}
	return true
}

// isHostEntryByte reports whether c may appear in a host-list host name: a
// lower-case ASCII letter, a digit, "-" or ".".
func isHostEntryByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.'
}
