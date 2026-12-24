//! Focused compatibility and safety tests for the Confluence family.
//! Fixtures follow Confluence Cloud (REST v1 under `/wiki`, v2 `pages`) and
//! Server/Data Center replies.

use std::collections::{BTreeMap, VecDeque};
use std::sync::{Arc, Mutex};

use adk_core::{ErrorCategory, ReadonlyContext, ToolContext, Toolset};
use adk_tool::SimpleToolContext;
use async_trait::async_trait;
use reqwest::header::AUTHORIZATION;
use reqwest::{Method, Request, StatusCode};
use serde_json::{Map, Value, json};

use super::families::UnsupportedSetting;
use super::families::confluence::client::{
    ConfluenceApi, ConfluenceClient, ConfluenceClientError, ConfluenceClientErrorCode,
    ConfluenceHttpResponse, ConfluenceOperation, ConfluenceTransport,
};
use super::families::confluence::config::{
    ConfluenceApiVersion, ConfluenceConfigErrorCode, ConfluenceToolkitConfig,
};
use super::families::confluence::tools::{
    ConfluenceToolsetErrorCode, build_confluence_toolset, test_build_with_api, test_catalog,
};
use super::families::index_tools::{IndexToolSupport, IndexToolsWithheld};
use super::materialize::{
    left_out_toolkits_notice_text, materialize_configured_toolsets_reporting_refusals,
};
use super::policy::ToolAdmissionPolicy;
use super::snapshot::FrozenToolSnapshot;

const TOKEN: &str = "confluence-private-token";

fn cloud_settings() -> Map<String, Value> {
    json!({
        "confluence_configuration": {
            "base_url": "https://tenant.atlassian.net/wiki/",
            "hosting": "Cloud",
            "username": "bot@example.test",
            "api_key": "confluence-api-key"
        },
        "space": "'DOCS'",
        "api_version": "1",
        "limit": 2,
        "max_pages": 3,
        "labels": "elitea",
        "selected_tools": []
    })
    .as_object()
    .cloned()
    .expect("Confluence cloud fixture is an object")
}

fn server_settings() -> Map<String, Value> {
    json!({
        "confluence_configuration": {
            "base_url": "https://wiki.example.test/confluence",
            "hosting": "Server",
            "token": TOKEN
        },
        "space": "ENG"
    })
    .as_object()
    .cloned()
    .expect("Confluence server fixture is an object")
}

fn with(mut settings: Map<String, Value>, name: &str, value: Value) -> Map<String, Value> {
    settings.insert(name.to_owned(), value);
    settings
}

fn policy(blocked: &[(&str, &[&str])]) -> Arc<ToolAdmissionPolicy> {
    let blocked = blocked
        .iter()
        .map(|(toolkit, tools)| {
            (
                (*toolkit).to_owned(),
                tools.iter().map(|tool| (*tool).to_owned()).collect(),
            )
        })
        .collect::<BTreeMap<_, _>>();
    Arc::new(ToolAdmissionPolicy::new(&[], &blocked).expect("Confluence policy fixture"))
}

fn context() -> Arc<dyn ToolContext> {
    Arc::new(SimpleToolContext::new("confluence-test").with_function_call_id("confluence-call"))
}

#[derive(Clone, Debug)]
struct Snapshot {
    method: Method,
    url: String,
    body: Option<Value>,
    authorization: Option<String>,
    sensitive: bool,
    effect: bool,
}

struct FixtureTransport {
    responses: Mutex<VecDeque<ConfluenceHttpResponse>>,
    requests: Mutex<Vec<Snapshot>>,
}

impl FixtureTransport {
    fn new(responses: Vec<ConfluenceHttpResponse>) -> Arc<Self> {
        Arc::new(Self {
            responses: Mutex::new(responses.into()),
            requests: Mutex::new(Vec::new()),
        })
    }

    fn requests(&self) -> Vec<Snapshot> {
        self.requests.lock().expect("requests").clone()
    }
}

#[async_trait]
impl ConfluenceTransport for FixtureTransport {
    async fn execute(
        &self,
        request: Request,
        effect: bool,
    ) -> Result<ConfluenceHttpResponse, ConfluenceClientError> {
        self.requests.lock().expect("requests").push(Snapshot {
            method: request.method().clone(),
            url: request.url().to_string(),
            body: request
                .body()
                .and_then(reqwest::Body::as_bytes)
                .and_then(|bytes| serde_json::from_slice(bytes).ok()),
            authorization: request
                .headers()
                .get(AUTHORIZATION)
                .and_then(|value| value.to_str().ok())
                .map(ToOwned::to_owned),
            sensitive: request
                .headers()
                .get(AUTHORIZATION)
                .is_some_and(reqwest::header::HeaderValue::is_sensitive),
            effect,
        });
        self.responses
            .lock()
            .expect("responses")
            .pop_front()
            .ok_or_else(|| {
                ConfluenceClientError::fixture(
                    ConfluenceClientErrorCode::DependencyUnavailable,
                    true,
                )
            })
    }
}

fn ok(body: Value) -> ConfluenceHttpResponse {
    ConfluenceHttpResponse::fixture(StatusCode::OK, Some(body))
}

fn status(code: StatusCode, body: Option<Value>) -> ConfluenceHttpResponse {
    ConfluenceHttpResponse::fixture(code, body)
}

fn fixture_client(
    settings: &Map<String, Value>,
    responses: Vec<ConfluenceHttpResponse>,
) -> (ConfluenceClient, Arc<FixtureTransport>) {
    let transport = FixtureTransport::new(responses);
    let config = ConfluenceToolkitConfig::parse(settings).expect("valid Confluence fixture");
    (
        ConfluenceClient::with_transport(config, transport.clone()),
        transport,
    )
}

