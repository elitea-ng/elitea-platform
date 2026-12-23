//! `read_file` of a file that is not text (#4229): an image shown to a model
//! that can see it, a PDF read through the document reader, and a sentence
//! for each way the file cannot be read. The platform's text read is a
//! scripted `PlatformWriter` that refuses the file the way Main does; the
//! bytes come from an in-memory Office host.

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use adk_core::{ReadonlyContext, Tool, ToolContext, Toolset};
use adk_tool::SimpleToolContext;
use async_trait::async_trait;
use serde_json::{Value, json};

use super::families::artifact::ArtifactToolAuthority;
use super::families::artifact::config::ArtifactToolkitConfig;
use super::families::artifact::tools::build_artifact_toolset;
use super::families::office_host::{
    OfficeFailure, OfficeHostError, OfficeModelRequest, OfficeObjectWritten, OfficeToolHost,
    TextExtractionFailure,
};
use super::policy::ToolAdmissionPolicy;
use crate::host::{HostError, HostErrorCode, PlatformWriter};
use crate::image_result;
use crate::platform::{
    ArtifactDeleteOutcome, ArtifactDeleteRequest, ArtifactListOutcome, ArtifactListRequest,
    ArtifactReadOutcome, ArtifactReadRequest, ArtifactWriteOutcome, ArtifactWriteRequest,
    ProjectContextWriteOutcome, ProjectContextWriteRequest, SkillWriteOutcome, SkillWriteRequest,
};

const PNG: &[u8] = &[
    0x89, b'P', b'N', b'G', 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0x0D, b'I', b'H', b'D', b'R',
];
const PDF: &[u8] = b"%PDF-1.7 not an image";

/// How Main answers the text read of a file.
#[derive(Clone, Copy)]
enum Main {
    /// Binary content: 422, "empty or not text".
    NotText,
    /// A file past its byte ceiling: refused unread.
    PastCeiling,
}

struct Store {
    main: Main,
    reads: Mutex<usize>,
}

#[async_trait]
impl PlatformWriter for Store {
    async fn list_artifacts(
        &self,
        _: &ArtifactListRequest,
    ) -> Result<ArtifactListOutcome, HostError> {
        Err(HostError::new(HostErrorCode::InvalidInput, "unused"))
    }

    async fn read_artifact(
        &self,
        request: &ArtifactReadRequest,
    ) -> Result<ArtifactReadOutcome, HostError> {
        *self.reads.lock().expect("reads") += 1;
        match self.main {
            Main::NotText => Err(HostError::new(HostErrorCode::InvalidInput, "not text")),
            Main::PastCeiling => Ok(ArtifactReadOutcome {
                name: request.name.clone(),
                media_type: "application/octet-stream".to_owned(),
                byte_length: 900_000,
                char_length: 0,
                total_lines: 0,
                max_chars: 200_000,
                over_limit: true,
                content: String::new(),
            }),
        }
    }

    async fn write_artifact(
        &self,
        _: &ArtifactWriteRequest,
    ) -> Result<ArtifactWriteOutcome, HostError> {
        Err(HostError::new(HostErrorCode::InvalidInput, "unused"))
    }

    async fn delete_artifact(
        &self,
        _: &ArtifactDeleteRequest,
    ) -> Result<ArtifactDeleteOutcome, HostError> {
        Err(HostError::new(HostErrorCode::InvalidInput, "unused"))
    }

    async fn write_skill(&self, _: &SkillWriteRequest) -> Result<SkillWriteOutcome, HostError> {
        Err(HostError::new(HostErrorCode::InvalidInput, "unused"))
    }

    async fn write_project_context(
        &self,
        _: &ProjectContextWriteRequest,
    ) -> Result<ProjectContextWriteOutcome, HostError> {
        Err(HostError::new(HostErrorCode::InvalidInput, "unused"))
    }
}

/// Objects by name, and the text the document reader answers.
#[derive(Default)]
struct Objects {
    files: Mutex<BTreeMap<String, Vec<u8>>>,
    text: Mutex<Option<Result<String, TextExtractionFailure>>>,
    reads: Mutex<usize>,
}

#[async_trait]
impl OfficeToolHost for Objects {
    async fn read_object(
        &self,
        _: &str,
        name: &str,
        max_bytes: u64,
    ) -> Result<Vec<u8>, OfficeHostError> {
        *self.reads.lock().expect("reads") += 1;
        let files = self.files.lock().expect("files");
        let bytes = files
            .get(name)
            .ok_or_else(|| OfficeHostError::new(OfficeFailure::NotFound, "missing"))?;
        if bytes.len() as u64 > max_bytes {
            return Err(OfficeHostError::new(OfficeFailure::TooLarge, "big"));
        }
        Ok(bytes.clone())
    }

    async fn write_object(
        &self,
        _: &str,
        _: &str,
        _: &str,
        _: Vec<u8>,
        _: bool,
    ) -> Result<OfficeObjectWritten, OfficeHostError> {
        Err(OfficeHostError::new(OfficeFailure::Unsupported, "unused"))
    }

