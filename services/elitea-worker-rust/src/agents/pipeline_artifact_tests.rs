//! Direct `toolkit` nodes on an attached `artifact` toolkit (#906 follow-up).
//!
//! The artifact family's authority is the live execution claim, not a frozen
//! credential, so the pipeline assembler has to lend that claim exactly as the
//! ordinary agent path does. Before this, the family was skipped as
//! unsupported, the node's toolset never existed, and the run was refused as
//! "a pipeline direct tool node references a tool outside its frozen scope".

use super::*;

/// The YAML of the browser-created pipeline that was refused (version 191 of
/// the reference stack), unchanged.
const ARTIFACT_PIPELINE: &str = "state:
  input: {type: str}
  messages: {type: list}
  created: {type: dict}
  listing: {type: dict}
entry_point: mk
nodes:
  - id: mk
    type: toolkit
    toolkit_name: test
    tool: create_file
    input_mapping:
      filename: {type: fixed, value: verify-1ab920d-edge.txt}
      filedata: {type: fixed, value: edge identity ok}
    output: [created]
    transition: ls
  - id: ls
    type: toolkit
    toolkit_name: test
    tool: list_files
    input_mapping: {}
    output: [listing]
    transition: END
";

const ARTIFACT_LIST_PIPELINE: &str = "state:
  input: {type: str}
  messages: {type: list}
  listing: {type: dict}
entry_point: ls
nodes:
  - id: ls
    type: toolkit
    toolkit_name: test
    tool: list_files
    input_mapping: {}
    output: [listing]
    transition: END
";

/// The frozen reference Main sends for the product form's artifact toolkit:
/// the stored settings keep the SDK catalogue, including names this runtime
/// does not serve, and the attachment row carries no per-agent selection.
fn artifact_pipeline_request(definition: &str) -> super::super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("instructions".to_owned(), json!(definition));
    let selected_tools = json!([
        "index_data",
        "list_indexes",
        "search_index",
        "stepback_search_index",
        "stepback_summary_index",
        "remove_index",
        "list_files",
        "create_file",
        "read_file",
        "get_file_metadata",
        "delete_file",
        "append_data",
        "create_new_bucket",
        "read_multiple_files",
        "grep_file",
        "edit_file"
    ]);
    version.insert(
        "tools".to_owned(),
        json!([{
            "id": "00000000-0000-0000-0000-000000000005",
            "type": "artifact",
            "name": "test",
            "toolkit_name": "test",
            "settings": {
                "bucket": "test",
                "selected_tools": selected_tools,
                "available_tools": selected_tools,
                "embedding_model": "text-embedding-3-small"
            }
        }]),
    );
    request
}

/// A platform whose claim-bound runtime-context listener answers `responses`
/// in order and records every path it was asked for.
fn artifact_assembler(
    responses: &[Value],
) -> (PipelineNativeAgentAssembler, Arc<Mutex<Vec<String>>>) {
    let (assembler, paths, _) = artifact_assembler_with_model(responses, Vec::new());
    (assembler, paths)
}