async fn run(client: &ConfluenceClient, operation: ConfluenceOperation<'_>) -> String {
    client
        .execute(operation)
        .await
        .expect("Confluence operation")
        .as_str()
        .expect("Confluence results are text")
        .to_owned()
}

fn page(id: &str, title: &str, html: &str) -> Value {
    json!({
        "id": id,
        "type": "page",
        "title": title,
        "body": {"view": {"value": html, "representation": "view"}},
        "version": {"number": 4, "when": "2026-10-01T09:00:00.000Z"},
        "_links": {"webui": format!("/spaces/DOCS/pages/{id}/{title}"), "base": "https://tenant.atlassian.net/wiki"}
    })
}

#[test]
fn configuration_normalises_urls_hosting_versions_and_bounds_like_the_sdk() {
    let cloud = ConfluenceToolkitConfig::parse(&cloud_settings()).expect("cloud");
    assert!(cloud.test_cloud());
    assert_eq!(cloud.api_version(), ConfluenceApiVersion::V1);
    // `/wiki` stripped from the base, re-added for the REST root.
    assert_eq!(
        cloud.test_urls(),
        (
            "https://tenant.atlassian.net/",
            "https://tenant.atlassian.net/wiki"
        )
    );
    assert_eq!(cloud.test_paging(), (2, 3));
    assert_eq!(cloud.test_labels(), ["elitea"]);

    let server = ConfluenceToolkitConfig::parse(&server_settings()).expect("server");
    assert!(!server.test_cloud());
    assert_eq!(server.api_version(), ConfluenceApiVersion::V1);
    assert_eq!(
        server.test_urls(),
        (
            "https://wiki.example.test/confluence",
            "https://wiki.example.test/confluence"
        )
    );
    assert_eq!(server.test_paging(), (5, 10));

    // Auto resolves Cloud to v2; caps hold.
    let auto = ConfluenceToolkitConfig::parse(&with(
        with(
            with(cloud_settings(), "api_version", json!("Auto")),
            "limit",
            json!(1_000),
        ),
        "max_pages",
        json!(1_000),
    ))
    .expect("auto");
    assert_eq!(auto.api_version(), ConfluenceApiVersion::V2);
    assert_eq!(auto.test_paging(), (100, 50));

    let code = |settings: Map<String, Value>| {
        ConfluenceToolkitConfig::parse(&settings)
            .err()
            .expect("configuration must fail")
            .code()
    };
    let mut http = server_settings();
    http["confluence_configuration"]["base_url"] = json!("http://wiki.example.test");
    assert_eq!(
        code(http),
        ConfluenceConfigErrorCode::UnsupportedCapability(UnsupportedSetting::PlainHttp)
    );
    assert_eq!(
        code(with(server_settings(), "verify_ssl", json!(false))),
        ConfluenceConfigErrorCode::UnsupportedCapability(UnsupportedSetting::VerifySslDisabled)
    );
    let mut no_credential = server_settings();
    no_credential["confluence_configuration"]["token"] = json!("");
    assert_eq!(
        code(no_credential),
        ConfluenceConfigErrorCode::UnsupportedCapability(UnsupportedSetting::CredentialMissing)
    );
    let rendered = format!("{:?}", ConfluenceToolkitConfig::parse(&Map::new()).err());
    assert!(!rendered.contains(TOKEN));
}

#[tokio::test]
async fn catalog_selection_policy_and_the_sdk_contract() {
    assert_eq!(test_catalog().len(), 19);
    assert_eq!(
        test_catalog()
            .iter()
            .filter(|(_, read_only)| *read_only)
            .count(),
        10
    );
    let (client, _) = fixture_client(&server_settings(), Vec::new());
    let api: Arc<dyn ConfluenceApi> = Arc::new(client);
    let readonly: Arc<dyn ReadonlyContext> = context();
    let names = super::sdk_conformance::sdk_tool_names("confluence");
    let names = names.iter().map(String::as_str).collect::<Vec<_>>();
    let toolset = test_build_with_api("wiki", &names, &policy(&[]), &api).expect("all");
    let tools = toolset.tools(readonly.clone()).await.expect("tools");
    assert_eq!(tools.len(), 19);
    super::sdk_conformance::assert_sdk_conformance("confluence", &tools);
    for tool in &tools {
        assert!(tool.description().starts_with("Toolkit: wiki\n"));
        assert_eq!(
            tool.parameters_schema().expect("schema")["additionalProperties"],
            json!(false)
        );
        assert_eq!(tool.is_concurrency_safe(), tool.is_read_only());
    }
    let mixed = test_build_with_api(
        "wiki",
        &["add_file_to_page", "site_search", "index_data"],
        &policy(&[]),
        &api,
    )
    .expect("mixed");
    assert_eq!(
        mixed
            .tools(readonly.clone())
            .await
            .expect("tools")
            .iter()
            .map(|tool| tool.name())
            .collect::<Vec<_>>(),
        ["site_search", "add_file_to_page"]
    );
    let Err(error) = test_build_with_api("wiki", &["index_data"], &policy(&[]), &api) else {
        panic!("unserved-only selection");
    };
    assert_eq!(
        error.code(),
        ConfluenceToolsetErrorCode::UnsupportedSelection
    );
    let blocked = test_build_with_api(
        "wiki",
        &[],
        &policy(&[("confluence", &["delete_page"])]),
        &api,
    )
    .expect("blocked");
    assert_eq!(blocked.tools(readonly).await.expect("tools").len(), 18);

    let config = ConfluenceToolkitConfig::parse(&with(
        server_settings(),
        "selected_tools",
        json!(["no_such_tool"]),
    ))
    .expect("config");
    let Err(error) = build_confluence_toolset("wiki", config, &policy(&[]), None) else {
        panic!("unknown tool");
    };
    assert_eq!(
        error.code(),
        ConfluenceToolsetErrorCode::UnsupportedSelection
    );

    // Arguments are closed and typed before any request.
    let transport = FixtureTransport::new(Vec::new());
    let api: Arc<dyn ConfluenceApi> = Arc::new(ConfluenceClient::with_transport(
        ConfluenceToolkitConfig::parse(&server_settings()).expect("config"),
        transport.clone(),
    ));
    let toolset = test_build_with_api("wiki", &[], &policy(&[]), &api).expect("toolset");
    let tools = toolset.tools(context()).await.expect("tools");
    for (name, arguments) in [
        (
            "read_page_by_id",
            json!({"page_id": "1", "skip_images": "yes"}),
        ),
        ("update_labels", json!({"page_ids": [{"id": 1}]})),
        ("site_search", json!({"query": "x", "extra": 1})),
    ] {
        let tool = tools.iter().find(|tool| tool.name() == name).expect("tool");
        let error = tool
            .execute(context(), arguments)
            .await
            .expect_err("invalid arguments");
        assert_eq!(error.category, ErrorCategory::InvalidInput);
    }
    assert!(transport.requests().is_empty());
}

