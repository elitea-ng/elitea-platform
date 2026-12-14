//! The egress proxy route of a run's toolkit traffic (issue 2989).
//!
//! With `worker.networkPolicy.mode: proxy` the worker pod has no route to
//! the public internet: its network policy admits the bundled egress proxy
//! instead. Main then puts the proxy and a run token for the claim in the
//! claim receipt, and the host binds them to the run's [`RunEgress`]
//! ([`RunEgress::bind_proxy`]). From then on every client built here sends
//! a request for a PUBLIC destination through the proxy:
//!
//! - an `https` request opens a `CONNECT` tunnel with the token as the proxy
//!   credential, and TLS runs end to end inside it;
//! - an `http` request goes in absolute form with the same credential.
//!
//! Nothing else changes. The run's public policy and the SSRF rule are
//! checked in the worker BEFORE the request is sent, exactly as without a
//! proxy: the host is matched against the policy, and the name is resolved
//! and every answer classified under the operator's private permit
//! ([`RunEgress::guarded`]). The proxy then checks the token's allowlist
//! and the addresses again, so the network check is a second wall, not the
//! only one.
//!
//! A PRIVATE destination never goes through the proxy (the proxy refuses
//! every private address): a private IP literal, or a host the private
//! permit names. Those connect directly, as before, under the permit and the
//! chart's `privateEgress` rules.
//!
//! The proxy is dialled at an IP literal the host resolved once at bind
//! time, so the guarded resolver, which refuses cluster addresses, is never
//! asked about the proxy's own name.

use std::fmt;
use std::net::{IpAddr, SocketAddr};

use zeroize::Zeroizing;

use crate::egress::RunEgress;

/// The user name the egress proxy expects (`Proxy-Authorization: Basic`,
/// password = the run token).
pub const PROXY_USER: &str = "run";

/// The longest token accepted (the proxy's own bound).
const MAX_TOKEN_BYTES: usize = 8 * 1_024;

/// A run token is `ert1.` and base64url segments: nothing that needs escaping.
fn token_is_well_formed(token: &str) -> bool {
    !token.is_empty()
        && token.len() <= MAX_TOKEN_BYTES
        && token
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'_' | b'.'))
}

/// Why a route was not bound. Data-free: never the token.
#[derive(Clone, Copy, Debug, Eq, PartialEq, thiserror::Error)]
pub enum EgressProxyRouteError {
    /// The token is empty, too large or not in the run-token alphabet.
    #[error("the egress proxy token is malformed")]
    MalformedToken,
}

/// The proxy and the run token of one claim.
pub struct EgressProxyRoute {
    address: SocketAddr,
    token: Zeroizing<String>,
    /// When the token expires; `None` when the receipt named no expiry.
    expires_at: Option<std::time::SystemTime>,
    /// Main re-issues the token on lease renewal (issue 3507).
    renewable: bool,
}

impl fmt::Debug for EgressProxyRoute {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("EgressProxyRoute")
            .field("address", &self.address)
            .finish_non_exhaustive()
    }
}

impl EgressProxyRoute {
    /// A route to the proxy at `address` with `token`.
    ///
    /// # Errors
    ///
    /// [`EgressProxyRouteError::MalformedToken`] for a token that is empty,
    /// too large or not in the run-token alphabet.
    pub fn new(address: SocketAddr, token: String) -> Result<Self, EgressProxyRouteError> {
        let token = Zeroizing::new(token);
        if !token_is_well_formed(&token) {
            return Err(EgressProxyRouteError::MalformedToken);
        }
        Ok(Self {
            address,
            token,
            expires_at: None,
            renewable: false,
        })
    }

    /// Main re-issues this route's token on lease renewal (issue 3507): the
    /// host names [`Self::expires_at_unix_millis`] on each renewal and swaps
    /// the new token in with [`RunEgress::renew_proxy_token`].
    #[must_use]
    pub fn renewable(mut self) -> Self {
        self.renewable = true;
        self
    }

