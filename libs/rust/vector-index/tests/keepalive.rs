//! A vector pod that stops answering without closing its sockets (a killed
//! node, a dropped route) is noticed by the HTTP/2 keepalive within its
//! configured time, not after the kernel's TCP timeout or the call's own
//! deadline.

use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use elitea_object_ids::ProjectId;
use elitea_vector_index::client::{toolkit_namespace, toolkit_scope};
use elitea_vector_index::testing::FakeVector;
use elitea_vector_index::{ClientConfig, SearchParams, VectorClient, pb};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};

const NS: &str = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b";
const TOKEN: &str = "elvc_token-for-project-a";

/// Forwards bytes both ways until `frozen` is set, then reads and drops
/// everything: the peer stays connected and silent.
async fn proxy(listener: TcpListener, target: SocketAddr, frozen: Arc<AtomicBool>) {
    loop {
        let Ok((client, _)) = listener.accept().await else {
            return;
        };
        let Ok(server) = TcpStream::connect(target).await else {
            return;
        };
        let (mut client_read, mut client_write) = client.into_split();
        let (mut server_read, mut server_write) = server.into_split();
        let up = frozen.clone();
        tokio::spawn(async move {
            let mut buffer = [0_u8; 8192];
            while let Ok(read) = client_read.read(&mut buffer).await {
                if read == 0 {
                    return;
                }
                if !up.load(Ordering::SeqCst)
                    && server_write.write_all(&buffer[..read]).await.is_err()
                {
                    return;
                }
            }
        });
        let down = frozen.clone();
        tokio::spawn(async move {
            let mut buffer = [0_u8; 8192];
            while let Ok(read) = server_read.read(&mut buffer).await {
                if read == 0 {
                    return;
                }
                if !down.load(Ordering::SeqCst)
                    && client_write.write_all(&buffer[..read]).await.is_err()
                {
                    return;
                }
            }
        });
    }
}

fn params() -> SearchParams {
    SearchParams {
        scope: toolkit_scope(vec![NS.to_owned()], None),
        space: pb::EmbeddingSpace {
            model_slug: "test-model".to_owned(),
            dimension: 3,
        },
        vector: vec![1.0, 0.0, 0.0],
        filter: None,
        limit: 5,
        score_threshold: None,
    }
}

#[tokio::test]
async fn a_server_that_stops_answering_fails_the_call_within_the_keepalive_time() {
    let fake = FakeVector::new(&[(TOKEN, ProjectId::from_test_number(1))]);
    let (address, _server) = fake.serve().await.expect("serve");
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let front = listener.local_addr().expect("address");
    let frozen = Arc::new(AtomicBool::new(false));
    tokio::spawn(proxy(listener, address, frozen.clone()));

    let mut config = ClientConfig::new(format!("http://{front}"));
    config.allow_insecure = true;
    config.keepalive_interval = Duration::from_millis(200);
    config.keepalive_timeout = Duration::from_millis(200);
    // The deadline of the call is far away: only the keepalive can end it.
    config.request_timeout = Duration::from_secs(120);
    let client = VectorClient::connect_lazy(&config).expect("client");
    let token = TOKEN.to_owned();

    // The path works while the server answers.
    client
        .upsert(
            &token,
            params().space,
            toolkit_namespace(NS),
            vec![pb::Point {
                document_key: "d".to_owned(),
                document_version: "v1".to_owned(),
                chunk_id: "0".to_owned(),
                chunk_type: "document".to_owned(),
                text: "hello".to_owned(),
                metadata_json: "{}".to_owned(),
                vector: vec![1.0, 0.0, 0.0],
                ..pb::Point::default()
            }],
        )
        .await
        .expect("upsert");
    client.search(&token, params()).await.expect("search");

    frozen.store(true, Ordering::SeqCst);
    let started = Instant::now();
    let outcome = tokio::time::timeout(Duration::from_secs(30), client.search(&token, params()))
        .await
        .expect("the keepalive ended the call before the test's own bound");
    assert!(outcome.is_err(), "a silent server must fail the call");
    // The bound is generous (a busy CI machine): the point is that it is
    // nowhere near the 120 s call deadline.
    assert!(started.elapsed() < Duration::from_secs(30));
}