#[tokio::test]
async fn read_page_renders_markdown_or_raw_adf_and_reports_missing_pages() {
    let (client, transport) = fixture_client(
        &cloud_settings(),
        vec![ok(page(
            "101",
            "Runbook",
            "<h2>Deploy</h2><p>Run <strong>make</strong> then <img src=\"data:image/png;base64,iVBORw0KGgo=\"/></p>",
        ))],
    );
    let output = run(
        &client,
        ConfluenceOperation::ReadPageById {
            page_id: "101",
            skip_images: true,
            content_format: None,
        },
    )
    .await;
    assert!(output.contains("## Deploy"), "{output}");
    assert!(output.contains("**make**"), "{output}");
    assert!(output.contains("[Image Removed]"), "{output}");
    assert!(!output.contains("base64"), "{output}");
    let request = &transport.requests()[0];
    assert_eq!(
        request.url,
        "https://tenant.atlassian.net/wiki/rest/api/content/101?expand=body.view%2Cversion"
    );
    let expected = format!(
        "Basic {}",
        base64::Engine::encode(
            &base64::engine::general_purpose::STANDARD,
            "bot@example.test:confluence-api-key"
        )
    );
    assert_eq!(request.authorization.as_deref(), Some(expected.as_str()));
    assert!(request.sensitive);

    let adf = r#"{"type":"doc","content":[]}"#;
    let (client, transport) = fixture_client(
        &cloud_settings(),
        vec![ok(json!({
            "id": "102", "title": "ADF",
            "body": {"atlas_doc_format": {"value": adf}},
            "_links": {"webui": "/spaces/DOCS/pages/102"}
        }))],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::ReadPageById {
                page_id: "102",
                skip_images: false,
                content_format: Some("atlas_doc_format"),
            }
        )
        .await,
        adf
    );
    assert!(
        transport.requests()[0]
            .url
            .ends_with("expand=body.atlas_doc_format%2Cversion")
    );

    let (client, _) = fixture_client(
        &server_settings(),
        vec![status(
            StatusCode::NOT_FOUND,
            Some(
                json!({"statusCode": 404, "message": "No content found with id: ContentId{id=9}"}),
            ),
        )],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::ReadPageById {
                page_id: "9",
                skip_images: false,
                content_format: None,
            }
        )
        .await,
        "Pages not found. Errors: [\"Confluence API Error: cannot fetch the page with ID 9: HTTP 404 Not Found: No content found with id: ContentId{id=9}\"]"
    );
}

#[tokio::test]
async fn searches_build_the_sdk_cql_page_through_results_and_read_each_page() {
    let (client, transport) = fixture_client(
        &cloud_settings(),
        vec![
            ok(json!({"results": [{"content": {"id": "1"}}, {"content": {"id": "2"}}]})),
            ok(page("1", "One", "<p>first</p>")),
            ok(page("2", "Two", "<p>second</p>")),
            ok(json!({"results": [{"content": {"id": "2"}}]})),
        ],
    );
    let output = run(
        &client,
        ConfluenceOperation::SearchPages {
            query: "deploy \"prod\"",
            skip_images: false,
            space: None,
        },
    )
    .await;
    let pages: Vec<Value> = serde_json::from_str(&output).expect("JSON list");
    assert_eq!(pages.len(), 2);
    assert_eq!(pages[0]["page_id"], "1");
    assert_eq!(pages[0]["content"].as_str().map(str::trim), Some("first"));
    assert_eq!(
        pages[0]["page_url"],
        "https://tenant.atlassian.net/wiki/spaces/DOCS/pages/1/One"
    );
    let requests = transport.requests();
    // ceil(max_pages 3 / limit 2) = 2 search pages; the second only repeats.
    assert_eq!(requests.len(), 4);
    let cql = reqwest::Url::parse(&requests[0].url)
        .expect("search URL")
        .query_pairs()
        .map(|(name, value)| (name.into_owned(), value.into_owned()))
        .collect::<Vec<(String, String)>>();
    assert_eq!(cql[0], ("start".to_owned(), "0".to_owned()));
    assert_eq!(cql[1], ("limit".to_owned(), "2".to_owned()));
    assert_eq!(
        cql[2].1,
        "(type=page and space=\"DOCS\") and (title~\"deploy \\\"prod\\\"\" or text~\"deploy \\\"prod\\\"\")"
    );
    assert!(requests[3].url.contains("start=2"));

    let (client, _) = fixture_client(&server_settings(), vec![ok(json!({"results": []}))]);
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::SearchByTitle {
                query: "Nothing",
                skip_images: false,
                space: None,
            }
        )
        .await,
        "Unable to find anything using query (type=page and space=\"ENG\") and (title~\"Nothing\"). Check space or query."
    );

    let (client, transport) = fixture_client(
        &server_settings(),
        vec![ok(json!({"results": [
            {"content": {"id": "7", "title": "Seven", "_links": {"self": "https://wiki.example.test/confluence/rest/api/content/7"}}, "excerpt": "seven @@@hl@@@"},
            {"content": {"id": "8", "title": "Eight", "_links": {"self": "https://wiki.example.test/confluence/rest/api/content/8"}}, "excerpt": ""}
        ]}))],
    );
    let output = run(
        &client,
        ConfluenceOperation::SiteSearch {
            query: "seven",
            space: None,
        },
    )
    .await;
    assert_eq!(output.split("---").count(), 2);
    assert!(output.starts_with("{\"page_id\":\"7\""));
    assert!(
        transport.requests()[0]
            .url
            .contains("start=0&limit=10&cql=")
    );
    assert_eq!(
        transport.requests()[0].authorization.as_deref(),
        Some("Bearer confluence-private-token")
    );
}

