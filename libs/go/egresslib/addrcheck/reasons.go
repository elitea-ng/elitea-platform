package addrcheck

// The refusal verdicts of the Go guard and their egress proxy reasons
// (ADR-0058 E3.4, issue 2372).
//
// A refusal a Go egress boundary makes becomes an egress.host_refused
// security signal (E3.5a, issue 2373) whose reason label is one reason of
// the egress proxy (services/elitea-egress-proxy/internal/proxy/metrics.go),
// the same vocabulary the Rust guard uses. The table is pinned to the shared
// contract libs/proto/contracts/egress-refusal-reasons-v1.json, which the
// Rust guard's test reads too: TestRefusalVerdictsMatchTheSharedTable fails
// on a verdict the table does not map, or maps to another reason.

// Verdict is one refusal verdict of the Go guard.
type Verdict string

// The verdicts.
const (
	// VerdictForbidden is an address of class Forbidden.
	VerdictForbidden Verdict = "class_forbidden"
	// VerdictPrivate is an address of class Private the caller does not
	// permit.
	VerdictPrivate Verdict = "class_private"
	// VerdictResolveFailed is a lookup that failed or answered nothing.
	VerdictResolveFailed Verdict = "resolve_failed"
	// VerdictTooManyAddresses is an answer over MaxResolvedAddresses.
	VerdictTooManyAddresses Verdict = "too_many_addresses"
	// VerdictHostNotAllowed is a host no allowlist entry names.
	VerdictHostNotAllowed Verdict = "host_not_allowed"
	// VerdictIPLiteralNotAllowed is an IP literal no entry names.
	VerdictIPLiteralNotAllowed Verdict = "ip_literal_not_allowed"
	// VerdictPortNotAllowed is a host an entry names on another port.
	VerdictPortNotAllowed Verdict = "port_not_allowed"
	// VerdictSchemeNotAllowed is a URL scheme the boundary does not dial.
	VerdictSchemeNotAllowed Verdict = "scheme_not_allowed"
	// VerdictBadTarget is a target without a host or a port.
	VerdictBadTarget Verdict = "bad_target"
)

// The proxy reasons the verdicts map to (a subset of the proxy's set).
const (
	reasonAddressNotPublic    = "address-not-public"
	reasonResolveFailed       = "resolve-failed"
	reasonHostNotAllowed      = "host-not-allowed"
	reasonIPLiteralNotAllowed = "ip-literal-not-allowed"
	reasonPortNotAllowed      = "port-not-allowed"
	reasonBadTarget           = "bad-target"
)

// AllVerdicts is every verdict, in a fixed order.
var AllVerdicts = []Verdict{
	VerdictForbidden, VerdictPrivate, VerdictResolveFailed, VerdictTooManyAddresses,
	VerdictHostNotAllowed, VerdictIPLiteralNotAllowed, VerdictPortNotAllowed,
	VerdictSchemeNotAllowed, VerdictBadTarget,
}

// Reason is the egress proxy reason of v; "" for a value that is not a
// verdict.
func (v Verdict) Reason() string {
	switch v {
	case VerdictForbidden, VerdictPrivate:
		return reasonAddressNotPublic
	case VerdictResolveFailed, VerdictTooManyAddresses:
		return reasonResolveFailed
	case VerdictHostNotAllowed:
		return reasonHostNotAllowed
	case VerdictIPLiteralNotAllowed:
		return reasonIPLiteralNotAllowed
	case VerdictPortNotAllowed:
		return reasonPortNotAllowed
	case VerdictSchemeNotAllowed, VerdictBadTarget:
		return reasonBadTarget
	default:
		return ""
	}
}

// SignalLabel is the reason label of an egress.host_refused signal,
// "reason:<proxy reason>"; "" for a value that is not a verdict.
func (v Verdict) SignalLabel() string {
	if r := v.Reason(); r != "" {
		return "reason:" + r
	}
	return ""
}

// ClassVerdict is the verdict of a refused address of class c: Forbidden
// and an unpermitted Private refuse, Public does not (ok false).
func ClassVerdict(c Class) (Verdict, bool) {
	switch c {
	case Forbidden:
		return VerdictForbidden, true
	case Private:
		return VerdictPrivate, true
	default:
		return "", false
	}
}
