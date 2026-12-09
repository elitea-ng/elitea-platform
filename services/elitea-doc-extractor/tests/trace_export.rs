//! Span export (ADR-0058 E8.5): the extractor binary sends one span per
//! `Extract` call to an OTLP/HTTP collector when the deployment names one,
//! creates no exporter when it does not, and no exported byte holds a file
//! name, a content type, a skip detail or document text.
//!
//! The binary runs as a child process (its environment is the switch) and
//! the collector is a minimal OTLP/HTTP receiver in this test process. The
//! export is protobuf, whose strings are plain UTF-8, so a planted marker
//! would appear verbatim in the received bytes.

use std::io::{BufRead as _, BufReader};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use elitea_doc_extractor::pb::document_extract_service_client::DocumentExtractServiceClient;
use elitea_doc_extractor::pb::{ExtractHeader, ExtractRequest, extract_request};
use elitea_doc_extractor::service::EXTRACT_SPAN;
use hyper_util::rt::TokioIo;
use prost::bytes::Bytes;
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::{TcpListener, UnixStream};
use tonic::transport::{Channel, Endpoint, Uri};
use tower::service_fn;

mod support;
use support::{Block, docx_with};

const BINARY: &str = env!("CARGO_BIN_EXE_elitea-doc-extractor");
const DOCX: &str = "application/vnd.openxmlformats-officedocument.wordprocessingml.document";

static NEXT: AtomicUsize = AtomicUsize::new(0);

/// The planted markers: a file name, a sentence of the document, and a
/// content type the skip detail repeats.
const FILE_MARKER: &str = "file-marker-e85.docx";
const TEXT_MARKER: &str = "TextMarkerE85Planted";
const TYPE_MARKER: &str = "application/x-type-marker-e85";

/// A short socket path (macOS caps one at 104 bytes).
fn socket_path() -> PathBuf {
    let n = NEXT.fetch_add(1, Ordering::SeqCst);
    std::env::temp_dir().join(format!("dxt-{}-{n}.sock", std::process::id()))
}

/// The extractor child, killed when the test ends.
struct Extractor {
    child: Child,
    socket: PathBuf,
}

impl Drop for Extractor {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
        let _ = std::fs::remove_file(&self.socket);
    }
}