#[tokio::test]
async fn label_reads_page_with_dedupe_and_list_reads_no_bodies() {
    let (client, transport) = fixture_client(
        &cloud_settings(),
        vec![
            ok(json!({"results": [{"id": "1", "title": "One"}, {"id": "2", "title": "Two"}]})),
            ok(json!({"results": [{"id": "2", "title": "Two"}, {"id": "3", "title": "Three"}]})),
        ],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::ListPagesWithLabel {
                label: "runbook",
                space: None
            }
        )
        .await,
        "[{\"id\":\"1\",\"title\":\"One\"},{\"id\":\"2\",\"title\":\"Two\"},{\"id\":\"3\",\"title\":\"Three\"}]"
    );
    let requests = transport.requests();
    assert_eq!(requests.len(), 2);
    assert_eq!(
        requests[0].url,
        "https://tenant.atlassian.net/wiki/rest/api/content/search?cql=type%3Dpage+AND+label%3D%22runbook%22+AND+space%3D%22DOCS%22&limit=2"
    );
    assert!(requests[1].url.ends_with("&start=2&limit=2"));

    let (client, _) = fixture_client(
        &cloud_settings(),
        vec![
            ok(json!({"results": [{"id": "1", "title": "One"}]})),
            ok(json!({"results": []})),
            ok(page("1", "One", "<p>Body</p>")),
        ],
    );
    let output = run(
        &client,
        ConfluenceOperation::GetPagesWithLabel {
            label: "runbook",
            space: None,
        },
    )
    .await;
    let pages: Vec<Value> = serde_json::from_str(&output).expect("JSON");
    assert_eq!(pages[0]["content"].as_str().map(str::trim), Some("Body"));
    assert_eq!(pages[0]["page_title"], "One");
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // The v1 and v2 create flows side by side.
async fn create_page_checks_duplicates_resolves_the_home_page_and_labels() {
    let (client, transport) = fixture_client(
        &cloud_settings(),
        vec![
            ok(json!({"results": []})),
            ok(json!({"key": "DOCS", "homepage": {"id": "65537"}})),
            status(
                StatusCode::OK,
                Some(json!({
                    "id": "200", "title": "Plan", "space": {"key": "DOCS"},
                    "version": {"by": {"displayName": "Elitea Bot"}, "number": 1},
                    "_links": {"webui": "/spaces/DOCS/pages/200/Plan", "edit": "/pages/resumedraft.action?draftId=200"}
                })),
            ),
            ok(json!({"results": [{"name": "plan"}]})),
            ok(json!({"results": [{"name": "elitea"}]})),
        ],
    );
    let output = run(
        &client,
        ConfluenceOperation::CreatePage {
            title: "Plan",
            body: "<p>Hello</p>",
            status: None,
            space: None,
            parent_id: None,
            representation: None,
            label: Some("plan"),
        },
    )
    .await;
    assert!(
        output.starts_with(
            "The page 'Plan' was created under parent page '65537': 'https://tenant.atlassian.net/wiki/spaces/DOCS/pages/200/Plan'. \nDetails: {"
        ),
        "{output}"
    );
    assert!(output.contains("\"label\":\"plan\""));
    let requests = transport.requests();
    assert!(
        requests[0]
            .url
            .contains("content?type=page&start=0&limit=1&spaceKey=%27DOCS%27&title=Plan")
    );
    assert_eq!(
        requests[1].url,
        "https://tenant.atlassian.net/wiki/rest/api/space/'DOCS'?expand=description.plain%2Chomepage"
    );
    assert_eq!(requests[2].method, Method::POST);
    assert_eq!(
        requests[2].url,
        "https://tenant.atlassian.net/wiki/rest/api/content"
    );
    assert_eq!(
        requests[2].body,
        Some(json!({
            "type": "page", "title": "Plan", "status": "current",
            "space": {"key": "'DOCS'"},
            "body": {"storage": {"value": "<p>Hello</p>", "representation": "storage"}},
            "metadata": {"properties": {
                "content-appearance-draft": {"value": "fixed-width"},
                "content-appearance-published": {"value": "fixed-width"}
            }},
            "ancestors": [{"type": "page", "id": "65537"}]
        }))
    );
    assert!(requests[2].effect);
    assert_eq!(
        requests[3].body,
        Some(json!({"prefix": "global", "name": "plan"}))
    );
    assert_eq!(
        requests[4].body,
        Some(json!({"prefix": "global", "name": "elitea"}))
    );

    let (client, transport) = fixture_client(
        &server_settings(),
        vec![ok(json!({"results": [{"id": "5", "title": "Plan"}]}))],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::CreatePage {
                title: "Plan",
                body: "x",
                status: None,
                space: None,
                parent_id: None,
                representation: None,
                label: None,
            }
        )
        .await,
        "Page with title Plan already exists, please use other title."
    );
    assert_eq!(transport.requests().len(), 1);

    // v2: spaceId lookup, then POST /api/v2/pages, reshaped like v1.
    let (client, transport) = fixture_client(
        &with(cloud_settings(), "api_version", json!("2")),
        vec![
            ok(json!({"results": []})),
            ok(json!({"results": [{"id": "98304", "key": "DOCS"}]})),
            status(
                StatusCode::OK,
                Some(
                    json!({"id": "300", "title": "V2", "status": "current", "spaceId": "98304",
                            "version": {"number": 1, "authorId": "557058:abc"}, "_links": {}}),
                ),
            ),
            ok(json!({"results": []})),
        ],
    );
    let output = run(
        &client,
        ConfluenceOperation::CreatePage {
            title: "V2",
            body: "{}",
            status: None,
            space: Some("DOCS"),
            parent_id: Some("1"),
            representation: Some("adf"),
            label: None,
        },
    )
    .await;
    assert!(
        output.contains("'https://tenant.atlassian.net/wiki/spaces/DOCS/pages/300'"),
        "{output}"
    );
    assert!(output.contains("\"author\":\"557058:abc\""));
    let requests = transport.requests();
    assert_eq!(
        requests[1].url,
        "https://tenant.atlassian.net/wiki/api/v2/spaces?keys=DOCS&limit=1"
    );
    assert_eq!(
        requests[2].url,
        "https://tenant.atlassian.net/wiki/api/v2/pages"
    );
    assert_eq!(
        requests[2].body,
        Some(
            json!({"spaceId": "98304", "status": "current", "title": "V2",
                    "body": {"representation": "atlas_doc_format", "value": "{}"},
                    "parentId": "1"})
        )
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Version, labels and the unchanged short-circuit together.
async fn update_keeps_storage_bodies_bumps_the_version_and_replaces_labels() {
    let current = json!({
        "id": "42", "title": "Guide", "space": {"key": "ENG"},
        "version": {"number": 7, "by": {"displayName": "Ann"}},
        "body": {"storage": {"value": "<p>Old</p><ac:structured-macro ac:name=\"toc\"/>"}},
        "_links": {"webui": "/display/ENG/Guide", "base": "https://wiki.example.test/confluence"}
    });
    let (client, transport) = fixture_client(
        &server_settings(),
        vec![
            ok(current.clone()),
            ok(json!({"results": []})),
            ok(json!({"lastUpdated": {"number": 7}})),
            ok(json!({
                "id": "42", "title": "Guide v2", "space": {"key": "ENG"},
                "version": {"number": 8, "by": {"displayName": "Elitea Bot"}},
                "_links": {"webui": "/display/ENG/Guide+v2", "base": "https://wiki.example.test/confluence"}
            })),
            ok(json!({"results": [{"name": "old"}]})),
            status(StatusCode::NO_CONTENT, None),
            ok(json!({"results": [{"name": "fresh"}]})),
        ],
    );
    let output = run(
        &client,
        ConfluenceOperation::UpdatePageById {
            page_id: "42",
            representation: None,
            new_title: Some("Guide v2"),
            new_body: None,
            new_labels: Some(vec!["fresh".to_owned()]),
        },
    )
    .await;
    assert!(output.starts_with(
        "The page '42' was updated successfully: 'https://wiki.example.test/confluence/display/ENG/Guide+v2'. \nDetails: {"
    ));
    assert!(output.contains("\"version\":8"));
    assert!(output.contains(
        "pages/diffpagesbyversion.action?pageId=42&selectedPageVersions=7&selectedPageVersions=8"
    ));
    assert!(output.contains("\"labels\":[\"fresh\"]"));
    let requests = transport.requests();
    assert_eq!(
        requests[0].url,
        "https://wiki.example.test/confluence/rest/api/content/42?expand=version%2Cbody.storage%2Cspace"
    );
    assert_eq!(requests[3].method, Method::PUT);
    assert_eq!(
        requests[3].url,
        "https://wiki.example.test/confluence/rest/api/content/42?status=current"
    );
    // The page keeps its STORAGE body (macros intact), at version 8.
    assert_eq!(
        requests[3].body.as_ref().expect("body")["body"],
        json!({"storage": {"value": "<p>Old</p><ac:structured-macro ac:name=\"toc\"/>", "representation": "storage"}})
    );
    assert_eq!(
        requests[3].body.as_ref().expect("body")["version"],
        json!({"number": 8, "minorEdit": false})
    );
    assert_eq!(requests[5].method, Method::DELETE);
    assert!(
        requests[5]
            .url
            .ends_with("/content/42/label?id=42&name=old")
    );
    assert_eq!(
        requests[6].body,
        Some(json!({"prefix": "global", "name": "fresh"}))
    );

    // Labels only: same title, same body, so no new version is written.
    let (client, transport) = fixture_client(
        &server_settings(),
        vec![
            ok(current.clone()),
            ok(json!({"results": []})),
            ok(json!({"results": [{"name": "x"}]})),
        ],
    );
    let output = run(
        &client,
        ConfluenceOperation::UpdateLabels {
            page_ids: Some(vec!["42".to_owned()]),
            new_labels: Some(vec!["x".to_owned()]),
        },
    )
    .await;
    assert!(output.starts_with("[\"The page '42' was updated successfully"));
    assert!(
        transport
            .requests()
            .iter()
            .all(|request| request.method != Method::PUT)
    );

    let (client, _) = fixture_client(
        &server_settings(),
        vec![status(
            StatusCode::NOT_FOUND,
            Some(json!({"message": "gone"})),
        )],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::UpdatePageById {
                page_id: "404",
                representation: None,
                new_title: None,
                new_body: Some("x"),
                new_labels: None,
            }
        )
        .await,
        "Page with ID 404 not found."
    );
    let (client, _) = fixture_client(&server_settings(), Vec::new());
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::UpdatePages {
                page_ids: Some(vec!["1".into(), "2".into(), "3".into()]),
                new_contents: Some(vec!["a".into(), "b".into()]),
                new_labels: None,
            }
        )
        .await,
        "New content should be provided for all the pages or it should contain only 1 new body for bulk update"
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Delete, tree, lookup and generic cases together.
async fn delete_tree_title_lookup_and_generic_requests() {
    let (client, transport) = fixture_client(
        &server_settings(),
        vec![
            ok(json!({"results": [{"id": "77", "title": "Old"}]})),
            status(StatusCode::NO_CONTENT, None),
        ],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::DeletePage {
                page_id: None,
                page_title: Some("Old"),
                space: None,
            }
        )
        .await,
        "Page with ID '77' has been successfully deleted."
    );
    assert_eq!(transport.requests()[1].method, Method::DELETE);
    assert!(transport.requests()[1].effect);
    let (client, _) = fixture_client(&server_settings(), Vec::new());
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::DeletePage {
                page_id: None,
                page_title: None,
                space: None,
            }
        )
        .await,
        "Either page_id or page_title is required to delete the page"
    );

    let (client, transport) = fixture_client(
        &server_settings(),
        vec![
            // A short first page is not the end: paging stops on an empty
            // page, like `get_all_descendants`.
            ok(json!({"results": [{"id": "2", "title": "Child"}]})),
            ok(json!({"results": [{"id": "4", "title": "Sibling"}]})),
            ok(json!({"results": []})),
            ok(json!({"results": [{"id": "3", "title": "Grandchild"}]})),
            ok(json!({"results": []})),
            ok(json!({"results": []})),
            ok(json!({"results": []})),
        ],
    );
    assert_eq!(
        run(&client, ConfluenceOperation::GetPageTree { page_id: "1" }).await,
        "The list of pages under the '1' was extracted: {\"2\":[\"Child\",\"1\"],\"3\":[\"Grandchild\",\"2\"],\"4\":[\"Sibling\",\"1\"]}"
    );
    let urls = transport
        .requests()
        .iter()
        .map(|request| request.url.clone())
        .collect::<Vec<_>>();
    assert_eq!(urls.len(), 7);
    assert!(urls[0].ends_with("/rest/api/content/1/child/page?start=0&limit=100"));
    assert!(urls[1].ends_with("/rest/api/content/1/child/page?start=1&limit=100"));
    assert!(urls[2].ends_with("/rest/api/content/1/child/page?start=2&limit=100"));
    assert!(urls[3].ends_with("/rest/api/content/2/child/page?start=0&limit=100"));

    // A chain deeper than the depth cap (32) is cut, and the output names the
    // page whose children were not expanded instead of truncating silently.
    let chain = (0..32)
        .flat_map(|level| {
            [
                ok(json!({"results": [{"id": format!("{}", level + 1), "title": "Level"}]})),
                ok(json!({"results": []})),
            ]
        })
        .collect::<Vec<_>>();
    let (client, transport) = fixture_client(&server_settings(), chain);
    let tree = run(&client, ConfluenceOperation::GetPageTree { page_id: "0" }).await;
    assert!(tree.contains("\"32\":[\"Level\",\"31\"]"), "{tree}");
    assert!(
        tree.ends_with(
            "\nNotice: the tree is cut at depth 32; the children of these pages were not expanded (call get_page_tree on them to continue): [\"32\"]"
        ),
        "{tree}"
    );
    assert_eq!(transport.requests().len(), 64);

    let (client, transport) = fixture_client(
        &server_settings(),
        vec![ok(json!({"results": [{"id": "55", "title": "Spec"}]}))],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::GetPageIdByTitle {
                title: "Spec",
                page_type: Some("blogpost"),
                space: None,
            }
        )
        .await,
        "55"
    );
    assert!(
        transport.requests()[0]
            .url
            .contains("content?type=blogpost&start=0&limit=1&spaceKey=ENG&title=Spec")
    );

    // Generic: SDK output shape (no separators), every status as text, the
    // path confined to the instance.
    let (client, transport) = fixture_client(
        &cloud_settings(),
        vec![status(
            StatusCode::BAD_REQUEST,
            Some(json!({"statusCode": 400, "message": "bad cql"})),
        )],
    );
    let output = run(
        &client,
        ConfluenceOperation::ExecuteGenericConfluence {
            method: "GET",
            relative_url: "/rest/api/search",
            params: Some(r#"{"cql": "type=page", "limit": 5}"#),
        },
    )
    .await;
    let body = output
        .strip_prefix("HTTP: GET/rest/api/search -> 400Bad Request")
        .expect("the SDK's unseparated status line");
    assert_eq!(
        serde_json::from_str::<Value>(body).expect("provider body"),
        json!({"statusCode": 400, "message": "bad cql"})
    );
    assert_eq!(
        transport.requests()[0].url,
        "https://tenant.atlassian.net/wiki/rest/api/search?cql=type%3Dpage&limit=5"
    );
    let (client, transport) = fixture_client(&cloud_settings(), Vec::new());
    for relative_url in ["https://evil.test/rest", "/rest/../../x", "/rest/api?x=1"] {
        assert!(
            run(
                &client,
                ConfluenceOperation::ExecuteGenericConfluence {
                    method: "GET",
                    relative_url,
                    params: None,
                }
            )
            .await
            .starts_with("Confluence tool exception. relative_url must be")
        );
    }
    assert!(transport.requests().is_empty());

    let (client, _) = fixture_client(
        &cloud_settings(),
        vec![status(StatusCode::BAD_GATEWAY, None)],
    );
    let error = client
        .execute(ConfluenceOperation::ExecuteGenericConfluence {
            method: "PUT",
            relative_url: "/rest/api/content/1",
            params: Some("{}"),
        })
        .await
        .expect_err("unknown outcome");
    assert_eq!(error.code(), ConfluenceClientErrorCode::UnknownOutcome);
    assert!(!error.retryable());
}

