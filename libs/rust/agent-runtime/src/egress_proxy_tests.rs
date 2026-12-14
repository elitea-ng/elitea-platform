use std::net::{IpAddr, SocketAddr};
use std::sync::{Arc, Mutex};

use base64::Engine as _;
use elitea_egress_guard::{Lookup, PrivatePermit, PublicPolicy};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::TcpListener;

use super::*;
use crate::egress::BuildForRun as _;

const TOKEN: &str = "ert1.eyJhIjoxfQ.c2ln";

struct FakeLookup(Vec<(&'static str, IpAddr)>);

impl Lookup for FakeLookup {
    fn lookup(&self, host: String) -> elitea_egress_guard::LookupFuture {
        let answer = self
            .0
            .iter()
            .filter(|(name, _)| *name == host)
            .map(|(_, address)| *address)
            .collect::<Vec<_>>();
        Box::pin(async move {
            if answer.is_empty() {
                Err(std::io::Error::other("no such host"))
            } else {
                Ok(answer)
            }
        })
    }
}

/// A run that admits `api.example` (public) and `intranet.example` (a name
/// on loopback, admitted by the permit's CIDR), with `lookup` answers.
fn run(policy: PublicPolicy) -> Arc<RunEgress> {
    RunEgress::configured(
        policy,
        PrivatePermit::parse(["127.0.0.0/8", "wiki.corp.example"]).expect("permit"),
        Arc::new(FakeLookup(vec![
            ("api.example", "93.184.216.34".parse().expect("ip")),
            ("intranet.example", "127.0.0.1".parse().expect("ip")),
            ("wiki.corp.example", "127.0.0.1".parse().expect("ip")),
            ("rebound.example", "169.254.169.254".parse().expect("ip")),
        ])),
    )
}

/// A fake proxy: it records the head of every request it gets and answers
/// `answer`.
async fn fake_proxy(answer: &'static [u8]) -> (SocketAddr, Arc<Mutex<Vec<String>>>) {
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let address = listener.local_addr().expect("address");
    let heads = Arc::new(Mutex::new(Vec::new()));
    let seen = Arc::clone(&heads);
    tokio::spawn(async move {
        while let Ok((mut socket, _)) = listener.accept().await {
            let mut head = Vec::new();
            let mut buffer = [0; 1024];
            while !head.windows(4).any(|window| window == b"\r\n\r\n") {
                match socket.read(&mut buffer).await {
                    Ok(0) | Err(_) => break,
                    Ok(read) => head.extend_from_slice(&buffer[..read]),
                }
            }
            seen.lock()
                .expect("heads")
                .push(String::from_utf8_lossy(&head).into_owned());
            let _ = socket.write_all(answer).await;
        }
    });
    (address, heads)
}

fn route(address: SocketAddr) -> Arc<EgressProxyRoute> {
    Arc::new(EgressProxyRoute::new(address, TOKEN.to_owned()).expect("route"))
}

fn expected_authorization() -> String {
    format!(
        "proxy-authorization: basic {}",
        base64::engine::general_purpose::STANDARD.encode(format!("run:{TOKEN}"))
    )
    .to_ascii_lowercase()
}

const OK: &[u8] = b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok";

#[test]
fn a_route_refuses_a_malformed_token_and_never_prints_it() {
    let address: SocketAddr = "10.0.0.5:3128".parse().expect("address");
    for token in ["", "a b", "ert1.x\r\nHost: y", &"a".repeat(8 * 1_024 + 1)] {
        assert_eq!(
            EgressProxyRoute::new(address, token.to_owned()).expect_err("malformed"),
            EgressProxyRouteError::MalformedToken
        );
    }
    let route = EgressProxyRoute::new(address, TOKEN.to_owned()).expect("route");
    assert_eq!(route.proxy_url(), "http://10.0.0.5:3128");
    assert!(!format!("{route:?}").contains("ert1"));
    let authorization = route.authorization().expect("header");
    assert!(authorization.is_sensitive());
}

#[test]
fn only_public_destinations_are_proxied() {
    let egress = run(PublicPolicy::Open);
    assert!(!egress.proxies("api.example", Some(443)), "no route bound");
    egress.bind_proxy(Some(route("10.0.0.5:3128".parse().expect("address"))));
    assert!(egress.proxies("api.example", Some(443)));
    assert!(egress.proxies("[2606:4700::1111]", Some(443)));
    assert!(!egress.proxies("10.1.2.3", Some(443)), "a private literal");
    assert!(!egress.proxies("[::1]", Some(443)), "a loopback literal");
    assert!(
        !egress.proxies("wiki.corp.example", Some(443)),
        "a host the permit names"
    );
    egress.bind_proxy(None);
    assert!(!egress.proxies("api.example", Some(443)), "route removed");
}

/// Through the proxy an `http` request goes in absolute form with the run
/// token as the proxy credential; the target was checked in the worker first.
#[tokio::test]
async fn a_public_http_request_goes_through_the_proxy_with_the_token() {
    let (address, heads) = fake_proxy(OK).await;
    let egress = run(PublicPolicy::allowlist(["api.example"]).expect("policy"));
    egress.bind_proxy(Some(route(address)));
    let client = crate::egress::scope(Arc::clone(&egress), async {
        crate::egress::client_builder()
            .build_for_run()
            .expect("client")
    })
    .await;
    let target = reqwest::Url::parse("http://api.example/v1?q=1").expect("url");
    let response = client
        .execute(reqwest::Request::new(reqwest::Method::GET, target))
        .await
        .expect("sent");
    assert_eq!(response.status(), reqwest::StatusCode::OK);
    let heads = heads.lock().expect("heads").clone();
    assert_eq!(heads.len(), 1);
    let head = heads[0].to_ascii_lowercase();
    assert!(
        head.starts_with("get http://api.example/v1?q=1 http/1.1"),
        "{head}"
    );
    assert!(head.contains(&expected_authorization()), "{head}");
    assert_eq!(egress.summary().reached[0].host, "api.example");
}

/// An `https` request opens a CONNECT tunnel with the token (TLS would then
/// run inside it; this proxy answers nothing more, so the request fails).
#[tokio::test]
async fn a_public_https_request_opens_a_tunnel_with_the_token() {
    let (address, heads) = fake_proxy(b"HTTP/1.1 200 OK\r\n\r\n").await;
    let egress = run(PublicPolicy::Open);
    egress.bind_proxy(Some(route(address)));
    let client = crate::egress::scope(Arc::clone(&egress), async {
        crate::egress::client_builder()
            .build_for_run()
            .expect("client")
    })
    .await;
    let target = reqwest::Url::parse("https://api.example/v1").expect("url");
    let _ = client
        .execute(reqwest::Request::new(reqwest::Method::GET, target))
        .await;
    let head = heads.lock().expect("heads")[0].to_ascii_lowercase();
    assert!(
        head.starts_with("connect api.example:443 http/1.1"),
        "{head}"
    );
    assert!(head.contains(&expected_authorization()), "{head}");
}

/// The SSRF rule still applies to a proxied destination: the name is
/// resolved in the worker before anything is sent, and a name that answers
/// a metadata address is refused without reaching the proxy.
#[tokio::test]
async fn a_proxied_destination_is_still_checked_before_it_is_sent() {
    let (address, heads) = fake_proxy(OK).await;
    let egress = run(PublicPolicy::Open);
    egress.bind_proxy(Some(route(address)));
    let client = crate::egress::scope(Arc::clone(&egress), async {
        crate::egress::client_builder()
            .build_for_run()
            .expect("client")
    })
    .await;
    let target = reqwest::Url::parse("http://rebound.example/").expect("url");
    let error = client
        .execute(reqwest::Request::new(reqwest::Method::GET, target))
        .await
        .expect_err("refused");
    assert!(crate::egress::is_refusal(&error));
    assert!(heads.lock().expect("heads").is_empty(), "nothing was sent");
    assert_eq!(egress.summary().refused[0].reason, "not_public");

    // A host outside the run's allowlist never reaches the proxy either.
    let narrow = run(PublicPolicy::allowlist(["api.example"]).expect("policy"));
    narrow.bind_proxy(Some(route(address)));
    let client = crate::egress::scope(Arc::clone(&narrow), async {
        crate::egress::client_builder()
            .build_for_run()
            .expect("client")
    })
    .await;
    let target = reqwest::Url::parse("http://other.example/").expect("url");
    assert!(
        client
            .execute(reqwest::Request::new(reqwest::Method::GET, target))
            .await
            .is_err()
    );
    assert!(heads.lock().expect("heads").is_empty(), "nothing was sent");
}

/// A private destination connects directly: a name whose checked answer is
/// a private address the permit admits never goes to the proxy.
#[tokio::test]
async fn a_private_destination_connects_directly() {
    let (proxy, proxied) = fake_proxy(OK).await;
    let (server, direct) = fake_proxy(OK).await;
    let egress = run(PublicPolicy::Open);
    egress.bind_proxy(Some(route(proxy)));
    let client = crate::egress::scope(Arc::clone(&egress), async {
        crate::egress::client_builder()
            .build_for_run()
            .expect("client")
    })
    .await;
    for host in ["intranet.example", "127.0.0.1"] {
        let target =
            reqwest::Url::parse(&format!("http://{host}:{}/", server.port())).expect("url");
        let response = client
            .execute(reqwest::Request::new(reqwest::Method::GET, target))
            .await
            .expect("sent");
        assert_eq!(response.status(), reqwest::StatusCode::OK);
    }
    assert!(proxied.lock().expect("heads").is_empty(), "never proxied");
    assert_eq!(direct.lock().expect("heads").len(), 2);
}

/// The hyper connector (the `OpenAPI` family) tunnels a proxied destination
/// with the token, and dials a private one directly.
#[tokio::test]
async fn the_hyper_connector_tunnels_through_the_proxy() {
    use tower_service::Service as _;

    let (address, heads) = fake_proxy(b"HTTP/1.1 200 OK\r\n\r\n").await;
    let egress = run(PublicPolicy::Open);
    egress.bind_proxy(Some(route(address)));
    let mut connector = ProxiedConnector::new(crate::egress::guarded_http_connector());
    let target = reqwest::Url::parse("https://api.example/v1").expect("url");
    let connected = egress
        .guarded(
            &target,
            // Called inside the scope, as hyper calls it inside the request.
            async {
                connector
                    .call(http::Uri::from_static("https://api.example/v1"))
                    .await
            },
        )
        .await
        .expect("not refused");
    if let Err(error) = &connected {
        panic!("the tunnel is open: {error}");
    }
    let head = heads.lock().expect("heads")[0].to_ascii_lowercase();
    assert!(
        head.starts_with("connect api.example:443 http/1.1"),
        "{head}"
    );
    assert!(head.contains(&expected_authorization()), "{head}");

    let (server, direct) = fake_proxy(OK).await;
    let local = format!("http://127.0.0.1:{}/", server.port());
    let mut connector = ProxiedConnector::new(crate::egress::guarded_http_connector());
    let uri: http::Uri = local.parse().expect("uri");
    let connected = egress
        .guarded(&reqwest::Url::parse(&local).expect("url"), async {
            connector.call(uri).await
        })
        .await
        .expect("not refused");
    let mut stream = connected.expect("direct").into_inner();
    stream
        .write_all(b"GET / HTTP/1.1\r\n\r\n")
        .await
        .expect("write");
    let mut answer = [0; 2];
    stream.read_exact(&mut answer).await.expect("read");
    assert_eq!(direct.lock().expect("heads").len(), 1);
    assert_eq!(heads.lock().expect("heads").len(), 1, "not proxied");
}

/// The remote MCP session's client (reqwest 0.13) uses the route too.
#[tokio::test]
async fn the_mcp_session_client_goes_through_the_proxy() {
    let (address, heads) = fake_proxy(OK).await;
    let egress = run(PublicPolicy::Open);
    egress.bind_proxy(Some(route(address)));
    let endpoint = reqwest_mcp::Url::parse("http://api.example/mcp").expect("url");
    let client = crate::egress::mcp_client_builder(&endpoint, Some(Arc::clone(&egress)))
        .build()
        .expect("client");
    let response = client.get(endpoint).send().await.expect("sent");
    assert_eq!(response.status().as_u16(), 200);
    let head = heads.lock().expect("heads")[0].to_ascii_lowercase();
    assert!(
        head.starts_with("get http://api.example/mcp http/1.1"),
        "{head}"
    );
    assert!(head.contains(&expected_authorization()), "{head}");
}

/// Review: once the claim's token has expired, a public request is refused
/// in the worker with a clear reason and never reaches the proxy, which
/// would refuse it anyway. Private destinations still connect directly.
#[tokio::test]
async fn an_expired_token_refuses_public_requests_before_sending() {
    let (address, heads) = fake_proxy(OK).await;
    let egress = run(PublicPolicy::Open);
    egress.bind_proxy(Some(Arc::new(
        EgressProxyRoute::new(address, TOKEN.to_owned())
            .expect("route")
            .expiring_at(1),
    )));
    assert!(egress.proxy_route().expect("bound").expired());
    let client = crate::egress::scope(Arc::clone(&egress), async {
        crate::egress::client_builder()
            .build_for_run()
            .expect("client")
    })
    .await;
    let target = reqwest::Url::parse("http://api.example/v1").expect("url");
    let error = client
        .execute(reqwest::Request::new(reqwest::Method::GET, target))
        .await
        .expect_err("refused");
    assert!(crate::egress::is_refusal(&error));
    assert!(heads.lock().expect("heads").is_empty(), "nothing was sent");
    assert_eq!(
        egress.summary().refused[0].reason,
        crate::egress::REFUSAL_REASON_PROXY_EXPIRED
    );

    let fresh = EgressProxyRoute::new(address, TOKEN.to_owned())
        .expect("route")
        .expiring_at(i64::MAX / 2);
    assert!(!fresh.expired());
    let unset = EgressProxyRoute::new(address, TOKEN.to_owned())
        .expect("route")
        .expiring_at(0);
    assert!(!unset.expired());
}

fn unix_millis_in(from_now: std::time::Duration) -> i64 {
    let at = std::time::SystemTime::now() + from_now;
    i64::try_from(
        at.duration_since(std::time::UNIX_EPOCH)
            .expect("after the epoch")
            .as_millis(),
    )
    .expect("millis")
}

/// Issue 3507: a run that outlives its first token keeps reaching public
/// hosts once the lease renewal swaps a re-issued token in. A client built
/// before the swap sends the NEW token on its next connection, to the same
/// proxy address; the expired token is refused before anything is sent.
#[tokio::test]
async fn a_renewed_token_restores_proxied_egress_for_existing_clients() {
    const RENEWED: &str = "ert1.cmVuZXdlZA.c2ln";
    let (address, heads) = fake_proxy(OK).await;
    let egress = run(PublicPolicy::Open);
    egress.bind_proxy(Some(Arc::new(
        EgressProxyRoute::new(address, TOKEN.to_owned())
            .expect("route")
            .renewable()
            .expiring_at(1),
    )));
    let client = crate::egress::scope(Arc::clone(&egress), async {
        crate::egress::client_builder()
            .build_for_run()
            .expect("client")
    })
    .await;
    let send = || {
        client.execute(reqwest::Request::new(
            reqwest::Method::GET,
            reqwest::Url::parse("http://api.example/v1").expect("url"),
        ))
    };
    assert!(crate::egress::is_refusal(
        &send().await.expect_err("expired")
    ));
    assert!(heads.lock().expect("heads").is_empty());

    // A short-lived re-issued token, as a renewal under a short TTL gives.
    let expires = unix_millis_in(std::time::Duration::from_secs(5));
    assert!(
        egress
            .renew_proxy_token(RENEWED.to_owned(), expires)
            .expect("renewed")
    );
    let bound = egress.proxy_route().expect("bound");
    assert!(bound.is_renewable(), "the renewal opt-in is kept");
    assert_eq!(bound.address(), address, "the proxy address is kept");
    assert_eq!(bound.expires_at_unix_millis(), Some(expires));

    let response = send().await.expect("sent");
    assert_eq!(response.status(), reqwest::StatusCode::OK);
    let head = heads.lock().expect("heads")[0].to_ascii_lowercase();
    let renewed = format!(
        "proxy-authorization: basic {}",
        base64::engine::general_purpose::STANDARD.encode(format!("run:{RENEWED}"))
    )
    .to_ascii_lowercase();
    assert!(head.contains(&renewed), "{head}");
    assert!(!head.contains(&expected_authorization()), "{head}");
}

/// A renewal binds nothing where no route was, keeps the bound route on a
/// malformed token, and never shortens it (a late or replayed response).
#[test]
fn a_token_renewal_never_binds_widens_or_shortens() {
    let address: SocketAddr = "10.0.0.5:3128".parse().expect("address");
    let egress = run(PublicPolicy::Open);
    assert!(
        !egress
            .renew_proxy_token(TOKEN.to_owned(), i64::MAX / 2)
            .expect("no route")
    );
    assert!(egress.proxy_route().is_none(), "nothing was bound");

    let later = unix_millis_in(std::time::Duration::from_secs(3_600));
    egress.bind_proxy(Some(Arc::new(
        EgressProxyRoute::new(address, TOKEN.to_owned())
            .expect("route")
            .expiring_at(later),
    )));
    assert_eq!(
        egress
            .renew_proxy_token("bad token".to_owned(), later + 1)
            .expect_err("malformed"),
        EgressProxyRouteError::MalformedToken
    );
    assert!(
        !egress
            .renew_proxy_token("ert1.b.c".to_owned(), later - 1_000)
            .expect("ignored")
    );
    let bound = egress.proxy_route().expect("bound");
    assert_eq!(bound.token(), TOKEN);
    assert_eq!(bound.expires_at_unix_millis(), Some(later));
    assert!(!bound.is_renewable());
}