/// [`artifact_assembler`] over a model gateway that answers `model` in order.
fn artifact_assembler_with_model(
    responses: &[Value],
    model: Vec<TestModelGatewayOutcome>,
) -> (
    PipelineNativeAgentAssembler,
    Arc<Mutex<Vec<String>>>,
    crate::transport::openai_compatible_facade::CapturedModelRequests,
) {
    let paths = Arc::new(Mutex::new(Vec::new()));
    let runtime = RuntimeContextClient::with_rpc(
        Routes(PipelineRuntimeContextFixture {
            responses: Mutex::new(responses.iter().map(runtime_response).collect()),
            calls: Arc::new(AtomicUsize::new(0)),
            paths: Arc::clone(&paths),
        }),
        RuntimeContextConfig {
            origin: "https://content.internal".to_owned(),
            deadline: Duration::from_secs(1),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("artifact runtime-context fixture");
    let (gateway, requests) = test_model_gateway_client(model, test_model_gateway_config())
        .expect("artifact model gateway");
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    )
    .with_runtime_clients(
        Arc::new(PlatformClient::new(Arc::new(runtime))),
        Arc::new(ModelFacade::from_gateway(gateway)),
    );
    (assembler, paths, requests)
}

#[tokio::test]
async fn artifact_direct_toolkit_nodes_assemble_against_the_attached_toolkit() {
    let request = artifact_pipeline_request(ARTIFACT_PIPELINE);
    let (assembler, paths) = artifact_assembler(&[]);
    if let Err(error) = assembler.assemble(authorized(&request)).await {
        panic!("artifact direct-node pipeline was refused: {error}");
    }
    // Assembly binds the tools; nothing reaches the platform until a node runs.
    assert!(paths.lock().expect("fixture paths").is_empty());
}

#[tokio::test(flavor = "current_thread")]
async fn artifact_list_node_runs_under_the_claim_and_projects_its_listing() {
    let request = artifact_pipeline_request(ARTIFACT_LIST_PIPELINE);
    let (assembler, paths) = artifact_assembler(&[json!({
        "schema_version": "elitea.runtime.artifact-list.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "test",
        "files": [{
            "name": "verify-1ab920d-edge.txt",
            "byte_length": 16,
            "media_type": "text/plain",
            "modified_at": "2026-10-09T14:16:13Z"
        }],
        "truncated": false
    })]);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .unwrap_or_else(|error| panic!("artifact list pipeline was refused: {error}"));
    let browser = collect_pipeline_completion(invocation).await;

    let paths = paths.lock().expect("fixture paths").clone();
    assert_eq!(paths.len(), 1, "exactly one claim-bound call: {paths:?}");
    assert!(
        paths[0] == "artifacts/list",
        "the listing must use the claim-bound artifact route: {paths:?}"
    );
    let rendered = serde_json::to_string(&browser).expect("browser events");
    assert!(
        rendered.contains("verify-1ab920d-edge.txt"),
        "the listing must reach the pipeline output: {rendered}"
    );
}

/// A position that still cannot lend the claim says so in its own terms:
/// the toolkit IS in the frozen scope, so "outside its frozen scope" was the
/// wrong failure and sent the investigation to Main's freeze.
#[tokio::test]
async fn an_unserved_artifact_toolkit_is_refused_as_unsupported_not_out_of_scope() {
    let request = artifact_pipeline_request(ARTIFACT_PIPELINE);
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    );
    let Err(error) = assembler.assemble(authorized(&request)).await else {
        panic!("an artifact toolkit without a claim-bound platform was bound");
    };
    assert_eq!(
        error.code(),
        super::super::runtime::NativeAgentAssemblyErrorCode::UnsupportedCapability
    );
    let message = error.to_string();
    assert!(!message.contains("outside its frozen scope"), "{message}");
    assert_direct_tool_node_message(&error);
}

/// FU-353 D6(a): a saved child pipeline now receives a plain pinned
/// `ArtifactToolAuthority` (no Office/Web/Browser hosts), so its `artifact`
/// direct node assembles cleanly while an Office (`pptx`) direct node on a
/// saved child pipeline remains refused as unsupported before anything runs.
#[tokio::test]
async fn a_saved_child_pipelines_artifact_node_assembles_and_office_stays_unsupported() {
    let artifact_child = artifact_pipeline_request(ARTIFACT_LIST_PIPELINE)
        .payload
        .application["version_details"]
        .clone();
    let (platform, model_facade, _, _) = pipeline_runtime(&artifact_child, Vec::new());
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    )
    .with_runtime_clients(platform, model_facade);
    let request = agent_pipeline_request("release-agent", "pipeline");
    if let Err(error) = assembler.assemble(authorized(&request)).await {
        panic!(
            "a saved child pipeline's artifact node should assemble under FU-353 D6(a): {error}"
        );
    }

    let pptx_child = pptx_pipeline_request().payload.application["version_details"].clone();
    let (platform, model_facade, _, _) = pipeline_runtime(&pptx_child, Vec::new());
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    )
    .with_runtime_clients(platform, model_facade);
    let Err(error) = assembler.assemble(authorized(&request)).await else {
        panic!("a saved child pipeline must not bind an Office toolkit");
    };
    assert_eq!(
        error.code(),
        super::super::runtime::NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "{error}"
    );
    assert!(
        !error.to_string().contains("outside its frozen scope"),
        "{error}"
    );
    assert_eq!(
        error
            .cause()
            .map(elitea_agent_runtime::assembly_error::NativeAgentAssemblyCause::code),
        Some(super::super::pipeline::UNSERVED_DIRECT_TOOLKIT_CODE)
    );
    assert_direct_tool_node_message(&error);
}

