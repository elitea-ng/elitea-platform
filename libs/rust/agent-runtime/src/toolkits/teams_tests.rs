//! The Teams toolkit against a fake Graph: what each tool sends, what it
//! returns, its limits, and how it fails. No test talks to Microsoft.

use std::collections::{BTreeMap, VecDeque};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_core::{AdkError, ErrorCategory, ErrorComponent, Tool, Toolset};
use adk_tool::SimpleToolContext;
use async_trait::async_trait;
use reqwest::header::{HeaderMap, HeaderValue, RETRY_AFTER};
use reqwest::{Request, StatusCode};
use serde_json::{Map, Value, json};

use super::families::microsoft_graph_common::{
    GraphError, GraphErrorKind, GraphTransport, RawResponse,
};
use super::families::teams::config::{TeamsBuildError, TeamsToolkitConfig};
use super::families::teams::text::{every_pattern_compiles, html_to_text, parse_time};
use super::families::teams::tools::{build_teams_toolset, served_tool_names, test_toolset_over};
use super::policy::ToolAdmissionPolicy;

const CREDENTIAL: &str = "00000000-0000-4000-8000-000000000124";
const AUTHORITY: &str = "https://login.microsoftonline.com/contoso";
const TOKEN: &str = "teams-token-value-1234567890";
const ME: &str = "11111111-1111-4111-8111-111111111111";
const ANNA: &str = "22222222-2222-4222-8222-222222222222";
const BEN: &str = "33333333-3333-4333-8333-333333333333";
const TEAM: &str = "44444444-4444-4444-8444-444444444444";
const CHAT: &str = "19:abc123@thread.v2";
const CHANNEL: &str = "19:general@thread.tacv2";

// ---------------------------------------------------------------------------
// A fake Graph
// ---------------------------------------------------------------------------

enum Reply {
    Answer(u16, Option<&'static str>, Vec<u8>),
    Lost,
    Never,
}

fn ok(body: &Value) -> Reply {
    status(200, body)
}

fn status(status: u16, body: &Value) -> Reply {
    Reply::Answer(status, None, body.to_string().into_bytes())
}

fn list(items: &Value) -> Reply {
    ok(&json!({"value": items}))
}

fn person(id: &str, name: &str, email: &str) -> Reply {
    ok(&json!({"id": id, "displayName": name, "mail": email}))
}

fn me() -> Reply {
    person(ME, "Me Myself", "me@contoso.com")
}

fn anna() -> Reply {
    person(ANNA, "Anna Lee", "anna@contoso.com")
}

struct FakeGraph {
    replies: Mutex<VecDeque<Reply>>,
    /// Method, address (decoded) and body of each request.
    seen: Mutex<Vec<(String, String, Value)>>,
}

impl FakeGraph {
    fn new<const N: usize>(replies: [Reply; N]) -> Arc<Self> {
        Arc::new(Self {
            replies: Mutex::new(replies.into()),
            seen: Mutex::new(Vec::new()),
        })
    }

    fn calls(&self) -> Vec<(String, String)> {
        self.seen
            .lock()
            .expect("seen")
            .iter()
            .map(|(method, url, _)| (method.clone(), url.clone()))
            .collect()
    }

    fn body(&self, index: usize) -> Value {
        self.seen.lock().expect("seen")[index].2.clone()
    }