    async fn complete(&self, _: OfficeModelRequest) -> Result<String, OfficeHostError> {
        Err(OfficeHostError::new(OfficeFailure::NoModel, "unused"))
    }

    fn can_read_text(&self, name: &str) -> Result<(), TextExtractionFailure> {
        let readable = std::path::Path::new(name)
            .extension()
            .is_some_and(|ext| ext.eq_ignore_ascii_case("pdf") || ext.eq_ignore_ascii_case("txt"));
        if readable {
            Ok(())
        } else {
            Err(TextExtractionFailure::Unsupported)
        }
    }

    async fn extract_text(&self, _: &str, _: Vec<u8>) -> Result<String, TextExtractionFailure> {
        self.text
            .lock()
            .expect("text")
            .clone()
            .unwrap_or(Err(TextExtractionFailure::Unreadable))
    }

    async fn object_size(&self, _: &str, name: &str) -> Result<Option<u64>, OfficeHostError> {
        Ok(self
            .files
            .lock()
            .expect("files")
            .get(name)
            .map(|bytes| bytes.len() as u64))
    }
}

struct Rig {
    read_file: Arc<dyn Tool>,
    store: Arc<Store>,
    objects: Arc<Objects>,
}

async fn rig(main: Main, vision: bool, office: bool) -> Rig {
    let store = Arc::new(Store {
        main,
        reads: Mutex::new(0),
    });
    let objects = Arc::new(Objects::default());
    let mut authority = ArtifactToolAuthority::new(store.clone()).with_image_input(vision);
    if office {
        authority = authority.with_office(objects.clone() as Arc<dyn OfficeToolHost>);
    }
    let settings = json!({"bucket": "docs", "selected_tools": ["read_file"]});
    let config =
        ArtifactToolkitConfig::parse(settings.as_object().expect("settings")).expect("config");
    let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
    let toolset = build_artifact_toolset("files", &config, &policy, &authority).expect("toolset");
    let context: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("artifact-binary"));
    let tools = toolset.tools(context).await.expect("tools");
    let read_file = tools
        .into_iter()
        .find(|tool| tool.name() == "read_file")
        .expect("read_file");
    Rig {
        read_file,
        store,
        objects,
    }
}

impl Rig {
    fn put(&self, name: &str, bytes: &[u8]) {
        self.objects
            .files
            .lock()
            .expect("files")
            .insert(name.to_owned(), bytes.to_vec());
    }

    fn extracts(&self, answer: Result<String, TextExtractionFailure>) {
        *self.objects.text.lock().expect("text") = Some(answer);
    }

    async fn read(&self, arguments: Value) -> Value {
        let context: Arc<dyn ToolContext> = Arc::new(
            SimpleToolContext::new("artifact-binary")
                .with_session_id("session")
                .with_function_call_id("call"),
        );
        self.read_file
            .execute(context, arguments)
            .await
            .unwrap_or_else(|error| panic!("read_file returned an error: {error}"))
    }

    async fn says(&self, arguments: Value) -> String {
        match self.read(arguments).await {
            Value::String(text) => text,
            other => panic!("answered {other}, not text"),
        }
    }
}

#[tokio::test]
async fn an_image_is_shown_to_a_model_that_can_see_it() {
    let rig = rig(Main::NotText, true, true).await;
    rig.put("pic.png", PNG);
    let result = rig.read(json!({"filename": "pic.png"})).await;
    assert_eq!(result["kind"], image_result::IMAGE_KIND);
    assert_eq!(result["mime"], "image/png");
    assert_eq!(result["bytes"], PNG.len());
    assert_eq!(result["path"], "/docs/pic.png");
    assert!(result[image_result::IMAGE_FIELD].is_string());
}

#[tokio::test]
async fn an_image_for_a_model_that_cannot_see_images_says_why_and_downloads_nothing() {
    let rig = rig(Main::NotText, false, true).await;
    rig.put("pic.png", PNG);
    let text = rig.says(json!({"filename": "pic.png"})).await;
    assert!(
        text.contains("model of this run cannot see images"),
        "{text}"
    );
    assert_eq!(*rig.objects.reads.lock().expect("reads"), 0);
}

#[tokio::test]
async fn the_type_comes_from_the_content_not_the_name() {
    let rig = rig(Main::NotText, true, true).await;
    rig.put("looks-like.png", PDF);
    let text = rig.says(json!({"filename": "looks-like.png"})).await;
    assert!(
        text.contains("is not a PNG, JPEG, GIF or WebP image"),
        "{text}"
    );
}

#[tokio::test]
async fn an_unnamed_file_that_is_an_image_is_recognised_by_its_content() {
    let rig = rig(Main::NotText, true, true).await;
    rig.put("scan-without-extension", PNG);
    let result = rig
        .read(json!({"filename": "scan-without-extension"}))
        .await;
    assert_eq!(result["kind"], image_result::IMAGE_KIND);
}