// -- #3375: create_new_bucket through the real assembly ----------------------------

const CREATE_BUCKET_PIPELINE: &str = "state:
  input: {type: str}
  messages: {type: list}
  created: {type: dict}
entry_point: mk
nodes:
  - id: mk
    type: toolkit
    toolkit_name: test
    tool: create_new_bucket
    input_mapping:
      bucket_name: {type: fixed, value: qa5-made}
      expiration_measure: {type: fixed, value: days}
      expiration_value: {type: fixed, value: 7}
    output: [created]
    transition: END
";

/// #3375: an Artifact-only pipeline with a `create_new_bucket` node assembles
/// WITH the Office host (the platform's bucket API under the claim's
/// credential): the assembler redeems the claim's context for it, and for
/// nothing else in this pipeline (no model, index or web node). Before, the
/// host decision read the family's catalogue, which marks no artifact tool as
/// needing the file store, so no host was built and the tool answered "this
/// runtime has no access to the platform's bucket API". The rig lends no host
/// by hand: the assembler decides from the frozen snapshot, as in a run.
///
/// The node is only assembled, not run: `create_new_bucket` is an effect, and
/// a direct effect node runs only behind the durable effect journal this
/// in-memory rig does not have (`EFFECT_WRITER_UNAVAILABLE`). The bucket
/// creation through the host is `office_host_tests::
/// a_bucket_is_created_through_the_platform_api_under_the_claims_credential`,
/// and the tool over a host is agent-runtime's artifact tests.
#[tokio::test(flavor = "current_thread")]
async fn an_artifact_create_new_bucket_node_assembles_with_the_office_host() {
    use crate::transport::office_host_tests::ObjectApi;
    let api = ObjectApi::for_project(
        &["ephemeral-pipeline-token"],
        elitea_object_ids::ProjectId::from_test_number(17),
    );
    let (assembler, paths) = artifact_assembler(&[redeem_response()]);
    let assembler = assembler.with_office_runtime(Some(Arc::new(api.runtime())));
    if let Err(error) = assembler
        .assemble(authorized(&artifact_pipeline_request(
            CREATE_BUCKET_PIPELINE,
        )))
        .await
    {
        panic!("a create_new_bucket pipeline was refused: {error}");
    }
    assert_eq!(
        paths.lock().expect("fixture paths").as_slice(),
        ["elitea-client-token"],
        "the claim's context is redeemed for the Office host"
    );

    // Without an Office runtime there is no host to build, and nothing is
    // redeemed for one.
    let (assembler, paths) = artifact_assembler(&[redeem_response()]);
    if let Err(error) = assembler
        .assemble(authorized(&artifact_pipeline_request(
            CREATE_BUCKET_PIPELINE,
        )))
        .await
    {
        panic!("a create_new_bucket pipeline was refused: {error}");
    }
    assert!(paths.lock().expect("fixture paths").is_empty());
}