    fn posts(&self) -> usize {
        self.calls().iter().filter(|call| call.0 == "POST").count()
    }
}

#[async_trait]
impl GraphTransport for FakeGraph {
    async fn execute(&self, request: Request, max_body: usize) -> Result<RawResponse, GraphError> {
        let url = request.url();
        let mut address = url.path().to_owned();
        for (name, value) in url.query_pairs() {
            address = format!("{address} {name}={value}");
        }
        let body = request
            .body()
            .and_then(|body| body.as_bytes())
            .and_then(|body| serde_json::from_slice(body).ok())
            .unwrap_or_default();
        self.seen
            .lock()
            .expect("seen")
            .push((request.method().to_string(), address, body));
        let reply = self.replies.lock().expect("replies").pop_front();
        match reply.expect("the fake Graph ran out of replies") {
            Reply::Answer(status, retry_after, body) => {
                let mut headers = HeaderMap::new();
                headers.insert("content-type", HeaderValue::from_static("application/json"));
                if let Some(seconds) = retry_after {
                    headers.insert(RETRY_AFTER, HeaderValue::from_static(seconds));
                }
                let oversize = body.len() > max_body;
                Ok(RawResponse {
                    status: StatusCode::from_u16(status).expect("a status"),
                    headers,
                    body: if oversize { Vec::new() } else { body },
                    oversize,
                })
            }
            Reply::Lost => Err(GraphError::new(GraphErrorKind::Timeout, "no answer")),
            Reply::Never => std::future::pending().await,
        }
    }
}

// ---------------------------------------------------------------------------
// Calling a tool
// ---------------------------------------------------------------------------

fn object(value: Value) -> Map<String, Value> {
    match value {
        Value::Object(object) => object,
        _ => panic!("an object"),
    }
}

fn settings(tools: &[String]) -> Map<String, Value> {
    object(json!({
        "teams_configuration": {
            "client_id": "client-id",
            "oauth_discovery_endpoint": AUTHORITY,
            "configuration_uuid": CREDENTIAL,
            "scopes": ["Chat.Read"],
        },
        "selected_tools": tools,
    }))
}

fn tokens() -> Map<String, Value> {
    object(json!({format!("{CREDENTIAL}:{AUTHORITY}"): {"access_token": TOKEN}}))
}

fn policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()))
}

fn context() -> Arc<SimpleToolContext> {
    Arc::new(SimpleToolContext::new("teams-test").with_function_call_id("teams-call"))
}

async fn tools(graph: &Arc<FakeGraph>) -> Vec<Arc<dyn Tool>> {
    let config = TeamsToolkitConfig::parse("team chat", &settings(&served_tool_names()), &tokens())
        .expect("settings");
    let transport: Arc<dyn GraphTransport> = graph.clone();
    test_toolset_over(config, &policy(), transport)
        .expect("a toolset")
        .tools(context())
        .await
        .expect("tools")
}

async fn call(graph: &Arc<FakeGraph>, tool: &str, arguments: Value) -> Result<Value, AdkError> {
    let tools = tools(graph).await;
    let tool = tools
        .iter()
        .find(|candidate| candidate.name() == tool)
        .expect("the tool");
    tool.execute(context(), arguments).await
}

async fn refusal(graph: &Arc<FakeGraph>, tool: &str, arguments: Value) -> AdkError {
    call(graph, tool, arguments).await.expect_err("a refusal")
}

fn message(id: &str, from: &str, at: &str, html: &str) -> Value {
    json!({
        "id": id,
        "messageType": "message",
        "createdDateTime": at,
        "lastModifiedDateTime": at,
        "from": {"user": {"id": from, "displayName": if from == ANNA { "Anna Lee" } else { "Me Myself" }}},
        "body": {"contentType": "html", "content": html},
    })
}

// ---------------------------------------------------------------------------
// Settings and sign-in
// ---------------------------------------------------------------------------

#[test]
fn a_credential_without_a_microsoft_authority_is_refused() {
    let parse = |endpoint: Value| {
        let mut settings = settings(&served_tool_names());
        settings["teams_configuration"]["oauth_discovery_endpoint"] = endpoint;
        TeamsToolkitConfig::parse("team chat", &settings, &tokens()).err()
    };
    assert_eq!(parse(json!(AUTHORITY)), None);
    for endpoint in [
        json!(null),
        json!("https://login.example.test/contoso"),
        json!("http://login.microsoftonline.com/contoso"),
        json!("https://login.microsoftonline.com/contoso?x=1"),
        json!("https://user@login.microsoftonline.com/contoso"),
    ] {
        assert_eq!(
            parse(endpoint.clone()),
            Some(TeamsBuildError::InvalidConfiguration),
            "{endpoint}"
        );
    }
}