/// #4246: a tree over the page limit is cut and says so.
#[tokio::test]
async fn a_page_tree_over_the_page_limit_is_cut_and_says_so() {
    let children = (0..1_001)
        .map(|index| json!({"id": format!("{}", index + 10), "title": "Page"}))
        .collect::<Vec<_>>();
    let mut answers = vec![ok(json!({"results": children}))];
    answers.extend((0..1_000).map(|_| ok(json!({"results": []}))));
    let (client, _) = fixture_client(&server_settings(), answers);
    let tree = run(&client, ConfluenceOperation::GetPageTree { page_id: "1" }).await;
    assert!(
        tree.ends_with(
            "\nNotice: the tree is cut: it shows the first 1000 pages. To see the rest, call get_page_tree on a page below '1'."
        ),
        "{}",
        &tree[tree.len().saturating_sub(300)..]
    );
}

/// #4247: a write takes any JSON value as its body, an array included; a
/// read needs named query parameters. The tool counts as a write whatever it
/// is given, so its approval and risk rules do not depend on the body.
#[tokio::test]
async fn a_generic_write_sends_an_array_body_and_a_generic_read_refuses_one() {
    let (client, transport) = fixture_client(&cloud_settings(), vec![ok(json!({"results": []}))]);
    assert!(test_catalog().contains(&("execute_generic_confluence", false)));
    let labels = r#"[{"prefix": "global", "name": "reviewed"}]"#;
    let output = run(
        &client,
        ConfluenceOperation::ExecuteGenericConfluence {
            method: "POST",
            relative_url: "/rest/api/content/1/label",
            params: Some(labels),
        },
    )
    .await;
    assert!(output.starts_with("HTTP: POST/rest/api/content/1/label -> 200OK"));
    assert_eq!(
        transport.requests()[0].body,
        Some(serde_json::from_str::<Value>(labels).expect("labels"))
    );

    let (client, transport) = fixture_client(&cloud_settings(), Vec::new());
    let output = run(
        &client,
        ConfluenceOperation::ExecuteGenericConfluence {
            method: "GET",
            relative_url: "/rest/api/search",
            params: Some(labels),
        },
    )
    .await;
    assert!(
        output.contains("For GET, params must be a JSON object of query parameters"),
        "{output}"
    );
    assert!(transport.requests().is_empty());
}

