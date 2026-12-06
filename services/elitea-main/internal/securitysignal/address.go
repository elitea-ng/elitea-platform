package securitysignal

// Address truncation (ADR-0058 decision 7, story E7.4, issue 2432).
//
// An access.* signal keeps its clear client key in the ledger's side
// column: the address for IPv4 and the /64 for IPv6 at ingest
// (browserauth.AttemptClientKey), or the /24 or /48 of a
// pre-authentication aggregate (preauth.go). The address sweeper
// (address_sweep.go) truncates it to the /24 or the /48 after the longest
// rule window; an export truncates it to the same prefixes unless the
// platform administrator switched full addresses on.
//
// Truncation is data minimisation, not anonymisation: a /48 may be one
// organisation, and a truncated address is still personal data.

import (
	"net/netip"
	"strings"
)

// The prefixes an address is truncated to.
const (
	TruncatedIPv4Bits = 24
	TruncatedIPv6Bits = 48
)

// TruncatedClientKey answers the truncated form of a client key: the /24 of
// an IPv4 address or prefix and the /48 of an IPv6 address or prefix, in
// the canonical text form (192.0.2.0/24, 2001:db8:1::/48). An IPv4-mapped
// IPv6 address is unmapped first. It answers false for a key that is not
// an address or a prefix, and for a prefix shorter than the target (it
// could only be written by widening it): the caller drops such a key, so
// truncation never widens data and always ends in the canonical form.
func TruncatedClientKey(clientKey string) (string, bool) {
	prefix, ok := parseClientKey(clientKey)
	if !ok {
		return "", false
	}
	bits := TruncatedIPv6Bits
	if prefix.Addr().Is4() {
		bits = TruncatedIPv4Bits
	}
	if prefix.Bits() < bits {
		return "", false
	}
	truncated, err := prefix.Addr().Prefix(bits)
	if err != nil {
		return "", false
	}
	return truncated.String(), true
}

// IsTruncatedClientKey reports whether a client key is already in the
// truncated canonical form, so the sweeper leaves it alone.
func IsTruncatedClientKey(clientKey string) bool {
	got, ok := TruncatedClientKey(clientKey)
	return ok && got == clientKey
}

// ExportedAddress is the address an export carries for a client key: the
// truncated form (TruncatedClientKey), or, when full is true, the key as
// the ledger holds it, in its canonical text form (an address, or the /64,
// /24 or /48 the ledger keeps). An unparsable key gives "".
func ExportedAddress(clientKey string, full bool) string {
	if !full {
		got, _ := TruncatedClientKey(clientKey)
		return got
	}
	prefix, ok := parseClientKey(clientKey)
	if !ok {
		return ""
	}
	if prefix.IsSingleIP() {
		return prefix.Addr().String()
	}
	return prefix.String()
}

// ExportClientAddress is the address the export of one signal carries:
// ExportedAddress of its clear client key for an access.* signal, and ""
// for every other type, whatever the ledger holds. The export path sets
// auditexport.Signal.ClientAddress from it; full is the security_signals
// section's address_truncation == "full".
func ExportClientAddress(signalType, clientKey string, full bool) string {
	if !keepsClearClientKey(signalType) || clientKey == "" {
		return ""
	}
	return ExportedAddress(clientKey, full)
}

// parseClientKey reads an address (as a single-address prefix) or a
// prefix, unmapping an IPv4-mapped IPv6 address and masking the host bits.
// A zone is refused.
func parseClientKey(clientKey string) (netip.Prefix, bool) {
	key := strings.TrimSpace(clientKey)
	if key == "" || key != clientKey {
		return netip.Prefix{}, false
	}
	if strings.Contains(key, "/") {
		p, err := netip.ParsePrefix(key)
		if err != nil || p.Addr().Zone() != "" {
			return netip.Prefix{}, false
		}
		addr, bits := p.Addr(), p.Bits()
		if addr.Is4In6() {
			if bits < 96 {
				return netip.Prefix{}, false
			}
			addr, bits = addr.Unmap(), bits-96
		}
		out, err := addr.Prefix(bits)
		if err != nil {
			return netip.Prefix{}, false
		}
		return out, true
	}
	addr, err := netip.ParseAddr(key)
	if err != nil || addr.Zone() != "" {
		return netip.Prefix{}, false
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), true
}