#[tokio::test]
async fn without_a_token_every_tool_asks_for_the_sign_in() {
    let names = served_tool_names();
    let config =
        TeamsToolkitConfig::parse("team chat", &settings(&names), &Map::new()).expect("settings");
    let built = build_teams_toolset("team chat", config, &policy()).expect("a toolset");
    let tools = built.toolset.tools(context()).await.expect("tools");
    assert_eq!(tools.len(), names.len());
    for tool in tools {
        let error = tool
            .execute(context(), json!({}))
            .await
            .expect_err("a sign-in request");
        assert_ne!(error.component, ErrorComponent::Tool, "{}", tool.name());
    }
}

#[test]
fn only_known_tools_are_built_and_none_is_an_error() {
    let build = |names: &[String]| {
        let config = TeamsToolkitConfig::parse("team chat", &settings(names), &Map::new())
            .expect("settings");
        build_teams_toolset("team chat", config, &policy()).err()
    };
    assert_eq!(build(&["list_teams".to_owned(), "other".to_owned()]), None);
    assert_eq!(
        build(&["other".to_owned()]),
        Some(TeamsBuildError::UnsupportedSelection)
    );
}

#[tokio::test]
async fn the_two_sends_are_the_only_tools_that_change_something() {
    let changing: Vec<String> = tools(&FakeGraph::new([]))
        .await
        .iter()
        .filter(|tool| !tool.is_read_only() && !tool.is_concurrency_safe())
        .map(|tool| tool.name().to_owned())
        .collect();
    assert_eq!(changing, ["send_chat_message", "send_channel_message"]);
}

// ---------------------------------------------------------------------------
// Text
// ---------------------------------------------------------------------------