/// #1207 review round 2: the refusal reaches the run as a sentence naming
/// the setting, not as a toolkit that is listed enabled and does nothing.
#[tokio::test]
async fn a_refused_setting_is_named_in_the_run_notice() {
    let mut plain_http = server_settings();
    plain_http["confluence_configuration"]["base_url"] = json!("http://wiki.example.test");
    let version = json!({"tools": [
        {"id": "00000000-0000-0000-0000-000000000001", "type": "confluence", "toolkit_name": "wiki",
         "settings": with(server_settings(), "verify_ssl", json!(false))},
        {"id": "00000000-0000-0000-0000-000000000002", "type": "confluence", "toolkit_name": "old wiki", "settings": plain_http},
        {"id": "00000000-0000-0000-0000-000000000003", "type": "confluence", "toolkit_name": "served", "settings": server_settings()}
    ]});
    let snapshot = FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
        .expect("Confluence snapshot")
        .apply_policy(policy(&[]).as_ref());
    let materialized = materialize_configured_toolsets_reporting_refusals(
        &snapshot,
        &policy(&[]),
        &Map::new(),
        None,
        IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
    )
    .await
    .expect("a refused toolkit does not fail the agent");
    assert_eq!(materialized.toolsets.len(), 1);
    let notice = left_out_toolkits_notice_text(&materialized.left_out).expect("a notice");
    assert!(
        notice.contains(&format!(
            "toolkit 'wiki' (confluence) is not enabled on this worker: {}",
            UnsupportedSetting::VerifySslDisabled.reason()
        )),
        "{notice}"
    );
    assert!(notice.contains("verify_ssl=false is not supported by the Rust worker"));
    assert!(
        notice.contains(
            "toolkit 'old wiki' (confluence) is not enabled on this worker: a plain http:// base URL is not supported by the Rust worker"
        ),
        "{notice}"
    );
    assert!(!notice.contains(TOKEN));
}

