use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_rust::tool::SimpleToolContext;
use adk_rust::{ReadonlyContext, Tool, Toolset};
use serde_json::{Map, Value, json};

use super::ToolAdmissionPolicy;
use super::families::artifact::ArtifactToolAuthority;
use super::families::artifact::config::{ArtifactConfigErrorCode, ArtifactToolkitConfig};
use super::families::artifact::tools::build_artifact_toolset;
use crate::protocol::control::test_runtime_context_authority;
use crate::transport::input_content::content_fake::{
    ContextAnswer, ContextCall, ContextRoutes, Routes,
};
use crate::transport::platform_client::PlatformClient;
use crate::transport::platform_writer::ClaimPlatformWriter;
use crate::transport::runtime_context::{RuntimeContextClient, RuntimeContextConfig};

/// The SDK's own names, which the stored `selected_tools` of every artifact
/// toolkit created through the product's form carries.
const SDK_TOOL_NAMES: &[&str] = &[
    "list_files",
    "create_file",
    "read_file",
    "read_multiple_files",
    "get_file_metadata",
    "delete_file",
    "append_data",
    "create_new_bucket",
];

pub(crate) struct FixtureRpc {
    body: Mutex<String>,
    paths: Mutex<Vec<String>>,
    /// The request documents the tools actually sent. The bucket and the key
    /// are IN the document, not in the route, so a test about which object a
    /// call addresses has nothing to assert without them.
    requests: Mutex<Vec<Value>>,
}

#[tonic::async_trait]
impl ContextRoutes for FixtureRpc {
    async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, tonic::Status> {
        self.paths.lock().expect("fixture paths").push(call.route);
        if let Ok(parsed) = serde_json::from_slice::<Value>(&call.body) {
            self.requests.lock().expect("fixture requests").push(parsed);
        }
        let raw = self.body.lock().expect("fixture body").clone();
        Ok(ContextAnswer::Json(raw.into_bytes()))
    }
}

fn authority(body: &str) -> (ArtifactToolAuthority, Arc<FixtureRpc>) {
    let rpc = Arc::new(FixtureRpc {
        body: Mutex::new(body.to_owned()),
        paths: Mutex::new(Vec::new()),
        requests: Mutex::new(Vec::new()),
    });
    let client = RuntimeContextClient::with_rpc(
        Routes(FixtureRpcHandle(Arc::clone(&rpc))),
        RuntimeContextConfig {
            origin: "https://content.internal:443".to_owned(),
            deadline: Duration::from_secs(1),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("fixture runtime-context client");
    (
        ArtifactToolAuthority::new(Arc::new(ClaimPlatformWriter::new(
            Arc::new(PlatformClient::new(Arc::new(client))),
            Arc::new(test_runtime_context_authority()),
        ))),
        rpc,
    )
}

struct FixtureRpcHandle(Arc<FixtureRpc>);

#[tonic::async_trait]
impl ContextRoutes for FixtureRpcHandle {
    async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, tonic::Status> {
        self.0.answer(call).await
    }
}

fn settings(selected_tools: &[&str]) -> Map<String, Value> {
    json!({"bucket": "agent-artifacts", "selected_tools": selected_tools})
        .as_object()
        .expect("artifact settings fixture")
        .clone()
}

fn policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("artifact policy fixture"))
}

fn context() -> Arc<SimpleToolContext> {
    Arc::new(
        SimpleToolContext::new("artifact-tool-test")
            .with_session_id("session-1")
            .with_function_call_id("call-1"),
    )
}

pub(crate) async fn tools_of(
    body: &str,
    selected: &[&str],
) -> (Vec<Arc<dyn Tool>>, Arc<FixtureRpc>) {
    let (authority, rpc) = authority(body);
    let config = ArtifactToolkitConfig::parse(&settings(selected)).expect("artifact configuration");
    let toolset =
        build_artifact_toolset("files", &config, &policy(), &authority).expect("artifact toolset");
    let readonly: Arc<dyn ReadonlyContext> = context();
    let tools = toolset.tools(readonly).await.expect("artifact tools");
    (tools, rpc)
}