#[tokio::test]
async fn an_image_of_exactly_the_limit_is_shown_and_one_byte_more_is_not() {
    let rig = rig(Main::NotText, true, true).await;
    let mut exact = PNG.to_vec();
    exact.resize(image_result::MAX_READ_IMAGE_BYTES, 0);
    rig.put("exact.png", &exact);
    let result = rig.read(json!({"filename": "exact.png"})).await;
    assert_eq!(result["kind"], image_result::IMAGE_KIND);
    assert_eq!(result["bytes"], exact.len());
    let mut over = exact;
    over.push(0);
    rig.put("over.png", &over);
    let text = rig.says(json!({"filename": "over.png"})).await;
    assert!(text.contains(&format!("{} bytes", over.len())), "{text}");
}

#[tokio::test]
async fn an_image_over_the_limit_is_refused_with_its_size() {
    let rig = rig(Main::PastCeiling, true, true).await;
    let mut big = PNG.to_vec();
    big.resize(image_result::MAX_READ_IMAGE_BYTES + 1, 0);
    rig.put("big.png", &big);
    let text = rig.says(json!({"filename": "big.png"})).await;
    assert!(text.contains(&format!("{} bytes", big.len())), "{text}");
    assert!(text.contains("smaller image"), "{text}");
}

#[tokio::test]
async fn a_pdf_is_read_as_text_through_the_document_reader() {
    let rig = rig(Main::NotText, false, true).await;
    rig.put("report.pdf", PDF);
    rig.extracts(Ok("line one\nline two\nline three\n".to_owned()));
    let text = rig.says(json!({"filename": "report.pdf"})).await;
    assert!(
        text.starts_with("[text extracted from report.pdf"),
        "{text}"
    );
    assert!(text.contains("line two"), "{text}");
}

#[tokio::test]
async fn a_pdf_past_mains_byte_ceiling_is_read_too() {
    let rig = rig(Main::PastCeiling, false, true).await;
    rig.put("big.pdf", PDF);
    rig.extracts(Ok("first\nsecond\n".to_owned()));
    let text = rig.says(json!({"filename": "big.pdf"})).await;
    assert!(text.contains("second"), "{text}");
}

#[tokio::test]
async fn a_line_range_applies_to_a_documents_text() {
    let rig = rig(Main::NotText, false, true).await;
    rig.put("report.pdf", PDF);
    rig.extracts(Ok("one\ntwo\nthree\n".to_owned()));
    let text = rig
        .says(json!({"filename": "report.pdf", "start_line": 2, "end_line": 2}))
        .await;
    assert!(text.ends_with("two\n"), "{text}");
    assert!(!text.contains("three"), "{text}");
}

#[tokio::test]
async fn a_scanned_pdf_says_it_has_no_text() {
    let rig = rig(Main::NotText, false, true).await;
    rig.put("scan.pdf", PDF);
    rig.extracts(Ok("  \n".to_owned()));
    let text = rig.says(json!({"filename": "scan.pdf"})).await;
    assert!(text.contains("holds no text"), "{text}");
    assert!(text.contains("scanned"), "{text}");
}

#[tokio::test]
async fn a_document_the_reader_refuses_names_the_cause() {
    let rig = rig(Main::NotText, false, true).await;
    rig.put("locked.pdf", PDF);
    rig.extracts(Err(TextExtractionFailure::Unreadable));
    let text = rig.says(json!({"filename": "locked.pdf"})).await;
    assert!(
        text.contains("encrypted, damaged, or holds no text"),
        "{text}"
    );
}

#[tokio::test]
async fn a_text_over_the_cap_is_refused_in_the_structured_shape() {
    let rig = rig(Main::NotText, false, true).await;
    rig.put("long.pdf", PDF);
    rig.extracts(Ok("x".repeat(200_001)));
    let result = rig.read(json!({"filename": "long.pdf"})).await;
    assert_eq!(result["__result_status__"], "content_too_large");
    assert_eq!(result["context"]["actual_chars"], 200_001);
}

#[tokio::test]
async fn a_large_text_file_keeps_its_own_refusal_and_fetches_nothing() {
    let rig = rig(Main::PastCeiling, true, true).await;
    rig.put("huge.txt", b"text");
    let result = rig.read(json!({"filename": "huge.txt"})).await;
    assert_eq!(result["__result_status__"], "content_too_large");
    assert_eq!(*rig.objects.reads.lock().expect("reads"), 0);
}

#[tokio::test]
async fn without_a_reader_a_binary_file_is_refused_in_a_sentence() {
    let rig = rig(Main::NotText, true, false).await;
    let text = rig.says(json!({"filename": "report.pdf"})).await;
    assert!(text.contains("empty or not text"), "{text}");
    assert!(text.contains("no reader"), "{text}");
    assert_eq!(*rig.store.reads.lock().expect("reads"), 1);
}