fn spaceless_settings() -> Map<String, Value> {
    let mut settings = server_settings();
    settings.remove("space");
    settings
}

fn cql_of(url: &str) -> String {
    reqwest::Url::parse(url)
        .expect("search URL")
        .query_pairs()
        .find(|(name, _)| name == "cql")
        .map(|(_, value)| value.into_owned())
        .expect("a cql parameter")
}

#[tokio::test]
async fn a_calls_space_narrows_a_toolkit_without_one_and_only_repeats_one_with_one() {
    // No toolkit space: the call's space scopes the search; a placeholder
    // reads as no space at all.
    let (client, transport) = fixture_client(
        &spaceless_settings(),
        vec![
            ok(json!({"results": []})),
            ok(json!({"results": []})),
            ok(json!({"results": []})),
        ],
    );
    let _ = run(
        &client,
        ConfluenceOperation::SearchByTitle {
            query: "Plan",
            skip_images: false,
            space: Some(" 'OPS' "),
        },
    )
    .await;
    let _ = run(
        &client,
        ConfluenceOperation::SearchByTitle {
            query: "Plan",
            skip_images: false,
            space: Some("null"),
        },
    )
    .await;
    let _ = run(
        &client,
        ConfluenceOperation::SiteSearch {
            query: "Plan",
            space: Some("OPS"),
        },
    )
    .await;
    let requests = transport.requests();
    assert_eq!(
        cql_of(&requests[0].url),
        "(type=page and space=\"OPS\") and (title~\"Plan\")"
    );
    assert_eq!(cql_of(&requests[1].url), "(type=page) and (title~\"Plan\")");
    assert_eq!(
        cql_of(&requests[2].url),
        "(type=page and space=\"OPS\") and (siteSearch~\"Plan\")"
    );

    // A toolkit space wins: the same key (in any case) is accepted, another
    // one is refused before any request is sent.
    let (client, transport) = fixture_client(&server_settings(), vec![ok(json!({"results": []}))]);
    let output = run(
        &client,
        ConfluenceOperation::SearchPages {
            query: "Plan",
            skip_images: false,
            space: Some("OPS"),
        },
    )
    .await;
    assert_eq!(
        output,
        "This toolkit is restricted to Confluence space 'ENG'; space 'OPS' is outside its scope."
    );
    assert!(transport.requests().is_empty());
    let _ = run(
        &client,
        ConfluenceOperation::SearchPages {
            query: "Plan",
            skip_images: false,
            space: Some("eng"),
        },
    )
    .await;
    assert_eq!(
        cql_of(&transport.requests()[0].url),
        "(type=page and space=\"ENG\") and (title~\"Plan\" or text~\"Plan\")"
    );
}