/// The stored catalogue is the SDK's and it names tools this runtime does not
/// serve yet. Those names must SELECT NOTHING rather than refuse the whole
/// configuration: refusing would fail materialization for every toolkit the
/// product's own form creates, which is the dead-agent outcome #906 is about.
#[tokio::test]
async fn the_sdk_catalogue_selects_what_this_runtime_serves_and_refuses_nothing() {
    let (tools, _rpc) = tools_of("{}", SDK_TOOL_NAMES).await;
    let mut names = tools.iter().map(|tool| tool.name()).collect::<Vec<_>>();
    names.sort_unstable();
    assert_eq!(
        names,
        [
            "append_data",
            "create_file",
            "create_new_bucket",
            "delete_file",
            "get_file_metadata",
            "list_files",
            "read_file",
            "read_multiple_files"
        ]
    );

    // An empty selection is every tool this runtime implements — the
    // convention every other family follows.
    let (all, _rpc) = tools_of("{}", &[]).await;
    assert_eq!(all.len(), 10);

    // And a selection that names only one binds only that one, so an author
    // who narrowed the toolkit keeps their narrowing.
    let (one, _rpc) = tools_of("{}", &["read_file"]).await;
    assert_eq!(one.len(), 1);
    assert_eq!(one[0].name(), "read_file");
}

/// The argument names are the SDK's, so a prompt written against the Python
/// worker ports unchanged. `filename` in particular is what every ported
/// onetest case scripts.
#[tokio::test]
async fn the_argument_names_are_the_sdks() {
    let (tools, _rpc) = tools_of("{}", &[]).await;
    for tool in &tools {
        let schema = tool
            .parameters_schema()
            .expect("every artifact tool has an argument schema");
        let properties = schema["properties"]
            .as_object()
            .expect("argument schema properties");
        assert!(
            properties.contains_key("bucket_name"),
            "{} must accept the SDK's bucket override",
            tool.name()
        );
        match tool.name() {
            "list_files" => {
                assert!(properties.contains_key("folder"));
                assert!(properties.contains_key("recursive"));
            }
            "create_file" => {
                assert!(properties.contains_key("filename"));
                assert!(properties.contains_key("filedata"));
            }
            // The tools the SDK adds through its file-operation decorator name
            // the path `file_path`/`file_paths`, and the bucket tool takes none.
            "grep_file" | "edit_file" => {
                assert!(properties.contains_key("file_path"));
            }
            "read_multiple_files" => assert!(properties.contains_key("file_paths")),
            "get_file_metadata" => {
                assert!(properties.contains_key("filename"));
                assert!(properties.contains_key("filepath"));
            }
            "create_new_bucket" => {
                assert!(properties.contains_key("expiration_measure"));
                assert!(properties.contains_key("expiration_value"));
            }
            other => assert!(
                properties.contains_key("filename"),
                "{other} must take the SDK's `filename`"
            ),
        }
    }
}

/// A read within the cap comes back as the file's TEXT, and the call reaches
/// the claim-bound route rather than any public endpoint.
#[tokio::test]
async fn a_read_within_the_cap_returns_the_files_text() {
    let body = json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "name": "notes.txt",
        "media_type": "text/plain",
        "byte_length": 11,
        "char_length": 11,
        "total_lines": 1,
        "max_chars": 200_000,
        "over_limit": false,
        "content": "TOKEN-VALUE",
    })
    .to_string();
    let (tools, rpc) = tools_of(&body, &["read_file"]).await;

    let answer = tools[0]
        .execute(context(), json!({"filename": "/notes.txt"}))
        .await
        .expect("artifact read");

    assert_eq!(answer, json!("TOKEN-VALUE"));
    assert_eq!(
        rpc.paths.lock().expect("fixture paths").as_slice(),
        ["artifacts/read"]
    );
}

