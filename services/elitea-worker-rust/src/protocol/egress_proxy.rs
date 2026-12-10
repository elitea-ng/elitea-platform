//! The egress proxy route of a claim (issue 2989).
//!
//! With `worker.networkPolicy.mode: proxy` the worker pod reaches the public
//! internet only through the bundled egress proxy. A worker started with
//! [`WORKER_EGRESS_PROXY_ENVIRONMENT`] advertises
//! [`super::capabilities::CAP_WORKER_EGRESS_PROXY`] on every claim, and Main
//! puts the proxy and a run token for the claim in the receipt
//! (`ClaimReceiptV1.egress_proxy`). The control client binds them to the
//! command's egress ([`elitea_agent_runtime::egress::RunEgress::bind_proxy`])
//! before any code of the claim runs.
//!
//! The proxy is dialled at an IP literal resolved here, once per claim, so
//! the guarded resolver, which refuses cluster addresses, is never asked
//! about the proxy's own name. The token is kept in memory only, zeroized on
//! drop, and never printed.

use std::net::SocketAddr;
use std::time::Duration;

use elitea_agent_runtime::egress_proxy::EgressProxyRoute;
use zeroize::Zeroizing;

use super::control::{AgentControlError, ControlSemanticError};
use super::elitea::runtime::v1::WorkerEgressProxyV1;

/// The environment variable that turns the egress proxy route on.
pub const WORKER_EGRESS_PROXY_ENVIRONMENT: &str = "ELITEA_WORKER_EGRESS_PROXY";

const RESOLVE_TIMEOUT: Duration = Duration::from_secs(10);

/// Parse [`WORKER_EGRESS_PROXY_ENVIRONMENT`]: unset or blank is off; `true`,
/// `1`, `yes`, `on` and `false`, `0`, `no`, `off` (any case) are the only
/// accepted spellings. Anything else refuses startup.
///
/// # Errors
///
/// [`crate::config::RuntimeConfigError::InvalidConfiguration`] for any other
/// value.
pub fn parse_worker_egress_proxy(
    value: Option<&str>,
) -> Result<bool, crate::config::RuntimeConfigError> {
    let Some(value) = value.map(str::trim).filter(|value| !value.is_empty()) else {
        return Ok(false);
    };
    match value.to_ascii_lowercase().as_str() {
        "true" | "1" | "yes" | "on" => Ok(true),
        "false" | "0" | "no" | "off" => Ok(false),
        _ => Err(crate::config::RuntimeConfigError::InvalidConfiguration(
            "ELITEA_WORKER_EGRESS_PROXY must be true or false",
        )),
    }
}

fn unusable() -> AgentControlError {
    AgentControlError::Semantic(ControlSemanticError::InvalidInput(
        "the claim's egress proxy route is malformed",
    ))
}

/// The receipt's route, with the proxy resolved to an IP literal.
///
/// # Errors
///
/// A malformed route (URL or token) is invalid input; a proxy name that does
/// not resolve is a retryable dependency failure.
pub(crate) async fn route_from_receipt(
    route: &WorkerEgressProxyV1,
) -> Result<EgressProxyRoute, AgentControlError> {
    let token = Zeroizing::new(route.token.clone());
    let (host, port) =
        crate::workspace_run::context::proxy_host_port(&route.proxy_url).ok_or_else(unusable)?;
    let address = resolve_proxy(host, port).await?;
    EgressProxyRoute::new(address, token.as_str().to_owned())
        .map(|bound| bound.expiring_at(route.expires_at_unix_millis))
        .map_err(|_| unusable())
}

async fn resolve_proxy(host: &str, port: u16) -> Result<SocketAddr, AgentControlError> {
    if let Ok(ip) = host.parse::<std::net::IpAddr>() {
        return Ok(SocketAddr::new(ip, port));
    }
    let unavailable = || {
        AgentControlError::Semantic(ControlSemanticError::DependencyUnavailable(
            "the egress proxy does not resolve",
        ))
    };
    let resolved: Vec<SocketAddr> =
        tokio::time::timeout(RESOLVE_TIMEOUT, tokio::net::lookup_host((host, port)))
            .await
            .map_err(|_| unavailable())?
            .map_err(|_| unavailable())?
            .collect();
    resolved
        .iter()
        .find(|address| address.is_ipv4())
        .or_else(|| resolved.first())
        .copied()
        .ok_or_else(unavailable)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_switch_fails_closed_on_an_unknown_value() {
        assert!(!parse_worker_egress_proxy(None).expect("unset"));
        assert!(!parse_worker_egress_proxy(Some("  ")).expect("blank"));
        assert!(parse_worker_egress_proxy(Some("TRUE")).expect("true"));
        assert!(!parse_worker_egress_proxy(Some("off")).expect("off"));
        assert!(parse_worker_egress_proxy(Some("proxy")).is_err());
    }

    #[tokio::test]
    async fn a_route_resolves_to_an_ip_literal() {
        let route = route_from_receipt(&WorkerEgressProxyV1 {
            proxy_url: "http://localhost:3128".to_owned(),
            token: "ert1.abc.def".to_owned(),
            expires_at_unix_millis: 1,
        })
        .await
        .expect("route");
        assert!(route.address().ip().is_loopback());
        assert_eq!(route.address().port(), 3128);
        assert!(!format!("{route:?}").contains("ert1"));
    }

    #[tokio::test]
    async fn a_malformed_route_is_refused() {
        for (url, token) in [
            ("http://run:secret@proxy:3128", "ert1.a"),
            ("https://proxy:3128", "ert1.a"),
            ("http://10.0.0.5:3128", ""),
            ("http://10.0.0.5:3128", "ert1.a\r\nX: y"),
        ] {
            let error = route_from_receipt(&WorkerEgressProxyV1 {
                proxy_url: url.to_owned(),
                token: token.to_owned(),
                expires_at_unix_millis: 1,
            })
            .await
            .expect_err("malformed");
            assert!(matches!(
                error,
                AgentControlError::Semantic(ControlSemanticError::InvalidInput(_))
            ));
        }
    }
}