#[tokio::test]
async fn title_lookups_take_the_calls_space_and_deletes_and_updates_need_one() {
    // A delete or an update by title with no space anywhere asks for one and
    // sends nothing.
    let (client, transport) = fixture_client(&spaceless_settings(), Vec::new());
    let required = "A Confluence space key is required for this operation because the toolkit has no space configured. Provide the 'space' parameter.";
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::DeletePage {
                page_id: None,
                page_title: Some("Old"),
                space: None,
            }
        )
        .await,
        required
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::UpdatePageByTitle {
                page_title: "Old",
                representation: None,
                new_title: None,
                new_body: Some("<p>x</p>"),
                new_labels: None,
                space: Some("  "),
            }
        )
        .await,
        required
    );
    assert!(transport.requests().is_empty());

    // With a space the title is looked up in it.
    let (client, transport) = fixture_client(
        &spaceless_settings(),
        vec![
            ok(json!({"results": [{"id": "77", "title": "Old"}]})),
            status(StatusCode::NO_CONTENT, None),
            ok(json!({"results": [{"id": "55", "title": "Spec"}]})),
            ok(json!({"results": []})),
        ],
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::DeletePage {
                page_id: None,
                page_title: Some("Old"),
                space: Some("OPS"),
            }
        )
        .await,
        "Page with ID '77' has been successfully deleted."
    );
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::GetPageIdByTitle {
                title: "Spec",
                page_type: None,
                space: Some("OPS"),
            }
        )
        .await,
        "55"
    );
    // Labels: the space joins the CQL.
    let _ = run(
        &client,
        ConfluenceOperation::ListPagesWithLabel {
            label: "runbook",
            space: Some("OPS"),
        },
    )
    .await;
    let requests = transport.requests();
    assert!(requests[0].url.contains("spaceKey=OPS&title=Old"));
    assert!(requests[2].url.contains("spaceKey=OPS&title=Spec"));
    assert_eq!(
        cql_of(&requests[3].url),
        "type=page AND label=\"runbook\" AND space=\"OPS\""
    );

    // A refusal for the toolkit's own space reaches the id lookup too.
    let (client, transport) = fixture_client(&server_settings(), Vec::new());
    assert_eq!(
        run(
            &client,
            ConfluenceOperation::GetPageIdByTitle {
                title: "Spec",
                page_type: None,
                space: Some("OPS"),
            }
        )
        .await,
        "This toolkit is restricted to Confluence space 'ENG'; space 'OPS' is outside its scope."
    );
    assert!(transport.requests().is_empty());
}

#[tokio::test]
async fn the_space_argument_is_served_on_the_tools_that_take_one() {
    let with_space = [
        "create_page",
        "create_pages",
        "delete_page",
        "get_page_id_by_title",
        "get_pages_with_label",
        "list_pages_with_label",
        "search_by_title",
        "search_pages",
        "site_search",
        "update_page_by_title",
    ];
    let (client, _) = fixture_client(&server_settings(), Vec::new());
    let api: Arc<dyn ConfluenceApi> = Arc::new(client);
    let readonly: Arc<dyn ReadonlyContext> = context();
    let toolset = test_build_with_api("wiki", &[], &policy(&[]), &api).expect("toolset");
    let tools = toolset.tools(readonly).await.expect("tools");
    for tool in &tools {
        let schema = tool.parameters_schema().expect("schema");
        assert_eq!(
            schema["properties"]["space"].is_object(),
            with_space.contains(&tool.name()),
            "{}",
            tool.name()
        );
    }
}