/// A read over the cap comes back as the SDK's own structured refusal, which
/// NAMES the limit and the actual size. A refusal that named neither would
/// leave the model unable to choose a slice that fits, and one that carried
/// the file as well would not be a cap at all.
#[tokio::test]
async fn a_read_over_the_cap_is_refused_with_the_limit_it_enforced() {
    let body = json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "name": "big.txt",
        "media_type": "text/plain",
        "byte_length": 300_000,
        "char_length": 300_000,
        "total_lines": 4_167,
        "max_chars": 200_000,
        "over_limit": true,
        "content": "",
    })
    .to_string();
    let (tools, _rpc) = tools_of(&body, &["read_file"]).await;

    let answer = tools[0]
        .execute(context(), json!({"filename": "big.txt"}))
        .await
        .expect("artifact read");

    assert_eq!(answer["__result_status__"], json!("content_too_large"));
    assert_eq!(answer["read_limits"]["max_output_chars"], json!(200_000));
    assert_eq!(answer["context"]["actual_chars"], json!(300_000));
    assert_eq!(answer["total_lines"], json!(4_167));
    let rendered = answer.to_string();
    assert!(rendered.contains("200000"));
    assert!(!rendered.contains("\"content\""));
}

/// A write answers with the stored path, which is what the model has to tell
/// the user — and what a following `read_file` can be given verbatim.
#[tokio::test]
async fn a_write_answers_with_the_stored_path() {
    let body = json!({
        "schema_version": "elitea.runtime.artifact-write.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "name": "notes.txt",
        "media_type": "text/plain",
        "byte_length": 4,
    })
    .to_string();
    let (tools, _rpc) = tools_of(&body, &["create_file"]).await;

    let answer = tools[0]
        .execute(
            context(),
            json!({"filename": "notes.txt", "filedata": "data"}),
        )
        .await
        .expect("artifact write");

    assert!(
        answer
            .as_str()
            .is_some_and(|text| text.contains("/agent-artifacts/notes.txt")),
        "unexpected write answer: {answer}"
    );
}

/// A malformed argument is answered, never raised: an `AdkError` here would
/// abort the turn and discard the conversation that produced the request,
/// which is the rule every tool in this family follows.
#[tokio::test]
async fn a_missing_argument_is_answered_rather_than_failing_the_turn() {
    let (tools, rpc) = tools_of("{}", &["read_file"]).await;

    let answer = tools[0]
        .execute(context(), json!({"filename": "   "}))
        .await
        .expect("a missing argument must not fail the turn");

    assert!(
        answer
            .as_str()
            .is_some_and(|text| text.contains("filename"))
    );
    assert!(
        rpc.paths.lock().expect("fixture paths").is_empty(),
        "a malformed call must not reach the claim-bound route"
    );
}

/// The configuration is bounded and the bucket must be a name the platform can
/// actually address: a toolkit configured with one it cannot builds tools that
/// could only ever fail.
#[test]
fn the_configuration_is_bounded_and_the_bucket_addressable() {
    let parsed = ArtifactToolkitConfig::parse(&settings(&["read_file", "read_file"]))
        .expect("valid artifact configuration");
    assert_eq!(parsed.bucket(), "agent-artifacts");
    assert_eq!(parsed.selected_tools().len(), 1);

    // A missing or unusable bucket is its own code: the run skips the
    // toolkit and names the setting instead of failing every turn.
    for (invalid, code) in [
        (
            json!({"selected_tools": []}),
            ArtifactConfigErrorCode::BucketName,
        ),
        (
            json!({"bucket": "", "selected_tools": []}),
            ArtifactConfigErrorCode::BucketName,
        ),
        (
            json!({"bucket": "Bad-Bucket", "selected_tools": []}),
            ArtifactConfigErrorCode::BucketName,
        ),
        (
            json!({"bucket": "a", "selected_tools": []}),
            ArtifactConfigErrorCode::BucketName,
        ),
        (
            json!({"bucket": "agent-artifacts", "selected_tools": "read_file"}),
            ArtifactConfigErrorCode::InvalidConfiguration,
        ),
    ] {
        let object = invalid.as_object().expect("invalid artifact fixture");
        let Err(error) = ArtifactToolkitConfig::parse(object) else {
            panic!("a malformed artifact configuration must not parse: {invalid}");
        };
        assert_eq!(error.code(), code, "{invalid}");
    }

    let oversized = json!({"bucket": "b".repeat(64), "selected_tools": []});
    let Err(error) =
        ArtifactToolkitConfig::parse(oversized.as_object().expect("oversized fixture"))
    else {
        panic!("an oversized bucket name must not parse");
    };
    assert_eq!(error.code(), ArtifactConfigErrorCode::ResourceExhausted);
}