/// #3375 review: an Artifact-only pipeline that never calls
/// `create_new_bucket` builds no host and redeems no context, even on a
/// worker with an Office runtime, so it assembles exactly as before (a
/// redemption would also refuse it in a handed-off thread). The fixture's only
/// answer is the listing: a redemption would have consumed it.
#[tokio::test(flavor = "current_thread")]
async fn an_artifact_only_pipeline_without_bucket_creation_redeems_nothing() {
    use crate::transport::office_host_tests::ObjectApi;
    let api = ObjectApi::for_project(
        &["ephemeral-pipeline-token"],
        elitea_object_ids::ProjectId::from_test_number(17),
    );
    let (assembler, paths) = artifact_assembler(&[json!({
        "schema_version": "elitea.runtime.artifact-list.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "test",
        "files": [],
        "truncated": false
    })]);
    let assembler = assembler.with_office_runtime(Some(Arc::new(api.runtime())));
    let invocation = assembler
        .assemble(authorized(&artifact_pipeline_request(
            ARTIFACT_LIST_PIPELINE,
        )))
        .await
        .unwrap_or_else(|error| panic!("an artifact list pipeline was refused: {error}"));
    let _ = collect_pipeline_completion(invocation).await;
    assert_eq!(
        paths.lock().expect("fixture paths").as_slice(),
        ["artifacts/list"],
        "no redemption before the listing"
    );
}

// -- The Office families in pipeline nodes (ADR-0032 P3) -----------------------

const PPTX_PIPELINE: &str = "state:
  input: {type: str}
  messages: {type: list}
  doc: {type: str}
entry_point: md
nodes:
  - id: md
    type: toolkit
    toolkit_name: deck
    tool: to_markdown
    input_mapping:
      file_name: {type: fixed, value: hello.pptx}
    output: [doc]
    transition: END
";

fn pptx_pipeline_request() -> super::super::request::AgentExecutionRequest {
    let mut request = artifact_pipeline_request(PPTX_PIPELINE);
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert(
        "tools".to_owned(),
        json!([{
            "id": "00000000-0000-0000-0000-000000000006", "type": "pptx", "name": "deck", "toolkit_name": "deck",
            "settings": {"bucket_name": "decks", "selected_tools": ["to_markdown", "fill_template"]}
        }]),
    );
    request
}

fn redeem_response() -> Value {
    json!({
        "schema_version": "elitea.runtime.elitea-client-token.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "token": "ephemeral-pipeline-token"
    })
}

