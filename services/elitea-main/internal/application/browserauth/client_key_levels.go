package browserauth

import (
	"net/netip"
	"strings"
)

// Client key levels (ADR-0058 decision 4, "Hierarchical client keys", story
// E0.6b, issue #2630).
//
// The client key of a pre-authentication signal is kept at two levels: the
// key AttemptClientKey gives (the address for IPv4, the /64 for IPv6) and
// the prefix above it (the /24 for IPv4, the /48 for IPv6). A client that
// rotates addresses inside a /24, or /64s inside a /48 (65 536 of them), is
// many keys at the lower level and one at the upper level, so the security
// signal aggregation and row caps apply at both.
//
// The prefixes are computed with net/netip, never by slicing strings.

// Prefix lengths of the upper client key level.
const (
	ipv4ClientPrefixUpperBits = 24
	ipv6ClientPrefixUpperBits = 48
)

// ClientKeys is a client key at its two levels.
type ClientKeys struct {
	// Key is AttemptClientKey's key: the address for IPv4, the /64 for IPv6.
	Key string
	// Prefix is the level above: the /24 for IPv4, the /48 for IPv6.
	Prefix string
}

// ClientKeyLevels answers both levels of a resolved client address. An
// IPv4-mapped IPv6 address keys as the IPv4 address it is, at both levels.
func ClientKeyLevels(address netip.Addr) ClientKeys {
	key, upper := addressLevels(address)
	return ClientKeys{Key: ClientKeyString(key), Prefix: ClientKeyString(upper)}
}

// ClientKeyLevelsOf answers both levels of a client key already in text
// form (ParseClientKey). ok is false for anything ParseClientKey refuses:
// the caller then keys nothing at the upper level.
func ClientKeyLevelsOf(clientKey string) (ClientKeys, bool) {
	key, upper, ok := ParseClientKey(clientKey)
	if !ok {
		return ClientKeys{}, false
	}
	return ClientKeys{Key: ClientKeyString(key), Prefix: ClientKeyString(upper)}, true
}

// ParseClientKey reads a client key in text form as its two levels, as
// masked prefixes, without allocating: an address (IPv4, IPv4-mapped IPv6,
// or IPv6, which keys as its /64), or a prefix (an IPv4 prefix of at least
// 24 bits, an IPv6 prefix of at least 48 bits). A prefix longer than the
// key's own length keys as the key (the address, the /64); one between the
// two levels is its own key. ok is false for anything else, a zone
// included.
func ParseClientKey(clientKey string) (key, upper netip.Prefix, ok bool) {
	if clientKey == "" || clientKey != strings.TrimSpace(clientKey) {
		return netip.Prefix{}, netip.Prefix{}, false
	}
	if !strings.Contains(clientKey, "/") {
		address, err := netip.ParseAddr(clientKey)
		if err != nil || address.Zone() != "" {
			return netip.Prefix{}, netip.Prefix{}, false
		}
		key, upper = addressLevels(address)
		return key, upper, true
	}
	prefix, err := netip.ParsePrefix(clientKey)
	if err != nil {
		return netip.Prefix{}, netip.Prefix{}, false
	}
	address, bits := prefix.Addr(), prefix.Bits()
	if address.Is4In6() {
		// ::ffff:a.b.c.d/n is the IPv4 prefix /(n-96).
		address, bits = address.Unmap(), bits-96
	}
	key, upper = addressLevels(address)
	lowest := ipv4ClientPrefixUpperBits
	if address.Is6() {
		lowest = ipv6ClientPrefixUpperBits
	}
	if bits < lowest {
		return netip.Prefix{}, netip.Prefix{}, false
	}
	if bits < key.Bits() {
		// Between the levels: the prefix itself is the key.
		key, _ = address.Prefix(bits)
	}
	return key, upper, true
}

// ClientKeyString is the text form of a key level: the address of an IPv4
// /32, else the masked prefix.
func ClientKeyString(p netip.Prefix) string {
	if p.Addr().Is4() && p.Bits() == 32 {
		return p.Addr().String()
	}
	return p.String()
}

// addressLevels is the key (the /32 of IPv4, the /64 of IPv6) and the
// upper level (the /24, the /48) of an address, unmapped and without zone.
func addressLevels(address netip.Addr) (key, upper netip.Prefix) {
	address = address.Unmap().WithZone("")
	if address.Is4() {
		key, _ = address.Prefix(32)
		upper, _ = address.Prefix(ipv4ClientPrefixUpperBits)
		return key, upper
	}
	key, _ = address.Prefix(ipv6ClientPrefixBits)
	upper, _ = address.Prefix(ipv6ClientPrefixUpperBits)
	return key, upper
}