/* ── #984: the SDK's `/{bucket}/{filename}` form ───────────────────────── */

/// The read body a fixture answers with, for a file under `name`.
fn read_body(bucket: &str, name: &str) -> String {
    json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": bucket,
        "name": name,
        "media_type": "application/pdf",
        "byte_length": 11,
        "char_length": 11,
        "total_lines": 1,
        "max_chars": 200_000,
        "over_limit": false,
        "content": "TOKEN-VALUE",
    })
    .to_string()
}

fn sent_request(rpc: &FixtureRpc) -> Value {
    rpc.requests
        .lock()
        .expect("fixture requests")
        .first()
        .cloned()
        .expect("the tool must have sent a request")
}

/// AN ATTACHED FILE IS READ FROM THE BUCKET THE HEADER NAMED.
///
/// Admission renders `filepath: /{bucket}/{name}` on every attachment and
/// tells the model a file-reading tool can open it (elitea-main
/// internal/application/agentexecution/attachments.go). The native `read_file`
/// took only `filename` and merely trimmed the leading slash, so that value
/// became the key `chat-attachments/<uuid>/report.pdf` INSIDE the toolkit's
/// own bucket — a 404 for a file that was right there, while the python SDK
/// read it perfectly well through its own `filepath` parameter.
#[tokio::test]
async fn a_bucket_qualified_filepath_reads_from_that_bucket() {
    let (tools, rpc) = tools_of(
        &read_body("chat-attachments", "conv-9/report.pdf"),
        &["read_file"],
    )
    .await;

    let answer = tools[0]
        .execute(
            context(),
            json!({"filepath": "/chat-attachments/conv-9/report.pdf"}),
        )
        .await
        .expect("artifact read");

    assert_eq!(answer, json!("TOKEN-VALUE"));
    let sent = sent_request(&rpc);
    assert_eq!(
        sent["bucket"],
        json!("chat-attachments"),
        "the filepath's FIRST segment is the bucket, not part of the key"
    );
    assert_eq!(
        sent["name"],
        json!("conv-9/report.pdf"),
        "everything after the first segment is the key, folders included"
    );
}

/// `filepath` OUTRANKS `bucket_name`, exactly as the SDK's own precedence does
/// (`if filepath: ... bucket_name = extracted`): the path names a bucket, so a
/// stale override beside it must not redirect the read.
#[tokio::test]
async fn a_filepath_outranks_a_bucket_name_argument() {
    let (tools, rpc) = tools_of(&read_body("chat-attachments", "a.pdf"), &["read_file"]).await;

    tools[0]
        .execute(
            context(),
            json!({"filepath": "/chat-attachments/a.pdf", "bucket_name": "somewhere-else"}),
        )
        .await
        .expect("artifact read");

    assert_eq!(sent_request(&rpc)["bucket"], json!("chat-attachments"));
}

/// A PLAIN `filename` KEEPS ITS FOLDERS. This is the half that must NOT change:
/// the SDK does `filename.lstrip('/')` and nothing more, so `/reports/q3.md` is
/// an ordinary key with a folder in it and splitting a "bucket" off its front
/// would send the read somewhere the model never named.
#[tokio::test]
async fn a_plain_filename_is_a_key_in_the_configured_bucket() {
    let (tools, rpc) = tools_of(
        &read_body("agent-artifacts", "reports/q3.md"),
        &["read_file"],
    )
    .await;

    tools[0]
        .execute(context(), json!({"filename": "/reports/q3.md"}))
        .await
        .expect("artifact read");

    let sent = sent_request(&rpc);
    assert_eq!(sent["bucket"], json!("agent-artifacts"));
    assert_eq!(sent["name"], json!("reports/q3.md"));
}