/// The bytes of a one-slide deck. The engine admits a few documents per process
/// and answers `Busy` at once, and the suite runs in parallel, so the fixture
/// waits its turn as the production callers do.
async fn deck_with_text(text: &str) -> Vec<u8> {
    let started = std::time::Instant::now();
    loop {
        let mut deck = elitea_office_core::Deck::new(&elitea_office_core::Limits::default());
        let slide = deck
            .add_slide(elitea_office_core::SlideLayout::Blank)
            .expect("slide");
        deck.add_text(
            slide,
            text,
            elitea_office_core::Rect::inches(1.0, 1.0, 5.0, 1.0),
        )
        .expect("text");
        match deck.save() {
            Err(elitea_office_core::OfficeError::Busy) if started.elapsed().as_secs() < 30 => {
                tokio::time::sleep(std::time::Duration::from_millis(10)).await;
            }
            bytes => return bytes.expect("deck bytes"),
        }
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_pptx_direct_node_reads_a_deck_through_the_office_host() {
    use crate::transport::office_host_tests::ObjectApi;
    let api = ObjectApi::for_project(
        &["ephemeral-pipeline-token"],
        elitea_object_ids::ProjectId::from_test_number(17),
    );
    api.put(
        "hello.pptx",
        deck_with_text("Quarterly pipeline deck").await,
    );
    let (assembler, _) = artifact_assembler(&[redeem_response()]);
    let assembler = assembler.with_office_runtime(Some(Arc::new(api.runtime())));
    let invocation = assembler
        .assemble(authorized(&pptx_pipeline_request()))
        .await
        .unwrap_or_else(|error| panic!("a pptx pipeline was refused: {error}"));
    let browser = collect_pipeline_completion(invocation).await;
    let rendered = serde_json::to_string(&browser).expect("browser events");
    assert!(
        rendered.contains("Quarterly pipeline deck"),
        "the deck's text must reach the pipeline output: {rendered}"
    );
}

/// #4241: a tool that asks a model (here `fill_template`; a Jira or Azure
/// `DevOps` image description goes the same way) uses the pipeline version's
/// own model. Before, the host was built with no model and the tool answered
/// that none is bound.
#[tokio::test(flavor = "current_thread")]
async fn a_pipeline_toolkit_that_asks_a_model_uses_the_versions_model() {
    use crate::transport::office_host_tests::ObjectApi;
    let api = ObjectApi::for_project(
        &["ephemeral-pipeline-token"],
        elitea_object_ids::ProjectId::from_test_number(17),
    );
    api.put("hello.pptx", deck_with_text("{{customer}}").await);
    let arguments = json!({
        "file_name": "hello.pptx",
        "output_file_name": "filled.pptx",
        "content_description": "The customer is Northwind.",
    })
    .to_string();
    let call = json!({"choices": [{"delta": {"tool_calls": [{
        "index": 0, "id": "call_fill", "type": "function",
        "function": {"name": "fill_template", "arguments": arguments},
    }]}, "finish_reason": null}]});
    let call = format!(
        "data: {call}\n\ndata: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"tool_calls\"}}]}}\n\ndata: {{\"choices\":[],\"usage\":{{\"prompt_tokens\":3,\"completion_tokens\":2}}}}\n\ndata: [DONE]\n\n"
    );
    let (assembler, _, requests) = artifact_assembler_with_model(
        &[redeem_response()],
        vec![
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                Full::<Bytes>::from(call),
            ))),
            TestModelGatewayOutcome::Response(pipeline_text_response(
                r#"[{"key": "{{customer}}", "content": "Northwind"}]"#,
            )),
            TestModelGatewayOutcome::Response(pipeline_text_response("done")),
        ],
    );
    let mut request = pptx_pipeline_request();
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture")
        .insert(
            "instructions".to_owned(),
            json!("state:\n  input: str\n  messages: list\n  doc: str\nentry_point: fill\nnodes:\n  - id: fill\n    type: llm\n    tool_names:\n      deck: [fill_template]\n    input_mapping:\n      task: {type: fixed, value: 'Fill the deck'}\n    output: [doc]\n    transition: END\n"),
        );
    let invocation = assembler
        .with_office_runtime(Some(Arc::new(api.runtime())))
        .assemble(authorized(&request))
        .await
        .unwrap_or_else(|error| panic!("the fill pipeline was refused: {error}"));
    let _ = collect_pipeline_completion(invocation).await;
    let requests = requests.lock().expect("model requests");
    assert_eq!(requests.len(), 3, "the tool asked the model itself");
    let asked: Value = serde_json::from_slice(&requests[1].body).expect("model request");
    let node: Value = serde_json::from_slice(&requests[0].body).expect("model request");
    assert_eq!(asked["model"], node["model"]);
    assert!(asked.to_string().contains("{{customer}}"), "{asked}");
}

/// With no Office runtime the pipeline does not claim the toolkit: the node is
/// refused as unsupported, with the same words as any unserved family.
#[tokio::test]
async fn a_pptx_node_without_an_office_runtime_is_refused_as_unsupported() {
    let (assembler, _) = artifact_assembler(&[redeem_response()]);
    let Err(error) = assembler
        .assemble(authorized(&pptx_pipeline_request()))
        .await
    else {
        panic!("a pptx toolkit was bound with no Office runtime");
    };
    assert_eq!(
        error.code(),
        super::super::runtime::NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "{error}"
    );
    assert!(
        !error.to_string().contains("outside its frozen scope"),
        "{error}"
    );
}

// -- The docx and xlsx families in pipeline nodes (ADR-0032 P4) ------------------

/// The engine's permit gate is process-wide and these tests run in parallel.
fn roomy_limits() -> elitea_office_core::Limits {
    elitea_office_core::Limits {
        max_concurrent: 64,
        ..elitea_office_core::Limits::default()
    }
}

