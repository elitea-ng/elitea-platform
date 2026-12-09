//! The refusal reasons of the in-process guard (ADR-0058 E3.4, #2372).
//!
//! A refusal of this guard becomes an `egress.host_refused` security
//! signal whose `reason` label is one reason of the egress proxy
//! (`services/elitea-egress-proxy/internal/proxy/metrics.go`), so a SIEM
//! reads one set of reasons whichever guard refused. [`RefusalVerdict`] is
//! every verdict this guard can reach, and [`RefusalVerdict::reason`] its
//! one proxy reason. The table is pinned to the shared contract
//! `libs/proto/contracts/egress-refusal-reasons-v1.json` (the Go
//! `addrcheck` side reads the same file): a test fails when a verdict is not
//! mapped there, or is mapped to another reason.
//!
//! An emit site never spells a reason: it names a verdict and takes
//! [`RefusalVerdict::signal_label`].

use crate::policy::PublicPolicy;
use crate::resolver::ResolveError;

/// The proxy reason of an address that is not public (private and
/// unpermitted, or forbidden).
const ADDRESS_NOT_PUBLIC: &str = "address-not-public";
/// The proxy reason of a host the policy does not name.
const HOST_NOT_ALLOWED: &str = "host-not-allowed";
/// The proxy reason of a host the policy names on another port.
const PORT_NOT_ALLOWED: &str = "port-not-allowed";
/// The proxy reason of an IP literal the policy does not name.
const IP_LITERAL_NOT_ALLOWED: &str = "ip-literal-not-allowed";
/// The proxy reason of a name that did not resolve to a checkable answer.
const RESOLVE_FAILED: &str = "resolve-failed";
/// The proxy reason of a target without a host or a port.
const BAD_TARGET: &str = "bad-target";

/// One verdict of this guard that refuses a destination.
#[derive(Clone, Copy, Debug, Eq, Hash, Ord, PartialEq, PartialOrd)]
pub enum RefusalVerdict {
    /// [`ResolveError::Lookup`]: the lookup failed or answered nothing.
    Lookup,
    /// [`ResolveError::TooManyAddresses`].
    TooManyAddresses,
    /// [`ResolveError::NotPublic`]: every address was private and
    /// unpermitted, or forbidden; also an IP literal of that class.
    NotPublic,
    /// [`ResolveError::NotAllowed`]: the run's public policy names no entry
    /// for the host.
    NotAllowed,
    /// The run's public policy names no entry for this IP literal.
    IpLiteralNotAllowed,
    /// The run's public policy names the host, on another port.
    PortNotAllowed,
    /// The destination has no host, or no port its scheme implies.
    BadTarget,
}

impl RefusalVerdict {
    /// Every verdict, in a fixed order (the contract test walks it).
    pub const ALL: [Self; 7] = [
        Self::Lookup,
        Self::TooManyAddresses,
        Self::NotPublic,
        Self::NotAllowed,
        Self::IpLiteralNotAllowed,
        Self::PortNotAllowed,
        Self::BadTarget,
    ];

    /// The verdict's key in the shared contract's `rust` table.
    #[must_use]
    pub const fn name(self) -> &'static str {
        match self {
            Self::Lookup => "Lookup",
            Self::TooManyAddresses => "TooManyAddresses",
            Self::NotPublic => "NotPublic",
            Self::NotAllowed => "NotAllowed",
            Self::IpLiteralNotAllowed => "IpLiteralNotAllowed",
            Self::PortNotAllowed => "PortNotAllowed",
            Self::BadTarget => "BadTarget",
        }
    }

    /// The egress proxy's reason for this verdict.
    #[must_use]
    pub const fn reason(self) -> &'static str {
        match self {
            Self::Lookup | Self::TooManyAddresses => RESOLVE_FAILED,
            Self::NotPublic => ADDRESS_NOT_PUBLIC,
            Self::NotAllowed => HOST_NOT_ALLOWED,
            Self::IpLiteralNotAllowed => IP_LITERAL_NOT_ALLOWED,
            Self::PortNotAllowed => PORT_NOT_ALLOWED,
            Self::BadTarget => BAD_TARGET,
        }
    }

    /// The signal label of the reason, `reason:<proxy reason>`.
    #[must_use]
    pub const fn signal_label(self) -> &'static str {
        match self {
            Self::Lookup | Self::TooManyAddresses => "reason:resolve-failed",
            Self::NotPublic => "reason:address-not-public",
            Self::NotAllowed => "reason:host-not-allowed",
            Self::IpLiteralNotAllowed => "reason:ip-literal-not-allowed",
            Self::PortNotAllowed => "reason:port-not-allowed",
            Self::BadTarget => "reason:bad-target",
        }
    }

    /// The verdict of a resolver refusal.
    #[must_use]
    pub const fn of_resolve(error: ResolveError) -> Self {
        match error {
            ResolveError::Lookup => Self::Lookup,
            ResolveError::TooManyAddresses => Self::TooManyAddresses,
            ResolveError::NotPublic => Self::NotPublic,
            ResolveError::NotAllowed => Self::NotAllowed,
        }
    }

    /// The verdict of a refusal by `policy` of `host` on `port`: a host the
    /// policy names on another port is [`Self::PortNotAllowed`], an IP
    /// literal it does not name [`Self::IpLiteralNotAllowed`], any other
    /// host [`Self::NotAllowed`]. A host-less target is
    /// [`Self::BadTarget`]. Only meaningful for a refused destination.
    #[must_use]
    pub fn of_policy(policy: &PublicPolicy, host: &str, port: u16) -> Self {
        let host = host
            .strip_prefix('[')
            .and_then(|rest| rest.strip_suffix(']'))
            .unwrap_or(host);
        if host.is_empty() || port == 0 {
            return Self::BadTarget;
        }
        if policy.names_host(host) {
            return Self::PortNotAllowed;
        }
        if host.parse::<std::net::IpAddr>().is_ok() {
            return Self::IpLiteralNotAllowed;
        }
        Self::NotAllowed
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_label_is_its_reason() {
        for verdict in RefusalVerdict::ALL {
            assert_eq!(
                verdict.signal_label(),
                format!("reason:{}", verdict.reason()),
                "{verdict:?}"
            );
        }
    }

    #[test]
    fn a_policy_refusal_names_port_literal_or_host() {
        let policy = PublicPolicy::allowlist(["api.example.com:443", "198.51.100.0/24"])
            .expect("policy");
        assert_eq!(
            RefusalVerdict::of_policy(&policy, "api.example.com", 8443),
            RefusalVerdict::PortNotAllowed
        );
        assert_eq!(
            RefusalVerdict::of_policy(&policy, "203.0.113.9", 443),
            RefusalVerdict::IpLiteralNotAllowed
        );
        assert_eq!(
            RefusalVerdict::of_policy(&policy, "[2001:db8::1]", 443),
            RefusalVerdict::IpLiteralNotAllowed
        );
        assert_eq!(
            RefusalVerdict::of_policy(&policy, "evil.example", 443),
            RefusalVerdict::NotAllowed
        );
        assert_eq!(
            RefusalVerdict::of_policy(&policy, "", 443),
            RefusalVerdict::BadTarget
        );
    }
}