/// A `filepath` with no second segment names no file. Answered to the model,
/// never raised, and it must not reach the claim-bound route with a guessed
/// bucket.
#[tokio::test]
async fn a_filepath_without_a_key_is_answered_rather_than_guessed() {
    let (tools, rpc) = tools_of(&read_body("agent-artifacts", "x"), &["read_file"]).await;

    let answer = tools[0]
        .execute(context(), json!({"filepath": "/chat-attachments/"}))
        .await
        .expect("a malformed filepath must not fail the turn");

    assert!(
        answer
            .as_str()
            .is_some_and(|text| text.contains("filepath")),
        "the refusal must name the argument it refused: {answer:?}"
    );
    assert!(
        rpc.paths.lock().expect("fixture paths").is_empty(),
        "a malformed call must not reach the claim-bound route"
    );
}

/// `read_file` ADVERTISES `filepath`, because a parameter the model is never
/// shown is a parameter it never sends — which is how the SDK's own tool
/// descriptions get the form right and this one did not.
#[tokio::test]
async fn read_file_advertises_the_sdks_filepath_argument() {
    let (tools, _rpc) = tools_of("{}", &["read_file"]).await;
    let schema = tools[0]
        .parameters_schema()
        .expect("read_file has an argument schema");
    let properties = schema["properties"]
        .as_object()
        .expect("argument schema properties");
    assert!(properties.contains_key("filepath"));
    assert!(properties.contains_key("filename"));
}

#[tokio::test]
async fn every_tool_keeps_the_sdk_contract() {
    let (tools, _rpc) = tools_of("{}", &[]).await;
    super::sdk_conformance::assert_sdk_conformance("artifact", &tools);
}

fn text_body(content: &str, lines: u64) -> String {
    json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "name": "notes.txt",
        "media_type": "text/plain",
        "byte_length": content.len(),
        "char_length": content.len(),
        "total_lines": lines,
        "max_chars": 200_000,
        "over_limit": false,
        "content": content,
    })
    .to_string()
}

/// The SDK's partial read: `start_line`/`end_line`, 1-indexed and inclusive.
/// The range travels to main in the read request (#3374) and main answers
/// with just those lines; the tool returns them as they came.
#[tokio::test]
async fn a_line_range_is_sent_to_main_and_its_lines_returned() {
    let (tools, rpc) = tools_of(&text_body("two\nthree\n", 4), &["read_file"]).await;
    let slice = tools[0]
        .execute(
            context(),
            json!({"filename": "notes.txt", "start_line": 2, "end_line": 3}),
        )
        .await
        .expect("artifact read");
    assert_eq!(slice, json!("two\nthree\n"));
    let sent = sent_request(&rpc);
    assert_eq!(sent["start_line"], json!(2));
    assert_eq!(sent["end_line"], json!(3));

    // A whole-file read sends no range at all (main decodes strictly).
    let (tools, rpc) = tools_of(&text_body("all of it", 1), &["read_file"]).await;
    tools[0]
        .execute(context(), json!({"filename": "notes.txt"}))
        .await
        .expect("artifact read");
    let sent = sent_request(&rpc);
    assert!(
        sent.get("start_line").is_none() && sent.get("end_line").is_none(),
        "{sent}"
    );

    // An empty answer to a range is the empty range, with the line count.
    let (tools, _) = tools_of(&text_body("", 4), &["read_file"]).await;
    let empty = tools[0]
        .execute(context(), json!({"filename": "notes.txt", "start_line": 9}))
        .await
        .expect("artifact read");
    assert!(
        empty
            .as_str()
            .is_some_and(|text| text.contains("has 4 lines")),
        "{empty}"
    );
}