#[test]
fn message_html_becomes_plain_text() {
    assert!(every_pattern_compiles());
    for (html, text) in [
        (
            "<p>Hello&nbsp;<b>world</b></p><p>Next</p>",
            "Hello world\nNext",
        ),
        ("a<br/>b<BR>c", "a\nb\nc"),
        (r#"<at id="0">Anna Lee</at> look"#, "@Anna Lee look"),
        (
            r#"ok <emoji id="1" alt="👍" title="Like"></emoji>"#,
            "ok 👍",
        ),
        ("1 &lt; 2 &amp;&amp; x", "1 < 2 && x"),
        ("5 < 6", "5 < 6"),
    ] {
        assert_eq!(html_to_text(html), text, "{html}");
    }
}

#[test]
fn times_are_read_in_the_forms_a_model_writes() {
    let noon = parse_time("2026-09-23T12:00:00Z");
    assert!(noon.is_some());
    for text in [
        "2026-09-23T14:00:00+02:00",
        "2026-09-23T12:00:00",
        "2026-09-23 12:00:00",
    ] {
        assert_eq!(parse_time(text), noon, "{text}");
    }
    assert!(parse_time("2026-09-23") < noon);
    assert_eq!(parse_time("yesterday"), None);
}

// ---------------------------------------------------------------------------
// Teams and channels
// ---------------------------------------------------------------------------

#[tokio::test]
async fn teams_are_listed_by_part_of_the_name() {
    let teams = json!([
        {"id": TEAM, "displayName": "Platform", "description": "Core", "other": 1},
        {"id": ANNA, "displayName": "Sales", "description": null},
    ]);
    let graph = FakeGraph::new([list(&teams)]);
    let found = call(&graph, "list_teams", json!({"name_contains": "PLAT"})).await;
    assert_eq!(
        found.expect("teams"),
        json!({"count": 1, "truncated": false, "teams": [
            {"id": TEAM, "displayName": "Platform", "description": "Core"},
        ]})
    );
    assert!(graph.calls()[0].1.starts_with("/v1.0/me/joinedTeams "));
}

#[tokio::test]
async fn an_empty_list_says_so() {
    for (tool, arguments, replies) in [
        ("list_teams", json!({}), FakeGraph::new([list(&json!([]))])),
        (
            "list_channels",
            json!({"team": TEAM}),
            FakeGraph::new([list(&json!([]))]),
        ),
        (
            "list_chats",
            json!({}),
            FakeGraph::new([me(), list(&json!([]))]),
        ),
        (
            "search_teams_messages",
            json!({"query": "x"}),
            FakeGraph::new([list(&json!([]))]),
        ),
    ] {
        let found = call(&replies, tool, arguments).await.expect(tool);
        assert_eq!(found["count"], 0, "{tool}");
        assert!(found["note"].is_string(), "{tool}: {found}");
    }
}

#[tokio::test]
async fn a_mistyped_team_is_answered_with_near_names_and_nothing_is_posted() {
    let graph = FakeGraph::new([list(&json!([
        {"id": TEAM, "displayName": "Platform"},
        {"id": ANNA, "displayName": "Sales"},
    ]))]);
    let arguments = json!({"team": "Platfrom", "channel": "General", "message": "hi"});
    let error = refusal(&graph, "send_channel_message", arguments).await;
    assert_eq!(error.category, ErrorCategory::NotFound);
    assert!(error.message.contains("Did you mean: Platform?"), "{error}");
    assert!(error.message.contains("list_teams"), "{error}");
    assert_eq!(graph.posts(), 0);
}

#[tokio::test]
async fn two_channels_of_one_name_need_an_id() {
    let graph = FakeGraph::new([list(&json!([
        {"id": CHANNEL, "displayName": "News"},
        {"id": "19:other@thread.tacv2", "displayName": "news"},
    ]))]);
    let arguments = json!({"team": TEAM, "channel": "News", "message": "hi"});
    let error = refusal(&graph, "send_channel_message", arguments).await;
    assert!(error.message.contains("19:other@thread.tacv2"), "{error}");
    assert_eq!(graph.posts(), 0);
}

// ---------------------------------------------------------------------------
// Chats
// ---------------------------------------------------------------------------

fn chats() -> Value {
    let member = |id: &str, name: &str| json!({"userId": id, "displayName": name, "email": format!("{name}@contoso.com")});
    json!([
        {
            "id": CHAT, "chatType": "group", "topic": "Release",
            "viewpoint": {"lastMessageReadDateTime": "2026-09-01T00:00:00Z"},
            "members": [member(ME, "me"), member(ANNA, "anna"), member(BEN, "ben")],
            "lastMessagePreview": {
                "id": "5", "createdDateTime": "2026-09-02T00:00:00Z",
                "from": {"user": {"displayName": "Anna Lee"}},
                "body": {"contentType": "html", "content": "<p>Ship it</p>"},
            },
        },
        {
            "id": "19:one@unq.gbl.spaces", "chatType": "oneOnOne", "topic": null,
            "members": [member(ME, "me"), member(ANNA, "anna")],
        },
    ])
}

#[tokio::test]
async fn chats_show_other_members_the_last_message_and_unread() {
    let graph = FakeGraph::new([me(), list(&chats())]);
    let arguments = json!({"chat_type": "group", "max_members": 1});
    let found = call(&graph, "list_chats", arguments).await.expect("chats");
    assert_eq!(found["count"], 1);
    let chat = &found["chats"][0];
    assert_eq!(chat["member_count"], 3);
    assert_eq!(
        chat["members"],
        json!([{"displayName": "anna", "email": "anna@contoso.com"}])
    );
    assert_eq!(chat["members_truncated"], true);
    assert_eq!(chat["lastMessage"]["text"], "Ship it");
    assert_eq!(chat["has_unread"], true);
}

#[tokio::test]
async fn a_tenant_that_refuses_the_order_is_asked_without_it() {
    let refused = status(
        400,
        &json!({"error": {"code": "BadRequest", "message": "orderby"}}),
    );
    let graph = FakeGraph::new([me(), refused, list(&chats())]);
    let found = call(&graph, "list_chats", json!({})).await.expect("chats");
    assert_eq!(found["count"], 2);
    let calls = graph.calls();
    assert!(calls[1].1.contains("$orderby"));
    assert!(!calls[2].1.contains("$orderby"));
}

#[tokio::test]
async fn new_messages_are_the_unread_ones_of_others_oldest_first() {
    let chat = json!({
        "id": CHAT, "chatType": "group", "topic": "Release",
        "viewpoint": {"lastMessageReadDateTime": "2026-09-01T10:00:00Z"},
    });
    let messages = json!([
        message("4", ANNA, "2026-09-01T12:00:00Z", "<p>second</p>"),
        message("3", ME, "2026-09-01T11:30:00Z", "mine"),
        message("2", ANNA, "2026-09-01T11:00:00Z", "<b>first</b>"),
        message("1", ANNA, "2026-09-01T09:00:00Z", "read already"),
        {"id": "0", "messageType": "systemEventMessage", "createdDateTime": "2026-09-01T13:00:00Z"},
    ]);
    let graph = FakeGraph::new([ok(&chat), me(), list(&messages)]);
    let found = call(&graph, "find_chat_messages", json!({"chat": CHAT}))
        .await
        .expect("messages");
    let texts: Vec<&str> = found["messages"]
        .as_array()
        .expect("a list")
        .iter()
        .filter_map(|message| message["text"].as_str())
        .collect();
    assert_eq!(texts, ["first", "second"]);
    assert_eq!(found["new_means"], "unread");
    assert_eq!(found["watermark"], "2026-09-01T12:00:00.000Z");
    assert_eq!(found["latest_message_id"], "4");
}

#[tokio::test]
async fn a_page_that_is_cut_goes_on_from_its_last_message() {
    let chat = json!({"id": CHAT, "chatType": "group"});
    let messages = json!([
        message("3", ANNA, "2026-09-01T12:00:00Z", "three"),
        message("2", ANNA, "2026-09-01T11:00:00Z", "two"),
        message("1", ANNA, "2026-09-01T10:00:00Z", "one"),
    ]);
    let graph = FakeGraph::new([ok(&chat), me(), list(&messages)]);
    let arguments = json!({"chat": CHAT, "since": "2026-09-01", "limit": 2});
    let found = call(&graph, "find_chat_messages", arguments)
        .await
        .expect("messages");
    assert_eq!(found["count"], 2);
    assert_eq!(found["truncated"], true);
    assert_eq!(found["latest_message_id"], "2");
    assert_eq!(found["watermark"], "2026-09-01T11:00:00.000Z");
}

#[tokio::test]
async fn a_large_answer_is_cut_and_says_so() {
    let chat = json!({"id": CHAT, "chatType": "group"});
    let long = "x".repeat(4_000);
    let messages: Vec<Value> = (0..200)
        .map(|index| message(&index.to_string(), ANNA, "2026-09-01T12:00:00Z", &long))
        .collect();
    let graph = FakeGraph::new([ok(&chat), me(), list(&json!(messages))]);
    let arguments =
        json!({"chat": CHAT, "since": "2026-09-01", "limit": 500, "text_max_chars": 4000});
    let found = call(&graph, "find_chat_messages", arguments)
        .await
        .expect("messages");
    assert_eq!(found["truncated"], true);
    assert!(found.to_string().len() < 220 * 1_024);
    assert!(found["count"].as_u64().expect("a count") > 10);
}

#[tokio::test]
async fn addresses_of_the_wrong_kind_never_reach_graph() {
    for (tool, arguments, says) in [
        (
            "find_chat_messages",
            json!({"chat": CHANNEL}),
            "ID of a channel",
        ),
        (
            "send_channel_message",
            json!({"team": TEAM, "channel": "19:a_b@unq.gbl.spaces", "message": "x"}),
            "ID of a chat",
        ),
        (
            "find_chat_messages",
            json!({"chat": "19:abc/../../me"}),
            "not a Teams chat or channel ID",
        ),
        (
            "send_channel_message",
            json!({"team": TEAM, "channel": CHANNEL, "message": "x", "reply_to_message_id": "1/../2"}),
            "message ID",
        ),
        (
            "send_chat_message",
            json!({"recipients": ["Anna"], "message": "x"}),
            "email",
        ),
        (
            "find_chat_messages",
            json!({"chat": CHAT, "chta": 1}),
            "no argument 'chta'",
        ),
        ("list_chats", json!({"limit": 0}), "from 1 to 500"),
        (
            "send_chat_message",
            json!({"chat": CHAT, "recipients": ["anna@contoso.com"], "message": "x"}),
            "not both",
        ),
    ] {
        // Who the caller is may be asked; nothing else is.
        let graph = FakeGraph::new([me()]);
        let error = refusal(&graph, tool, arguments).await;
        assert_eq!(error.category, ErrorCategory::InvalidInput, "{error}");
        assert!(error.message.contains(says), "{error}");
        assert!(
            graph
                .calls()
                .iter()
                .all(|call| call.1.starts_with("/v1.0/me "))
        );
    }
}

// ---------------------------------------------------------------------------
// Search
// ---------------------------------------------------------------------------

fn hits(messages: &Value, more: bool) -> Reply {
    list(&json!([{"hitsContainers": [{"hits": messages, "moreResultsAvailable": more}]}]))
}

fn hit(id: &str, at: &str) -> Value {
    json!({"summary": "the <c0>release</c0>", "resource": {
        "id": id, "createdDateTime": at, "chatId": CHAT,
        "from": {"emailAddress": {"name": "Anna Lee", "address": "anna@contoso.com"}},
    }})
}

#[tokio::test]
async fn a_search_is_one_query_with_the_exact_time_applied_here() {
    let found = json!([
        hit("2", "2026-09-02T12:00:00Z"),
        hit("1", "2026-09-02T08:00:00Z")
    ]);
    let graph = FakeGraph::new([hits(&found, false)]);
    let arguments = json!({
        "query": "release OR rollout",
        "senders": ["Anna \"Lee"],
        "since": "2026-09-02T10:00:00Z",
    });
    let found = call(&graph, "search_teams_messages", arguments)
        .await
        .expect("hits");
    assert_eq!(found["count"], 1);
    assert_eq!(found["messages"][0]["id"], "2");
    assert_eq!(found["messages"][0]["summary"], "the release");
    assert_eq!(
        graph.body(0)["requests"][0]["query"]["queryString"],
        "(release OR rollout) AND (from:\"Anna Lee\") AND sent>=2026-09-02"
    );
}

#[tokio::test]
async fn a_search_without_a_permission_names_it() {
    let graph = FakeGraph::new([status(403, &json!({"error": {"code": "Forbidden"}}))]);
    let error = refusal(&graph, "search_teams_messages", json!({"query": "x"})).await;
    assert_eq!(error.category, ErrorCategory::Forbidden);
    assert!(error.message.contains("ChannelMessage.Read.All"), "{error}");
}

#[tokio::test(start_paused = true)]
async fn a_slow_search_returns_what_it_found() {
    let graph = FakeGraph::new([
        hits(&json!([hit("1", "2026-09-02T12:00:00Z")]), true),
        Reply::Never,
    ]);
    let found = call(&graph, "search_teams_messages", json!({"query": "x"}))
        .await
        .expect("the first page");
    assert_eq!(found["count"], 1);
    assert_eq!(found["more_available"], true);
    assert!(
        found["note"]
            .as_str()
            .expect("a note")
            .contains("time limit")
    );

    let error = refusal(
        &FakeGraph::new([Reply::Never]),
        "search_teams_messages",
        json!({"query": "x"}),
    )
    .await;
    assert_eq!(error.category, ErrorCategory::Timeout);
}

// ---------------------------------------------------------------------------
// Sending
// ---------------------------------------------------------------------------

fn sent() -> Reply {
    status(
        201,
        &json!({"id": "77", "createdDateTime": "2026-09-02T12:00:00Z"}),
    )
}

#[tokio::test]
async fn a_plain_message_is_sent_as_text() {
    let graph = FakeGraph::new([sent()]);
    let arguments = json!({"chat": CHAT, "message": "a < b\nc"});
    let result = call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    assert_eq!(result["status"], "sent");
    assert_eq!(result["message_id"], "77");
    assert_eq!(result["chat_id"], CHAT);
    assert_eq!(
        graph.body(0),
        json!({"body": {"contentType": "text", "content": "a < b\nc"}})
    );
}

#[tokio::test]
async fn a_mention_makes_the_message_html_with_its_text_escaped() {
    let graph = FakeGraph::new([anna(), person(BEN, "Ben <Ops>", "ben@contoso.com"), sent()]);
    let arguments = json!({
        "chat": CHAT,
        "message": "a < b\n@[anna@contoso.com] look",
        "mentions": ["ben@contoso.com", "anna@contoso.com"],
        "importance": "high",
    });
    call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    let body = graph.body(2);
    assert_eq!(
        body["body"]["content"],
        "<at id=\"0\">Ben &lt;Ops&gt;</at> a &lt; b<br><at id=\"1\">Anna Lee</at> look"
    );
    assert_eq!(body["importance"], "high");
    assert_eq!(body["mentions"][1]["mentioned"]["user"]["id"], ANNA);
}

#[tokio::test]
async fn a_wrong_mention_sends_nothing_and_starts_no_chat() {
    let missing = || status(404, &json!({"error": {"code": "NotFound"}}));
    let graph = FakeGraph::new([missing(), list(&json!([]))]);
    let arguments = json!({
        "recipients": ["anna@contoso.com"],
        "message": "hi",
        "mentions": ["nobody@contoso.com"],
    });
    let error = refusal(&graph, "send_chat_message", arguments).await;
    assert!(error.message.contains("nobody@contoso.com"), "{error}");
    assert_eq!(graph.posts(), 0);
}

#[tokio::test]
async fn a_message_that_is_too_long_is_not_sent() {
    let graph = FakeGraph::new([]);
    let arguments = json!({"chat": CHAT, "message": "x".repeat(29 * 1_024)});
    let error = refusal(&graph, "send_chat_message", arguments).await;
    assert_eq!(error.category, ErrorCategory::InvalidInput);
    assert!(error.message.contains("too long"), "{error}");
    assert!(graph.calls().is_empty());
}

#[tokio::test]
async fn a_group_is_found_by_its_exact_members_or_created() {
    let ben = || person(BEN, "Ben", "ben@contoso.com");
    let arguments = json!({"recipients": ["anna@contoso.com", "ben@contoso.com"], "message": "hi"});
    let graph = FakeGraph::new([me(), anna(), ben(), list(&chats()), sent()]);
    let result = call(&graph, "send_chat_message", arguments.clone())
        .await
        .expect("sent");
    assert_eq!(result["chat_id"], CHAT);
    assert_eq!(result["chat_created"], false);
    assert_eq!(graph.posts(), 1);

    let created = status(201, &json!({"id": "19:new@thread.v2"}));
    let graph = FakeGraph::new([me(), anna(), ben(), list(&json!([])), created, sent()]);
    let result = call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    assert_eq!(result["chat_id"], "19:new@thread.v2");
    assert_eq!(result["chat_created"], true);
    assert_eq!(graph.body(4)["members"].as_array().map(Vec::len), Some(3));
}

#[tokio::test]
async fn an_unclear_answer_to_a_send_is_never_followed_by_a_second_send() {
    for reply in [
        status(503, &json!({})),
        status(500, &json!({})),
        Reply::Lost,
    ] {
        let graph = FakeGraph::new([reply]);
        let arguments = json!({"chat": CHAT, "message": "hi"});
        let error = refusal(&graph, "send_chat_message", arguments).await;
        assert_eq!(graph.posts(), 1);
        assert!(error.message.contains("may or may not be sent"), "{error}");
        assert!(!error.retry.should_retry);
    }
}

#[tokio::test]
async fn an_unclear_answer_to_the_creation_of_a_chat_sends_no_message() {
    let graph = FakeGraph::new([me(), anna(), Reply::Lost]);
    let arguments = json!({"recipients": ["anna@contoso.com"], "message": "hi"});
    let error = refusal(&graph, "send_chat_message", arguments).await;
    assert!(
        error.message.contains("The message was not sent"),
        "{error}"
    );
    assert_eq!(graph.posts(), 1);
}

#[tokio::test]
async fn a_success_that_cannot_be_read_is_still_a_success() {
    let graph = FakeGraph::new([Reply::Answer(201, None, b"{\"id\": \"7".to_vec())]);
    let result = call(
        &graph,
        "send_chat_message",
        json!({"chat": CHAT, "message": "hi"}),
    )
    .await
    .expect("sent");
    assert_eq!(result["status"], "sent");
    assert_eq!(result.get("message_id"), None);
}

#[tokio::test(start_paused = true)]
async fn a_throttled_send_waits_as_long_as_graph_asks() {
    let throttled = Reply::Answer(429, Some("7"), b"{}".to_vec());
    let graph = FakeGraph::new([throttled, sent()]);
    let start = tokio::time::Instant::now();
    call(
        &graph,
        "send_chat_message",
        json!({"chat": CHAT, "message": "hi"}),
    )
    .await
    .expect("sent");
    assert!(start.elapsed() >= Duration::from_secs(7));
    assert_eq!(graph.posts(), 2);
}

#[tokio::test]
async fn a_reply_goes_to_its_thread_and_has_no_subject() {
    let graph = FakeGraph::new([sent()]);
    let arguments = json!({
        "team": TEAM, "channel": CHANNEL, "message": "hi",
        "subject": "Release", "reply_to_message_id": "1727085300123",
    });
    let result = call(&graph, "send_channel_message", arguments)
        .await
        .expect("sent");
    assert_eq!(result["thread_id"], "1727085300123");
    assert!(
        graph.calls()[0]
            .1
            .ends_with("/messages/1727085300123/replies")
    );
    assert_eq!(graph.body(0).get("subject"), None);
}

#[tokio::test]
async fn refusals_name_the_permission_or_the_place_to_look() {
    let chat = json!({"chat": CHAT, "message": "hi"});
    let post = json!({"team": TEAM, "channel": CHANNEL, "message": "hi"});
    for (code, tool, arguments, says) in [
        (403, "send_chat_message", &chat, "ChatMessage.Send"),
        (403, "send_channel_message", &post, "ChannelMessage.Send"),
        (404, "send_chat_message", &chat, "list_chats"),
        (404, "send_channel_message", &post, "list_channels"),
        (413, "send_chat_message", &chat, "too long"),
    ] {
        let graph = FakeGraph::new([status(code, &json!({"error": {"code": "x"}}))]);
        let error = refusal(&graph, tool, arguments.clone()).await;
        assert!(error.message.contains(says), "{code}: {error}");
        assert_eq!(graph.posts(), 1);
    }
}

#[tokio::test]
async fn a_rejected_token_asks_for_the_sign_in() {
    let graph = FakeGraph::new([status(401, &json!({}))]);
    let error = refusal(&graph, "list_teams", json!({})).await;
    assert_ne!(error.component, ErrorComponent::Tool);
}

#[tokio::test]
async fn an_answer_that_is_cut_off_or_hostile_is_an_error_without_the_token() {
    let echo = format!("{{\"error\": {{\"message\": \"bad {TOKEN}\"}}}}");
    for reply in [
        Reply::Answer(200, None, b"{\"value\": [".to_vec()),
        Reply::Answer(200, None, b"[]".to_vec()),
        Reply::Answer(400, None, echo.into_bytes()),
    ] {
        let error = refusal(&FakeGraph::new([reply]), "list_teams", json!({})).await;
        assert_eq!(error.component, ErrorComponent::Tool);
        assert!(!error.message.contains(TOKEN), "{error}");
    }
    // An ID that would leave its place in the path is not used.
    let graph = FakeGraph::new([list(
        &json!([{"id": "../../me", "displayName": "Platform"}]),
    )]);
    let arguments = json!({"team": "Platform"});
    refusal(&graph, "list_channels", arguments).await;
    assert_eq!(graph.calls().len(), 1);
}