    /// Whether Main re-issues this route's token on lease renewal.
    #[must_use]
    pub const fn is_renewable(&self) -> bool {
        self.renewable
    }

    /// When the token expires, in Unix milliseconds; `None` when the
    /// receipt named no expiry.
    #[must_use]
    pub fn expires_at_unix_millis(&self) -> Option<i64> {
        self.expires_at
            .and_then(|expires_at| expires_at.duration_since(std::time::UNIX_EPOCH).ok())
            .and_then(|elapsed| i64::try_from(elapsed.as_millis()).ok())
    }

    /// This route with a re-issued token: the same proxy address (resolved
    /// once, at the claim) and the same renewal opt-in.
    ///
    /// # Errors
    ///
    /// [`EgressProxyRouteError::MalformedToken`] as [`Self::new`].
    pub fn with_token(
        &self,
        token: String,
        expires_at_unix_millis: i64,
    ) -> Result<Self, EgressProxyRouteError> {
        let mut renewed = Self::new(self.address, token)?.expiring_at(expires_at_unix_millis);
        renewed.renewable = self.renewable;
        Ok(renewed)
    }

    /// The token expires at `unix_millis` (a non-positive value: never
    /// checked here; the proxy still checks).
    #[must_use]
    pub fn expiring_at(mut self, unix_millis: i64) -> Self {
        self.expires_at = u64::try_from(unix_millis)
            .ok()
            .filter(|millis| *millis > 0)
            .and_then(|millis| {
                std::time::UNIX_EPOCH.checked_add(std::time::Duration::from_millis(millis))
            });
        self
    }

    /// Whether the token has expired: a public request would be refused by
    /// the proxy, so the worker refuses it first with a clear reason.
    #[must_use]
    pub fn expired(&self) -> bool {
        self.expires_at
            .is_some_and(|expires_at| std::time::SystemTime::now() >= expires_at)
    }

    /// The proxy's address.
    #[must_use]
    pub const fn address(&self) -> SocketAddr {
        self.address
    }

    /// `http://<ip>:<port>`: an IP literal, so no client resolves it.
    #[must_use]
    pub fn proxy_url(&self) -> String {
        format!("http://{}", self.address)
    }

    /// The token, for the proxy credential only.
    pub(crate) fn token(&self) -> &str {
        &self.token
    }

    /// The `Proxy-Authorization` value of a `CONNECT` request, marked
    /// sensitive so no client logs it.
    pub(crate) fn authorization(&self) -> Option<http::HeaderValue> {
        use base64::Engine as _;
        let credential = Zeroizing::new(format!("{PROXY_USER}:{}", self.token()));
        let encoded = Zeroizing::new(format!(
            "Basic {}",
            base64::engine::general_purpose::STANDARD.encode(credential.as_bytes())
        ));
        let mut value = http::HeaderValue::from_str(&encoded).ok()?;
        value.set_sensitive(true);
        Some(value)
    }
}

impl RunEgress {
    /// Whether a request for `host` on `port` goes through the bound proxy:
    /// a proxy is bound and the destination is not private (a private IP
    /// literal, a host the private permit names, or a host whose checked
    /// answer held a private address the permit admits).
    #[must_use]
    pub fn proxies(&self, host: &str, port: Option<u16>) -> bool {
        if self.proxy_route().is_none() {
            return false;
        }
        let host = host
            .strip_prefix('[')
            .and_then(|rest| rest.strip_suffix(']'))
            .unwrap_or(host);
        if let Ok(address) = host.parse::<IpAddr>() {
            return elitea_egress_guard::classify(address) == elitea_egress_guard::Class::Public;
        }
        !self.private_permit().names_host(host, port) && !self.connects_directly(host, port)
    }
}