/// #3374, the journey's case: lines 1 to 3 of a 292,478-character file. Main
/// serves the three lines (the cap applies to the slice); before, the tool
/// asked for the whole file and answered `content_too_large`.
#[tokio::test]
async fn a_line_range_of_a_file_over_the_cap_returns_the_lines() {
    let lines = "First: qa5\nline 00002 of the file padding padding\nline 00003 of the file padding padding\n";
    let body = json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "name": "qa5-xlarge.txt",
        "media_type": "text/plain",
        "byte_length": 292_478,
        "char_length": 292_478,
        "total_lines": 7_500,
        "max_chars": 200_000,
        "over_limit": false,
        "content": lines,
    })
    .to_string();
    let (tools, rpc) = tools_of(&body, &["read_file"]).await;
    let answer = tools[0]
        .execute(
            context(),
            json!({"filename": "qa5-xlarge.txt", "start_line": 1, "end_line": 3}),
        )
        .await
        .expect("artifact read");
    assert_eq!(answer, json!(lines));
    let sent = sent_request(&rpc);
    assert_eq!(
        (sent["start_line"].clone(), sent["end_line"].clone()),
        (json!(1), json!(3))
    );

    // A slice still over the cap names the range it was asked for.
    let over = body
        .replace("\"over_limit\":false", "\"over_limit\":true")
        .replace(&serde_json::to_string(lines).expect("json"), "\"\"");
    let (tools, _) = tools_of(&over, &["read_file"]).await;
    let refused = tools[0]
        .execute(
            context(),
            json!({"filename": "qa5-xlarge.txt", "start_line": 1, "end_line": 7_000}),
        )
        .await
        .expect("artifact read");
    assert_eq!(refused["__result_status__"], json!("content_too_large"));
    assert_eq!(
        refused["context"]["requested"],
        json!("start_line=1, end_line=7000")
    );
}

/// A ranged read of a file past the byte ceiling main reads at all comes back
/// unmeasured (`char_length` 0). No range of it is readable, so the answer
/// says that, instead of a `content_too_large` naming the range that would
/// send the model after smaller and smaller slices.
#[tokio::test]
async fn a_ranged_read_of_a_file_main_will_not_read_says_no_range_helps() {
    let body = json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "name": "huge.log",
        "media_type": "text/plain",
        "byte_length": 1_048_576,
        "char_length": 0,
        "total_lines": 0,
        "max_chars": 200_000,
        "over_limit": true,
        "content": "",
    })
    .to_string();
    let (tools, _) = tools_of(&body, &["read_file", "read_multiple_files"]).await;
    let read_file = tools
        .iter()
        .find(|tool| tool.name() == "read_file")
        .expect("read_file");
    let answer = read_file
        .execute(
            context(),
            json!({"filename": "huge.log", "start_line": 1, "end_line": 3}),
        )
        .await
        .expect("artifact read");
    let text = answer.as_str().expect("a sentence");
    assert!(text.contains("not even a line range"), "{text}");
    assert!(text.contains("1048576 bytes"), "{text}");
    let batch = tools
        .iter()
        .find(|tool| tool.name() == "read_multiple_files")
        .expect("read_multiple_files")
        .execute(
            context(),
            json!({"file_paths": ["huge.log"], "offset": 1, "limit": 3}),
        )
        .await
        .expect("artifact batch read");
    assert!(
        batch["huge.log"]
            .as_str()
            .is_some_and(|text| text.contains("not even a line range")),
        "{batch}"
    );
}