/// Start the binary serving on a fresh socket with `env` on top of an
/// environment that names no collector.
fn start(env: &[(&str, &str)], stderr: Stdio) -> Extractor {
    let socket = socket_path();
    let mut command = Command::new(BINARY);
    command
        .arg("serve")
        .env("ELITEA_EXTRACTOR_SOCKET", &socket)
        .env("RUST_LOG", "info")
        .env_remove("OTEL_EXPORTER_OTLP_ENDPOINT")
        .env_remove("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
        .env_remove("OTEL_SDK_DISABLED")
        .stdout(Stdio::null())
        .stderr(stderr);
    for (name, value) in env {
        command.env(name, value);
    }
    let child = command.spawn().expect("the extractor binary starts");
    Extractor { child, socket }
}

/// Wait until the socket exists.
async fn serving(socket: &Path) {
    for _ in 0..600 {
        if socket.exists() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("the extractor never bound {}", socket.display());
}

fn channel(path: &Path) -> Channel {
    let path = path.to_path_buf();
    Endpoint::try_from("http://extractor.local")
        .expect("endpoint")
        .connect_timeout(Duration::from_secs(5))
        .connect_with_connector_lazy(service_fn(move |_: Uri| {
            let path = path.clone();
            async move { UnixStream::connect(path).await.map(TokioIo::new) }
        }))
}

async fn extract(channel: Channel, header: ExtractHeader, bytes: Vec<u8>) {
    extract_with(channel, header, bytes, None).await;
}

/// [`extract`] with a `traceparent` on the call's metadata, as the worker's
/// client (`elitea-trace-grpc`) writes it.
async fn extract_with(
    channel: Channel,
    header: ExtractHeader,
    bytes: Vec<u8>,
    traceparent: Option<&str>,
) {
    let messages = [
        ExtractRequest {
            message: Some(extract_request::Message::Header(header)),
        },
        ExtractRequest {
            message: Some(extract_request::Message::Chunk(Bytes::from(bytes))),
        },
    ];
    let mut request = tonic::Request::new(tokio_stream::iter(messages));
    if let Some(traceparent) = traceparent {
        request.metadata_mut().insert(
            "traceparent",
            traceparent.parse().expect("an ASCII traceparent"),
        );
    }
    let answer = DocumentExtractServiceClient::new(channel)
        .extract(request)
        .await;
    assert!(answer.is_ok(), "Extract failed: {answer:?}");
}

/// The requests a [`Collector`] received: `(path, body)`, in order.
type Received = Arc<Mutex<Vec<(String, Vec<u8>)>>>;

/// A minimal OTLP/HTTP receiver: every request body it receives, by path.
struct Collector {
    address: String,
    received: Received,
}

impl Collector {
    async fn start() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
        let address = format!("http://{}", listener.local_addr().expect("address"));
        let received = Arc::new(Mutex::new(Vec::new()));
        let sink = Arc::clone(&received);
        tokio::spawn(async move {
            while let Ok((stream, _)) = listener.accept().await {
                let sink = Arc::clone(&sink);
                tokio::spawn(async move { serve_connection(stream, sink).await });
            }
        });
        Self { address, received }
    }

    fn bodies(&self) -> Vec<(String, Vec<u8>)> {
        self.received.lock().expect("lock").clone()
    }
}

/// Read HTTP/1.1 requests with a Content-Length body off `stream` and answer
/// each 200 with an empty body.
async fn serve_connection(mut stream: tokio::net::TcpStream, sink: Received) {
    let mut buffer = Vec::new();
    loop {
        let head_end = loop {
            if let Some(at) = buffer.windows(4).position(|window| window == b"\r\n\r\n") {
                break at + 4;
            }
            let mut chunk = [0_u8; 8192];
            match stream.read(&mut chunk).await {
                Ok(0) | Err(_) => return,
                Ok(read) => buffer.extend_from_slice(&chunk[..read]),
            }
        };
        let head = String::from_utf8_lossy(&buffer[..head_end]).to_string();
        let path = head
            .split_whitespace()
            .nth(1)
            .unwrap_or_default()
            .to_owned();
        let length = head
            .lines()
            .find_map(|line| {
                let (name, value) = line.split_once(':')?;
                name.eq_ignore_ascii_case("content-length")
                    .then(|| value.trim().parse::<usize>().ok())
                    .flatten()
            })
            .unwrap_or(0);
        while buffer.len() < head_end + length {
            let mut chunk = [0_u8; 8192];
            match stream.read(&mut chunk).await {
                Ok(0) | Err(_) => return,
                Ok(read) => buffer.extend_from_slice(&chunk[..read]),
            }
        }
        let body = buffer[head_end..head_end + length].to_vec();
        buffer.drain(..head_end + length);
        sink.lock().expect("lock").push((path, body));
        if stream
            .write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
            .await
            .is_err()
        {
            return;
        }
    }
}

fn contains(haystack: &[u8], needle: &[u8]) -> bool {
    occurrences(haystack, needle) > 0
}

fn occurrences(haystack: &[u8], needle: &[u8]) -> usize {
    haystack
        .windows(needle.len())
        .filter(|window| *window == needle)
        .count()
}

#[tokio::test(flavor = "multi_thread")]
async fn each_extract_call_is_a_span_at_the_collector_with_no_document_content() {
    let collector = Collector::start().await;
    let extractor = start(
        &[
            ("OTEL_EXPORTER_OTLP_ENDPOINT", collector.address.as_str()),
            // Export within a fraction of a second rather than the default 5 s.
            ("OTEL_BSP_SCHEDULE_DELAY", "100"),
            // Quiet log lines do not stop span export: the exported span
            // target does not follow RUST_LOG.
            ("RUST_LOG", "warn"),
        ],
        Stdio::null(),
    );
    serving(&extractor.socket).await;

    let document = docx_with(&[Block::Text(TEXT_MARKER)], &[]);
    let channel = channel(&extractor.socket);
    extract(
        channel.clone(),
        ExtractHeader {
            filename: FILE_MARKER.to_owned(),
            content_type: DOCX.to_owned(),
            content_length: u64::try_from(document.len()).expect("small"),
            ..ExtractHeader::default()
        },
        document,
    )
    .await;
    // A skip, whose detail names the content type.
    extract(
        channel,
        ExtractHeader {
            filename: FILE_MARKER.to_owned(),
            content_type: TYPE_MARKER.to_owned(),
            content_length: 4,
            ..ExtractHeader::default()
        },
        b"abcd".to_vec(),
    )
    .await;

    // One span per call: wait for both.
    let mut spans = 0;
    for _ in 0..600 {
        spans = collector
            .bodies()
            .iter()
            .filter(|(path, _)| path == "/v1/traces")
            .map(|(_, body)| occurrences(body, EXTRACT_SPAN.as_bytes()))
            .sum::<usize>();
        if spans >= 2 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(
        spans, 2,
        "the collector did not receive one Extract span per call"
    );
    for (_, body) in collector.bodies() {
        for marker in [FILE_MARKER, TEXT_MARKER, TYPE_MARKER] {
            assert!(
                !contains(&body, marker.as_bytes()),
                "an exported span holds the planted marker {marker:?}"
            );
        }
    }
}

/// How long the child may take to print its serving line.
const SERVING_LINE_TIMEOUT: Duration = Duration::from_secs(60);

/// The serving line's `span_export` field, read from the child's stderr (a
/// JSON line, ADR-0058 E8.11c). A child that never prints it fails the test
/// after [`SERVING_LINE_TIMEOUT`] (and is killed) rather than hanging it.
fn span_export_reported(env: &[(&str, &str)]) -> bool {
    let mut extractor = start(env, Stdio::piped());
    let stderr = extractor.child.stderr.take().expect("stderr");
    let (sender, receiver) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        let line = BufReader::new(stderr)
            .lines()
            .map_while(Result::ok)
            .find(|line| line.contains("elitea-doc-extractor serving"));
        let _ = sender.send(line);
    });
    let line = receiver.recv_timeout(SERVING_LINE_TIMEOUT);
    // Kills the child, which closes its stderr and ends the reader.
    drop(extractor);
    let line = match line {
        Ok(Some(line)) => line,
        Ok(None) => panic!("the extractor exited without its serving line"),
        Err(error) => panic!("no serving line within {SERVING_LINE_TIMEOUT:?}: {error}"),
    };
    let parsed: serde_json::Value =
        serde_json::from_str(&line).unwrap_or_else(|error| panic!("{error}: {line}"));
    parsed["span_export"]
        .as_bool()
        .unwrap_or_else(|| panic!("no span_export field: {line}"))
}

