//! The extractor's log lines (ADR-0058 section 11, E8.11c): one JSON object
//! per event on stderr, the same schema as the worker's operator stream
//! (`time`, `level`, `msg`, `target`, `span`, `service`, `version`, the
//! fields), `trace_id` and `span_id` on a line written inside an `Extract`
//! span with a valid trace context, and neither on a line outside one.
//!
//! The binary runs as a child process. Its environment turns span export on
//! (an endpoint nothing listens on), which is what gives a span a valid
//! context, and the call carries the caller's `traceparent`, so the line
//! inside the call has the caller's trace id.

use std::io::{BufRead as _, BufReader};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::mpsc;
use std::time::Duration;

use elitea_doc_extractor::pb::document_extract_service_client::DocumentExtractServiceClient;
use elitea_doc_extractor::pb::{ExtractHeader, ExtractRequest, extract_request};
use hyper_util::rt::TokioIo;
use prost::bytes::Bytes;
use serde_json::{Map, Value};
use tokio::net::UnixStream;
use tonic::transport::{Endpoint, Uri};
use tower::service_fn;

mod support;
use support::{Block, docx_with};

const BINARY: &str = env!("CARGO_BIN_EXE_elitea-doc-extractor");
const DOCX: &str = "application/vnd.openxmlformats-officedocument.wordprocessingml.document";
const CALLER_TRACE_ID: &str = "0af7651916cd43dd8448eb211c80319c";
const CALLER_SPAN_ID: &str = "b7ad6b7169203331";

/// How long the child may take to print the lines a test waits for.
const LINE_TIMEOUT: Duration = Duration::from_secs(60);

/// `line[key]`, failing with the key and the line when it is absent
/// (`serde_json::Map` indexing panics with no context).
fn field<'a>(
    line: &'a serde_json::Map<String, serde_json::Value>,
    key: &str,
) -> &'a serde_json::Value {
    line.get(key)
        .unwrap_or_else(|| panic!("no {key:?} field on the line {line:?}"))
}

/// Whether `line` has `key` equal to `value` (a line without it does not).
fn has(line: &serde_json::Map<String, serde_json::Value>, key: &str, value: &str) -> bool {
    line.get(key).is_some_and(|found| found == value)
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

/// Every stderr line of the child, as it is printed.
fn start() -> (Extractor, mpsc::Receiver<String>) {
    // A short socket path (macOS caps one at 104 bytes).
    let socket = std::env::temp_dir().join(format!("dxl-{}.sock", std::process::id()));
    let mut child = Command::new(BINARY)
        .arg("serve")
        .env("ELITEA_EXTRACTOR_SOCKET", &socket)
        .env("RUST_LOG", "info")
        .env("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:9")
        .env_remove("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
        .env_remove("OTEL_SDK_DISABLED")
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .spawn()
        .expect("the extractor binary starts");
    let stderr = child.stderr.take().expect("stderr");
    let (sender, receiver) = mpsc::channel();
    std::thread::spawn(move || {
        for line in BufReader::new(stderr).lines().map_while(Result::ok) {
            if sender.send(line).is_err() {
                return;
            }
        }
    });
    (Extractor { child, socket }, receiver)
}

/// Read lines until one whose `msg` is `msg`; every JSON-looking line on
/// the way must parse as one object.
fn wait_for(receiver: &mpsc::Receiver<String>, msg: &str, seen: &mut Vec<Map<String, Value>>) {
    let deadline = std::time::Instant::now() + LINE_TIMEOUT;
    loop {
        let left = deadline.saturating_duration_since(std::time::Instant::now());
        let line = receiver
            .recv_timeout(left)
            .unwrap_or_else(|error| panic!("no {msg:?} line within {LINE_TIMEOUT:?}: {error}"));
        if !line.starts_with('{') {
            continue;
        }
        let Ok(Value::Object(object)) = serde_json::from_str::<Value>(&line) else {
            panic!("a log line is not one JSON object: {line}");
        };
        let found = has(&object, "msg", msg);
        seen.push(object);
        if found {
            return;
        }
    }
}

async fn serving(socket: &Path) {
    for _ in 0..600 {
        if socket.exists() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("the extractor never bound {}", socket.display());
}

async fn extract_with_traceparent(socket: &Path) {
    let path = socket.to_path_buf();
    let channel = Endpoint::try_from("http://extractor.local")
        .expect("endpoint")
        .connect_timeout(Duration::from_secs(5))
        .connect_with_connector_lazy(service_fn(move |_: Uri| {
            let path = path.clone();
            async move { UnixStream::connect(path).await.map(TokioIo::new) }
        }));
    let document = docx_with(&[Block::Text("logged")], &[]);
    let messages = [
        ExtractRequest {
            message: Some(extract_request::Message::Header(ExtractHeader {
                filename: "logged.docx".to_owned(),
                content_type: DOCX.to_owned(),
                content_length: u64::try_from(document.len()).expect("small"),
                ..ExtractHeader::default()
            })),
        },
        ExtractRequest {
            message: Some(extract_request::Message::Chunk(Bytes::from(document))),
        },
    ];
    let mut request = tonic::Request::new(tokio_stream::iter(messages));
    request.metadata_mut().insert(
        "traceparent",
        format!("00-{CALLER_TRACE_ID}-{CALLER_SPAN_ID}-01")
            .parse()
            .expect("an ASCII traceparent"),
    );
    let answer = DocumentExtractServiceClient::new(channel)
        .extract(request)
        .await;
    assert!(answer.is_ok(), "Extract failed: {answer:?}");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_line_is_json_with_the_calls_trace_id_inside_the_call_and_none_outside() {
    let (extractor, lines) = start();
    let mut seen = Vec::new();
    wait_for(&lines, "elitea-doc-extractor serving", &mut seen);
    serving(&extractor.socket).await;
    extract_with_traceparent(&extractor.socket).await;
    wait_for(&lines, "extracted", &mut seen);

    for line in &seen {
        assert_eq!(*field(line, "service"), "elitea-doc-extractor", "{line:?}");
        assert_eq!(
            *field(line, "version"),
            env!("CARGO_PKG_VERSION"),
            "{line:?}"
        );
        assert!(
            field(line, "time").is_string() && field(line, "level").is_string(),
            "{line:?}"
        );
    }
    let serving_line = seen
        .iter()
        .find(|line| has(line, "msg", "elitea-doc-extractor serving"))
        .expect("the serving line");
    assert_eq!(*field(serving_line, "span_export"), true);
    assert!(serving_line.get("trace_id").is_none(), "{serving_line:?}");
    assert!(serving_line.get("span_id").is_none(), "{serving_line:?}");

    let inside = seen
        .iter()
        .find(|line| has(line, "msg", "extracted"))
        .expect("the extracted line");
    assert_eq!(*field(inside, "event"), "extractor_document");
    assert_eq!(*field(inside, "span"), "extract");
    assert_eq!(
        *field(inside, "trace_id"),
        CALLER_TRACE_ID,
        "the line joins the caller's trace: {inside:?}"
    );
    let span_id = field(inside, "span_id").as_str().expect("a span_id");
    assert_eq!(span_id.len(), 16, "{inside:?}");
    assert_ne!(span_id, CALLER_SPAN_ID, "the handler span is a child");
    drop(extractor);
}