/// The reqwest 0.12 proxy of a client bound to `egress`: decided per
/// connection, so a route bound after the client was built is used.
pub(crate) fn reqwest_proxy(egress: std::sync::Arc<RunEgress>) -> reqwest::Proxy {
    reqwest::Proxy::custom(move |url| {
        proxy_target(&egress, url.host_str(), url.port_or_known_default())
    })
}

/// The reqwest 0.13 proxy of a remote MCP session bound to `egress`.
pub(crate) fn reqwest_mcp_proxy(egress: std::sync::Arc<RunEgress>) -> reqwest_mcp::Proxy {
    reqwest_mcp::Proxy::custom(move |url| {
        proxy_target(&egress, url.host_str(), url.port_or_known_default())
    })
}

/// `http://run:<token>@<ip>:<port>` for a proxied destination, else `None`.
fn proxy_target(egress: &RunEgress, host: Option<&str>, port: Option<u16>) -> Option<String> {
    let host = host?;
    if !egress.proxies(host, port) {
        return None;
    }
    let route = egress.proxy_route()?;
    Some(format!(
        "http://{PROXY_USER}:{}@{}",
        route.token(),
        route.address()
    ))
}

/// A hyper connector that tunnels through the run's egress proxy when the
/// request being sent ([`RunEgress::guarded`]) is for a proxied destination,
/// and connects directly otherwise. The inner connector dials the proxy's IP
/// literal, so its guarded resolver is never asked about the proxy.
#[derive(Clone)]
pub(crate) struct ProxiedConnector<C> {
    inner: C,
}

impl<C> ProxiedConnector<C> {
    pub(crate) const fn new(inner: C) -> Self {
        Self { inner }
    }
}

type BoxError = Box<dyn std::error::Error + Send + Sync>;

impl<C> tower_service::Service<http::Uri> for ProxiedConnector<C>
where
    C: tower_service::Service<http::Uri> + Clone + Send + 'static,
    C::Future: Send + 'static,
    C::Response: hyper::rt::Read + hyper::rt::Write + Unpin + Send + 'static,
    C::Error: Into<BoxError>,
{
    type Response = C::Response;
    type Error = BoxError;
    type Future = std::pin::Pin<
        Box<dyn std::future::Future<Output = Result<Self::Response, BoxError>> + Send>,
    >;

    fn poll_ready(
        &mut self,
        context: &mut std::task::Context<'_>,
    ) -> std::task::Poll<Result<(), BoxError>> {
        self.inner.poll_ready(context).map_err(Into::into)
    }

    fn call(&mut self, destination: http::Uri) -> Self::Future {
        // Read synchronously: the client calls this inside the request's
        // own poll, where the run is in scope.
        let route = crate::egress::dialling().and_then(|egress| {
            let host = destination.host()?;
            let port = destination
                .port_u16()
                .or_else(|| match destination.scheme_str() {
                    Some("http") => Some(80),
                    _ => Some(443),
                });
            if egress.proxies(host, port) {
                egress.proxy_route()
            } else {
                None
            }
        });
        let Some(route) = route else {
            let connecting = self.inner.call(destination);
            return Box::pin(async move { connecting.await.map_err(Into::into) });
        };
        let tunnel = http::Uri::try_from(route.proxy_url()).map(|proxy| {
            let tunnel =
                hyper_util::client::legacy::connect::proxy::Tunnel::new(proxy, self.inner.clone());
            match route.authorization() {
                Some(authorization) => tunnel.with_auth(authorization),
                None => tunnel,
            }
        });
        match tunnel {
            Ok(mut tunnel) => {
                let connecting = tunnel.call(destination);
                Box::pin(async move {
                    connecting
                        .await
                        .map_err(|error| Box::new(error) as BoxError)
                })
            }
            Err(error) => Box::pin(async move { Err(Box::new(error) as BoxError) }),
        }
    }
}

#[cfg(test)]
#[path = "egress_proxy_tests.rs"]
mod tests;