fn office_pipeline_request(
    toolkit_type: &str,
    tool: &str,
    file: &str,
) -> super::super::request::AgentExecutionRequest {
    let yaml = PPTX_PIPELINE
        .replace("toolkit_name: deck", "toolkit_name: office")
        .replace("tool: to_markdown", &format!("tool: {tool}"))
        .replace("value: hello.pptx", &format!("value: {file}"));
    let mut request = artifact_pipeline_request(&yaml);
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert(
        "tools".to_owned(),
        json!([{
            "id": "00000000-0000-0000-0000-000000000006", "type": toolkit_type, "name": "office", "toolkit_name": "office",
            "settings": {"bucket_name": "decks", "selected_tools": [tool]}
        }]),
    );
    request
}

async fn run_office_pipeline(
    request: &super::super::request::AgentExecutionRequest,
    api: &Arc<crate::transport::office_host_tests::ObjectApi>,
) -> String {
    let (assembler, _) = artifact_assembler(&[redeem_response()]);
    let assembler = assembler.with_office_runtime(Some(Arc::new(api.runtime())));
    let invocation = assembler
        .assemble(authorized(request))
        .await
        .unwrap_or_else(|error| panic!("an Office pipeline was refused: {error}"));
    let browser = collect_pipeline_completion(invocation).await;
    serde_json::to_string(&browser).expect("browser events")
}

#[tokio::test(flavor = "current_thread")]
async fn a_docx_direct_node_reads_a_document_through_the_office_host() {
    use crate::transport::office_host_tests::ObjectApi;
    let api = ObjectApi::for_project(
        &["ephemeral-pipeline-token"],
        elitea_object_ids::ProjectId::from_test_number(17),
    );
    let mut doc = elitea_office_core::Document::new(&roomy_limits());
    doc.add_paragraph("Quarterly pipeline document")
        .expect("paragraph");
    api.put("hello.docx", doc.save().expect("document bytes"));
    let rendered = run_office_pipeline(
        &office_pipeline_request("docx", "read_document", "hello.docx"),
        &api,
    )
    .await;
    assert!(
        rendered.contains("Quarterly pipeline document"),
        "the document's text must reach the pipeline output: {rendered}"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn an_xlsx_direct_node_reads_a_workbook_through_the_office_host() {
    use crate::transport::office_host_tests::ObjectApi;
    let api = ObjectApi::for_project(
        &["ephemeral-pipeline-token"],
        elitea_object_ids::ProjectId::from_test_number(17),
    );
    let mut book = elitea_office_core::Workbook::new(&roomy_limits());
    book.write_cell(
        0,
        0,
        0,
        &elitea_office_core::CellValue::Text("Quarterly pipeline cell".into()),
    )
    .expect("cell");
    api.put("hello.xlsx", book.save().expect("workbook bytes"));
    let rendered = run_office_pipeline(
        &office_pipeline_request("xlsx", "sheet_to_markdown", "hello.xlsx"),
        &api,
    )
    .await;
    assert!(
        rendered.contains("Quarterly pipeline cell"),
        "the cell's text must reach the pipeline output: {rendered}"
    );
}

/// With no Office runtime a docx or xlsx node is refused as unsupported, like
/// any unserved family.
#[tokio::test]
async fn a_docx_or_xlsx_node_without_an_office_runtime_is_refused_as_unsupported() {
    for (ty, tool, file) in [
        ("docx", "read_document", "a.docx"),
        ("xlsx", "list_sheets", "a.xlsx"),
    ] {
        let (assembler, _) = artifact_assembler(&[redeem_response()]);
        let Err(error) = assembler
            .assemble(authorized(&office_pipeline_request(ty, tool, file)))
            .await
        else {
            panic!("a {ty} toolkit was bound with no Office runtime");
        };
        assert_eq!(
            error.code(),
            super::super::runtime::NativeAgentAssemblyErrorCode::UnsupportedCapability,
            "{ty}: {error}"
        );
    }
}