#[test]
fn without_an_endpoint_or_when_disabled_no_exporter_is_created() {
    assert!(
        !span_export_reported(&[]),
        "no endpoint: span export must be off"
    );
    assert!(
        !span_export_reported(&[
            ("OTEL_SDK_DISABLED", "true"),
            ("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:9"),
        ]),
        "OTEL_SDK_DISABLED=true: span export must be off"
    );
    assert!(
        span_export_reported(&[("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:9")]),
        "an endpoint turns span export on"
    );
}

/// The caller's trace: what the worker's client span would write.
const CALLER_TRACE_ID: &str = "4bf92f3577b34da6a3ce929d0e0e4736";
const CALLER_SPAN_ID: &str = "00f067aa0ba902b7";

fn hex_bytes(hex: &str) -> Vec<u8> {
    (0..hex.len())
        .step_by(2)
        .map(|at| u8::from_str_radix(&hex[at..at + 2], 16).expect("hex"))
        .collect()
}

/// ADR-0058 E8.11c: the `traceparent` of an `Extract` call from the worker's
/// uid becomes the parent of the handler span: the exported span carries
/// the caller's trace id and the caller's span id as its parent (OTLP
/// protobuf holds both as raw bytes).
#[tokio::test(flavor = "multi_thread")]
async fn a_callers_traceparent_parents_the_extract_span() {
    let collector = Collector::start().await;
    let extractor = start(
        &[
            ("OTEL_EXPORTER_OTLP_ENDPOINT", collector.address.as_str()),
            ("OTEL_BSP_SCHEDULE_DELAY", "100"),
        ],
        Stdio::null(),
    );
    serving(&extractor.socket).await;

    let document = docx_with(&[Block::Text("parented")], &[]);
    extract_with(
        channel(&extractor.socket),
        ExtractHeader {
            filename: "parented.docx".to_owned(),
            content_type: DOCX.to_owned(),
            content_length: u64::try_from(document.len()).expect("small"),
            ..ExtractHeader::default()
        },
        document,
        Some(&format!("00-{CALLER_TRACE_ID}-{CALLER_SPAN_ID}-01")),
    )
    .await;

    let trace_id = hex_bytes(CALLER_TRACE_ID);
    let parent = hex_bytes(CALLER_SPAN_ID);
    let mut parented = false;
    for _ in 0..600 {
        parented = collector.bodies().iter().any(|(path, body)| {
            path == "/v1/traces"
                && contains(body, EXTRACT_SPAN.as_bytes())
                && contains(body, &trace_id)
                && contains(body, &parent)
        });
        if parented {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert!(
        parented,
        "no exported Extract span carries the caller's trace id and parent span id"
    );
}