/// #3376: `create_file` answers with the SDK's JSON text. The chat's file
/// item is found by its `filepath` key (apps/elitea-web toolArtifactRefs).
#[tokio::test]
async fn create_file_answers_with_the_filepath_the_chat_reads() {
    let body = json!({
        "schema_version": "elitea.runtime.artifact-write.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "name": "qa5-note.md",
        "media_type": "text/markdown",
        "byte_length": 11,
    })
    .to_string();
    let (tools, _) = tools_of(&body, &["create_file"]).await;
    let answer = tools[0]
        .execute(
            context(),
            json!({"filename": "qa5-note.md", "filedata": "# QA5 note\n"}),
        )
        .await
        .expect("artifact write");
    let text = answer.as_str().expect("JSON text, as the SDK returns");
    let parsed: Value = serde_json::from_str(text).expect("create_file answers JSON");
    assert_eq!(parsed["filepath"], json!("/agent-artifacts/qa5-note.md"));
    assert_eq!(parsed["filename"], json!("qa5-note.md"));
    assert_eq!(parsed["bucket"], json!("agent-artifacts"));
    assert_eq!(
        parsed["message"],
        json!("File 'qa5-note.md' created successfully")
    );
}

/// #3381: main's delete is idempotent and says `deleted: false` when nothing
/// was there; the tool tells the model the file does not exist.
#[tokio::test]
async fn delete_file_reads_mains_deleted_flag() {
    let answer_for = |deleted: bool| {
        json!({
            "schema_version": "elitea.runtime.artifact-delete.v1",
            "project_id": "00000000-0000-0000-0000-000000000017",
            "bucket": "agent-artifacts",
            "name": "qa5-ghost.txt",
            "deleted": deleted,
        })
        .to_string()
    };
    let (tools, _) = tools_of(&answer_for(false), &["delete_file"]).await;
    let ghost = tools[0]
        .execute(context(), json!({"filename": "qa5-ghost.txt"}))
        .await
        .expect("a missing file is an answer, not a failed turn");
    let ghost = ghost.as_str().expect("text");
    assert!(ghost.contains("does not exist"), "{ghost}");
    assert!(!ghost.contains("deleted successfully"), "{ghost}");

    let (tools, _) = tools_of(&answer_for(true), &["delete_file"]).await;
    let real = tools[0]
        .execute(context(), json!({"filename": "qa5-ghost.txt"}))
        .await
        .expect("artifact delete");
    assert_eq!(real, json!("File \"qa5-ghost.txt\" deleted successfully."));
}

/// The SDK's document options are accepted, and the answer says they were
/// not applied rather than passing the whole file off as the slice asked for.
/// A false `is_capture_image` (what models send by default) is no option at all.
#[tokio::test]
async fn document_options_are_accepted_and_named_when_not_applied() {
    let (tools, _) = tools_of(&text_body("all of it", 1), &["read_file"]).await;
    let plain = tools[0]
        .execute(
            context(),
            json!({"filename": "notes.txt", "is_capture_image": false, "page_number": null}),
        )
        .await
        .expect("artifact read");
    assert_eq!(plain, json!("all of it"));
    let noted = tools[0]
        .execute(
            context(),
            json!({"filename": "notes.txt", "page_number": 2, "sheet_name": "S"}),
        )
        .await
        .expect("artifact read");
    assert_eq!(
        noted,
        json!(
            "[page_number, sheet_name not applied: this runtime returns the file's text as a whole]\nall of it"
        )
    );
}

/// Copy mode (filepath, no filedata) copies a file the platform returns whole:
/// one over the read limit comes back without content and is refused with a
/// sentence, never written empty.
#[tokio::test]
async fn copying_a_file_over_the_read_limit_is_refused_not_written_empty() {
    let over = json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "reports",
        "name": "big.csv",
        "media_type": "text/csv",
        "byte_length": 900_000,
        "char_length": 900_000,
        "total_lines": 9_000,
        "max_chars": 200_000,
        "over_limit": true,
        "content": "",
    })
    .to_string();
    let (tools, rpc) = tools_of(&over, &["create_file"]).await;
    let answer = tools[0]
        .execute(
            context(),
            json!({"filename": "copy.csv", "filepath": "/reports/big.csv"}),
        )
        .await
        .expect("artifact copy");
    assert!(
        answer
            .as_str()
            .is_some_and(|text| text.contains("larger than this runtime copies")),
        "{answer}"
    );
    assert_eq!(
        rpc.paths.lock().expect("fixture paths").len(),
        1,
        "read, and no write"
    );
}
