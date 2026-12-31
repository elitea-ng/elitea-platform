//! The Teams toolkit against a fake Graph: what each tool sends, what it
//! returns, its limits, and how it fails. No test talks to Microsoft.

use std::sync::Arc;
use std::time::Duration;

use adk_core::{AdkError, ErrorCategory, ErrorComponent};
use async_trait::async_trait;
use reqwest::Request;
use serde_json::{Map, Value, json};

use super::families::microsoft_delegated::config::DelegatedToolkitConfig;
use super::families::microsoft_delegated::toolset::{
    DelegatedToolsetError, MaterializedDelegatedToolset,
};
use super::families::microsoft_graph_common::{
    GraphError, GraphErrorKind, GraphTransport, RawResponse,
};
use super::families::teams::catalogue::teams_type_entry;
use super::families::teams::text::{every_pattern_compiles, html_to_text, parse_time};
use super::families::teams::tools::{build_over, build_teams_toolset, served_tool_names};
use super::microsoft_mock::{
    MockGraph, TOKEN, graph_error, page, policy, run, settings, tokens, tools,
};

const ME: &str = "11111111-1111-4111-8111-111111111111";
const ANNA: &str = "22222222-2222-4222-8222-222222222222";
const BEN: &str = "33333333-3333-4333-8333-333333333333";
const TEAM: &str = "44444444-4444-4444-8444-444444444444";
const CHAT: &str = "19:abc123@thread.v2";
const CHANNEL: &str = "19:general@thread.tacv2";

type Reply = (u16, Value);

fn list(items: &Value) -> Reply {
    page(items.as_array().expect("a list"))
}

fn person(id: &str, name: &str, email: &str) -> Reply {
    (200, json!({"id": id, "displayName": name, "mail": email}))
}

fn me() -> Reply {
    person(ME, "Me Myself", "me@contoso.com")
}

fn anna() -> Reply {
    person(ANNA, "Anna Lee", "anna@contoso.com")
}

/// A Graph that stops answering when the mock has no reply left.
struct Silent {
    graph: Arc<MockGraph>,
    replies: usize,
    /// The connection is lost; otherwise no answer ever comes.
    lost: bool,
}

impl Silent {
    fn after(replies: Vec<Reply>, lost: bool) -> Arc<Self> {
        Arc::new(Self {
            replies: replies.len(),
            graph: MockGraph::new(replies),
            lost,
        })
    }
}

#[async_trait]
impl GraphTransport for Silent {
    async fn execute(&self, request: Request, max: usize) -> Result<RawResponse, GraphError> {
        if self.graph.seen().len() < self.replies {
            return self.graph.execute(request, max).await;
        }
        if self.lost {
            return Err(GraphError::new(GraphErrorKind::Timeout, "no answer"));
        }
        std::future::pending().await
    }
}

fn config(selected: &[&str], tokens: &Map<String, Value>) -> DelegatedToolkitConfig {
    let settings = settings("teams_configuration", selected, None);
    DelegatedToolkitConfig::parse(
        "teams",
        "team chat",
        "teams_configuration",
        &settings,
        tokens,
    )
    .expect("settings")
}

fn toolset(transport: Arc<dyn GraphTransport>) -> MaterializedDelegatedToolset {
    let names = served_tool_names();
    let names: Vec<&str> = names.iter().map(String::as_str).collect();
    build_over("team chat", config(&names, &tokens()), &policy(), transport).expect("a toolset")
}

/// What `chat` as an ID is compared with before a send.
fn chat_with_topic() -> Reply {
    (
        200,
        json!({"id": CHAT, "chatType": "group", "topic": "Release"}),
    )
}

fn named_team() -> Reply {
    (200, json!({"id": TEAM, "displayName": "Platform"}))
}

fn named_channel() -> Reply {
    (200, json!({"id": CHANNEL, "displayName": "General"}))
}

fn to_chat() -> Value {
    json!({"chat": CHAT, "topic": "Release", "message": "hi"})
}

fn to_channel() -> Value {
    json!({
        "team": TEAM, "team_name": "Platform",
        "channel": CHANNEL, "channel_name": "General", "message": "hi",
    })
}

async fn call(graph: &Arc<MockGraph>, tool: &str, arguments: Value) -> Result<Value, AdkError> {
    run(&toolset(graph.clone()).toolset, tool, arguments).await
}

async fn refusal(graph: &Arc<MockGraph>, tool: &str, arguments: Value) -> AdkError {
    call(graph, tool, arguments).await.expect_err("a refusal")
}

fn posts(graph: &MockGraph) -> usize {
    let calls = graph.calls();
    calls.iter().filter(|call| call.starts_with("POST")).count()
}

fn body(graph: &MockGraph, index: usize) -> Value {
    graph.seen()[index].body.clone()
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

#[tokio::test]
async fn without_a_token_every_tool_asks_for_the_sign_in() {
    let names = served_tool_names();
    let selected: Vec<&str> = names.iter().map(String::as_str).collect();
    let built = build_teams_toolset("team chat", config(&selected, &Map::new()), &policy())
        .expect("a toolset");
    assert_eq!(tools(&built.toolset).await.len(), names.len());
    for name in names {
        let error = run(&built.toolset, &name, json!({}))
            .await
            .expect_err("a sign-in request");
        assert_ne!(error.component, ErrorComponent::Tool, "{name}");
    }
}

#[test]
fn a_selection_without_a_teams_tool_is_not_built() {
    let build = |selected: &[&str]| {
        build_teams_toolset("team chat", config(selected, &Map::new()), &policy()).err()
    };
    assert_eq!(build(&["list_teams", "other"]), None);
    assert_eq!(
        build(&["other"]),
        Some(DelegatedToolsetError::UnsupportedSelection)
    );
}

#[tokio::test]
async fn the_two_sends_are_the_only_tools_that_change_something() {
    let toolset = toolset(MockGraph::new(Vec::new()));
    let changing: Vec<String> = tools(&toolset.toolset)
        .await
        .iter()
        .filter(|tool| !tool.is_read_only() && !tool.is_concurrency_safe())
        .map(|tool| tool.name().to_owned())
        .collect();
    assert_eq!(changing, ["send_chat_message", "send_channel_message"]);
}

#[tokio::test]
async fn the_tools_carry_the_schemas_the_catalogue_serves() {
    let entry = teams_type_entry();
    let toolset = toolset(MockGraph::new(Vec::new()));
    for tool in tools(&toolset.toolset).await {
        assert_eq!(
            tool.parameters_schema().as_ref(),
            entry["args_schemas"].get(tool.name()),
            "{}",
            tool.name()
        );
        assert!(tool.description().contains("Toolkit: team chat"));
    }
    let settings = &entry["settings"]["properties"];
    assert_eq!(
        settings["selected_tools"]["items"]["enum"],
        json!(served_tool_names())
    );
    assert_eq!(settings["access"]["default"], "read_only");
}

#[tokio::test]
async fn a_request_carries_the_token_and_no_mail_header() {
    let graph = MockGraph::new(vec![list(&json!([]))]);
    call(&graph, "list_teams", json!({})).await.expect("teams");
    let seen = &graph.seen()[0];
    assert_eq!(seen.authorization, format!("Bearer {TOKEN}"));
    assert_eq!(seen.prefer, "");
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
    let graph = MockGraph::new(vec![list(&teams)]);
    let found = call(&graph, "list_teams", json!({"name_contains": "PLAT"})).await;
    assert_eq!(
        found.expect("teams"),
        json!({"count": 1, "truncated": false, "teams": [
            {"id": TEAM, "displayName": "Platform", "description": "Core"},
        ]})
    );
    assert_eq!(graph.calls(), ["GET /joinedTeams"]);
}

#[tokio::test]
async fn an_empty_list_says_so() {
    for (tool, arguments, replies) in [
        (
            "list_teams",
            json!({}),
            MockGraph::new(vec![list(&json!([]))]),
        ),
        (
            "list_channels",
            json!({"team": TEAM}),
            MockGraph::new(vec![list(&json!([]))]),
        ),
        (
            "list_chats",
            json!({}),
            MockGraph::new(vec![me(), list(&json!([]))]),
        ),
        (
            "search_teams_messages",
            json!({"query": "x"}),
            MockGraph::new(vec![list(&json!([]))]),
        ),
    ] {
        let found = call(&replies, tool, arguments).await.expect(tool);
        assert_eq!(found["count"], 0, "{tool}");
        assert!(found["note"].is_string(), "{tool}: {found}");
    }
}

#[tokio::test]
async fn a_mistyped_team_is_answered_with_near_names_and_nothing_is_posted() {
    let graph = MockGraph::new(vec![list(&json!([
        {"id": TEAM, "displayName": "Platform"},
        {"id": ANNA, "displayName": "Sales"},
    ]))]);
    let arguments = json!({"team": "Platfrom", "channel": "General", "message": "hi"});
    let error = refusal(&graph, "send_channel_message", arguments).await;
    assert_eq!(error.category, ErrorCategory::NotFound);
    assert!(error.message.contains("Did you mean: Platform?"), "{error}");
    assert!(error.message.contains("list_teams"), "{error}");
    assert_eq!(posts(&graph), 0);
}

#[tokio::test]
async fn two_channels_of_one_name_need_an_id() {
    let graph = MockGraph::new(vec![list(&json!([
        {"id": CHANNEL, "displayName": "News"},
        {"id": "19:other@thread.tacv2", "displayName": "news"},
    ]))]);
    let arguments = json!({"team": TEAM, "channel": "News", "message": "hi"});
    let error = refusal(&graph, "send_channel_message", arguments).await;
    assert!(error.message.contains("19:other@thread.tacv2"), "{error}");
    assert_eq!(posts(&graph), 0);
}

// ---------------------------------------------------------------------------
// Chats
// ---------------------------------------------------------------------------

fn member(id: &str, name: &str) -> Value {
    json!({"userId": id, "displayName": name, "email": format!("{name}@contoso.com")})
}

fn chats() -> Value {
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
    let graph = MockGraph::new(vec![me(), list(&chats())]);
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
    let refused = graph_error(400, "BadRequest");
    let graph = MockGraph::new(vec![me(), refused, list(&chats())]);
    let found = call(&graph, "list_chats", json!({})).await.expect("chats");
    assert_eq!(found["count"], 2);
    let seen = graph.seen();
    assert!(seen[1].query.contains_key("$orderby"));
    assert!(!seen[2].query.contains_key("$orderby"));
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
    let graph = MockGraph::new(vec![(200, chat), me(), list(&messages)]);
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
    let graph = MockGraph::new(vec![(200, chat), me(), list(&messages)]);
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
    let graph = MockGraph::new(vec![(200, chat), me(), list(&json!(messages))]);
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
            "not a Microsoft Graph id",
        ),
        (
            "send_channel_message",
            json!({"team": TEAM, "channel": CHANNEL, "message": "x", "reply_to_message_id": "1/../2"}),
            "reply_to_message_id is not",
        ),
        (
            "send_chat_message",
            json!({"recipients": ["Anna"], "message": "x"}),
            "email",
        ),
        (
            "find_chat_messages",
            json!({"chat": CHAT, "chta": 1}),
            "no argument named 'chta'",
        ),
        ("list_chats", json!({"limit": 0}), "at least 1"),
        (
            "send_chat_message",
            json!({"chat": "Release", "recipients": ["anna@contoso.com"], "message": "x"}),
            "not both",
        ),
    ] {
        // Who the caller is may be asked; nothing else is.
        let graph = MockGraph::new(vec![me()]);
        let error = refusal(&graph, tool, arguments).await;
        assert_eq!(error.category, ErrorCategory::InvalidInput, "{error}");
        assert!(error.message.contains(says), "{error}");
        assert!(graph.calls().iter().all(|call| call == "GET "), "{error}");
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
    let graph = MockGraph::new(vec![hits(&found, false)]);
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
        body(&graph, 0)["requests"][0]["query"]["queryString"],
        "(release OR rollout) AND (from:\"Anna Lee\") AND sent>=2026-09-02"
    );
}

#[tokio::test]
async fn a_search_without_a_permission_names_it() {
    let graph = MockGraph::new(vec![graph_error(403, "Forbidden")]);
    let error = refusal(&graph, "search_teams_messages", json!({"query": "x"})).await;
    assert_eq!(error.category, ErrorCategory::Forbidden);
    assert!(error.message.contains("ChannelMessage.Read.All"), "{error}");
}

#[tokio::test(start_paused = true)]
async fn a_slow_search_returns_what_it_found() {
    let first = hits(&json!([hit("1", "2026-09-02T12:00:00Z")]), true);
    let search = json!({"query": "x"});
    let slow = toolset(Silent::after(vec![first], false));
    let found = run(&slow.toolset, "search_teams_messages", search.clone())
        .await
        .expect("the first page");
    assert_eq!(found["count"], 1);
    assert_eq!(found["more_available"], true);
    assert!(
        found["note"]
            .as_str()
            .is_some_and(|note| note.contains("time limit"))
    );

    let silent = toolset(Silent::after(Vec::new(), false));
    let error = run(&silent.toolset, "search_teams_messages", search)
        .await
        .expect_err("no page at all");
    assert_eq!(error.category, ErrorCategory::Timeout);
}

// ---------------------------------------------------------------------------
// Sending
// ---------------------------------------------------------------------------

fn sent() -> Reply {
    (
        201,
        json!({"id": "77", "createdDateTime": "2026-09-02T12:00:00Z"}),
    )
}

#[tokio::test]
async fn a_plain_message_is_sent_as_text() {
    let graph = MockGraph::new(vec![chat_with_topic(), sent()]);
    let arguments = json!({"chat": CHAT, "topic": "release", "message": "a < b\nc"});
    let result = call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    assert_eq!(result["status"], "sent");
    assert_eq!(result["message_id"], "77");
    assert_eq!(result["chat_id"], CHAT);
    assert_eq!(
        body(&graph, 1),
        json!({"body": {"contentType": "text", "content": "a < b\nc\n\nGenerated with Elitea AI"}})
    );
}

#[tokio::test]
async fn a_personal_chat_id_is_an_id_and_never_an_email() {
    let id = format!("19:{ANNA}_{ME}@unq.gbl.spaces");
    let graph = MockGraph::new(vec![
        (
            200,
            json!({"id": id, "chatType": "oneOnOne", "topic": null}),
        ),
        me(),
        list(&json!([member(ME, "me"), member(ANNA, "anna")])),
        sent(),
    ]);
    let arguments = json!({"chat": id, "recipients": ["Anna@contoso.com"], "message": "hi"});
    call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    let calls = graph.calls();
    assert_eq!(calls.len(), 4);
    assert!(calls[3].starts_with("POST ") && calls[3].ends_with("/messages"));
    assert!(calls[3].contains("@unq.gbl.spaces"), "{calls:?}");

    for crafted in [
        "19:x@unq.gbl.spaces/../../me",
        "19:x@unq.gbl.spaces?a=b",
        "19:x@unq.gbl.spaces%2F..",
        "19:x@unq.gbl.spaces#a",
    ] {
        for tool in ["send_chat_message", "find_chat_messages"] {
            let graph = MockGraph::new(Vec::new());
            let mut arguments = json!({"chat": crafted});
            if tool == "send_chat_message" {
                arguments["message"] = json!("hi");
            }
            let error = refusal(&graph, tool, arguments).await;
            assert!(
                error.message.contains("not a Microsoft Graph id"),
                "{error}"
            );
            assert_eq!(graph.calls(), [] as [String; 0]);
        }
    }
}

/// The call sends nothing, and the error says what the target really is.
async fn sends_nothing(replies: Vec<Reply>, tool: &str, arguments: Value, says: &str) {
    let graph = MockGraph::new(replies);
    let error = refusal(&graph, tool, arguments).await;
    assert!(error.message.contains(says), "{says}: {error}");
    assert_eq!(posts(&graph), 0);
}

#[tokio::test]
async fn a_chat_id_needs_the_real_topic_or_the_real_people_beside_it() {
    let tool = "send_chat_message";
    for arguments in [
        json!({"chat": CHAT, "message": "hi"}),
        json!({"chat": CHAT, "topic": "Launch", "message": "hi"}),
    ] {
        sends_nothing(vec![chat_with_topic()], tool, arguments, "\"Release\"").await;
    }

    let no_topic = || {
        vec![
            (200, json!({"id": CHAT, "chatType": "group", "topic": null})),
            me(),
            list(&json!([
                member(ME, "me"),
                member(ANNA, "anna"),
                member(BEN, "ben")
            ])),
        ]
    };
    for recipients in [
        json!([]),
        json!(["anna@contoso.com"]),
        json!(["anna@contoso.com", "eve@contoso.com"]),
    ] {
        let arguments = json!({"chat": CHAT, "recipients": recipients, "message": "hi"});
        let real = "anna@contoso.com, ben@contoso.com";
        sends_nothing(no_topic(), tool, arguments, real).await;
    }
    let arguments = json!({"chat": CHAT, "topic": "Release", "message": "hi"});
    sends_nothing(no_topic(), tool, arguments, "has no topic").await;

    let mut replies = no_topic();
    replies.push(sent());
    let graph = MockGraph::new(replies);
    let arguments = json!({
        "chat": CHAT, "message": "hi",
        "recipients": ["ben@contoso.com", "anna@contoso.com"],
    });
    call(&graph, tool, arguments).await.expect("sent");
    assert_eq!(posts(&graph), 1);
}

#[tokio::test]
async fn many_people_of_a_chat_are_named_by_domain() {
    let mut members: Vec<Value> = (0..20)
        .map(|n| json!({"userId": format!("u{n}"), "email": format!("p{n}@contoso.com")}))
        .collect();
    members.push(json!({"userId": "guest", "email": "guest@fabrikam.com"}));
    members.push(member(ME, "me"));
    let graph = MockGraph::new(vec![
        (200, json!({"id": CHAT, "chatType": "group", "topic": null})),
        me(),
        page(&members),
        sent(),
    ]);
    let arguments = json!({
        "chat": CHAT, "message": "hi",
        "recipients": ["20 at contoso.com", "1 at fabrikam.com"],
    });
    call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    assert_eq!(posts(&graph), 1);
}

#[tokio::test]
async fn a_team_or_channel_id_needs_its_real_name_beside_it() {
    let tool = "send_channel_message";
    for (argument, given, says) in [
        ("team_name", Value::Null, "\"Platform\""),
        ("team_name", json!("Sales"), "\"Platform\""),
        ("channel_name", Value::Null, "\"General\""),
        ("channel_name", json!("News"), "\"General\""),
    ] {
        let mut arguments = to_channel();
        arguments[argument] = given;
        let replies = vec![named_team(), named_channel()];
        sends_nothing(replies, tool, arguments, says).await;
    }
    // The person who approves reads both names, so both must be true.
    let teams = list(&json!([{"id": TEAM, "displayName": "Platform"}]));
    let mut arguments = to_channel();
    arguments["team"] = json!("Platform");
    arguments["team_name"] = json!("Sales");
    sends_nothing(vec![teams], tool, arguments, "\"Platform\"").await;
}

#[tokio::test]
async fn a_name_found_in_a_cut_list_is_enough_to_read_and_not_to_send() {
    let many = |name: &str, id: &str, count: usize| {
        let mut items = vec![json!({"id": id, "topic": name, "displayName": name})];
        items.extend((0..count).map(|n| json!({"id": "19:x@thread.v2", "topic": format!("t{n}")})));
        page(&items)
    };
    let to_chat = json!({"chat": "Release", "message": "hi"});
    let chats = many("Release", CHAT, 500);
    let says = "the chat ID with topic";
    sends_nothing(
        vec![chats.clone()],
        "send_chat_message",
        to_chat.clone(),
        says,
    )
    .await;

    let graph = MockGraph::new(vec![many("Release", CHAT, 499), sent()]);
    call(&graph, "send_chat_message", to_chat)
        .await
        .expect("the whole list was seen");

    let read = json!({"chat": "Release", "since": "2026-09-01"});
    let chat = (200, json!({"id": CHAT, "chatType": "group"}));
    let graph = MockGraph::new(vec![chats, chat, me(), list(&json!([]))]);
    call(&graph, "find_chat_messages", read)
        .await
        .expect("a read");

    let post = "send_channel_message";
    let by_team = json!({"team": "Platform", "channel": CHANNEL, "message": "hi"});
    let teams = many("Platform", TEAM, 1_000);
    sends_nothing(vec![teams], post, by_team, "the team ID with team_name").await;
    let by_channel = json!({"team": TEAM, "channel": "News", "message": "hi"});
    let channels = many("News", CHANNEL, 1_000);
    let says = "the channel ID with channel_name";
    sends_nothing(vec![channels], post, by_channel, says).await;
}

#[tokio::test]
async fn nothing_the_person_reads_is_only_an_id() {
    let tool = "send_chat_message";
    let by_id = json!({"recipients": [ANNA], "message": "hi"});
    sends_nothing(Vec::new(), tool, by_id, "must be emails").await;
    let mentioned = json!({"recipients": ["anna@contoso.com"], "mentions": [BEN], "message": "hi"});
    sends_nothing(Vec::new(), tool, mentioned, "mentions must be emails").await;
    let mut in_text = to_channel();
    in_text["message"] = json!(format!("@[{ANNA}] look"));
    let post = "send_channel_message";
    sends_nothing(Vec::new(), post, in_text, "mentions must be emails").await;
    let two_names = json!({"chat": "Release", "topic": "Launch", "message": "hi"});
    sends_nothing(Vec::new(), tool, two_names, "already names the chat").await;
}

#[tokio::test]
async fn a_target_that_may_not_be_read_names_the_permission() {
    for (tool, arguments, permission) in [
        ("send_chat_message", to_chat(), "Chat.Read"),
        ("send_channel_message", to_channel(), "Team.ReadBasic.All"),
    ] {
        let replies = vec![graph_error(403, "Forbidden")];
        sends_nothing(replies, tool, arguments, permission).await;
    }
}

#[tokio::test]
async fn a_mention_makes_the_message_html_with_its_text_escaped() {
    let graph = MockGraph::new(vec![
        anna(),
        person(BEN, "Ben <Ops>", "ben@contoso.com"),
        chat_with_topic(),
        sent(),
    ]);
    let arguments = json!({
        "chat": CHAT,
        "topic": "Release",
        "message": "a < b\n@[anna@contoso.com] look",
        "mentions": ["ben@contoso.com", "anna@contoso.com"],
        "importance": "high",
    });
    call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    let body = body(&graph, 3);
    assert_eq!(
        body["body"]["content"],
        "<at id=\"0\">Ben &lt;Ops&gt;</at> a &lt; b<br><at id=\"1\">Anna Lee</at> look<br><br>Generated with Elitea AI"
    );
    assert_eq!(body["importance"], "high");
    assert_eq!(body["mentions"][1]["mentioned"]["user"]["id"], ANNA);
}

#[tokio::test]
async fn html_cannot_show_one_name_and_notify_another_person() {
    for tag in [
        "<at id=\"0\">Ben</at>",
        "<AT\tid=0>Ben</AT>",
        "< at id=0>Ben",
        "Ben</ at>",
        "Hi <at",
    ] {
        let mut arguments = to_chat();
        arguments["html"] = json!(true);
        arguments["message"] = json!(tag);
        arguments["mentions"] = json!(["anna@contoso.com"]);
        sends_nothing(Vec::new(), "send_chat_message", arguments, "<at> tag").await;
    }
    // Other tags stay, and the name is the one Microsoft gives.
    let graph = MockGraph::new(vec![anna(), chat_with_topic(), sent()]);
    let mut arguments = to_chat();
    arguments["html"] = json!(true);
    arguments["message"] = json!("<b>Hi</b> <attr>x</attr> @[anna@contoso.com]");
    call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    let content = body(&graph, 2)["body"]["content"].clone();
    let content = content.as_str().expect("text");
    assert!(content.contains("<at id=\"0\">Anna Lee</at>"), "{content}");
    assert!(content.starts_with("<b>Hi</b> <attr>"), "{content}");
}

#[tokio::test]
async fn a_wrong_mention_sends_nothing_and_starts_no_chat() {
    let graph = MockGraph::new(vec![graph_error(404, "NotFound"), list(&json!([]))]);
    let arguments = json!({
        "recipients": ["anna@contoso.com"],
        "message": "hi",
        "mentions": ["nobody@contoso.com"],
    });
    let error = refusal(&graph, "send_chat_message", arguments).await;
    assert!(error.message.contains("nobody@contoso.com"), "{error}");
    assert_eq!(posts(&graph), 0);
}

#[tokio::test]
async fn a_message_that_is_too_long_is_not_sent() {
    let graph = MockGraph::new(vec![]);
    let arguments = json!({"chat": CHAT, "message": "x".repeat(29 * 1_024)});
    let error = refusal(&graph, "send_chat_message", arguments).await;
    assert_eq!(error.category, ErrorCategory::InvalidInput);
    assert!(error.message.contains("too long"), "{error}");
    assert_eq!(graph.calls(), [] as [String; 0]);
}

#[tokio::test]
async fn a_group_is_found_by_its_exact_members_or_created() {
    let ben = || person(BEN, "Ben", "ben@contoso.com");
    let arguments = json!({"recipients": ["anna@contoso.com", "ben@contoso.com"], "message": "hi"});
    let graph = MockGraph::new(vec![me(), anna(), ben(), list(&chats()), sent()]);
    let result = call(&graph, "send_chat_message", arguments.clone())
        .await
        .expect("sent");
    assert_eq!(result["chat_id"], CHAT);
    assert_eq!(result["chat_created"], false);
    assert_eq!(posts(&graph), 1);

    let created = (201, json!({"id": "19:new@thread.v2"}));
    let graph = MockGraph::new(vec![me(), anna(), ben(), list(&json!([])), created, sent()]);
    let result = call(&graph, "send_chat_message", arguments)
        .await
        .expect("sent");
    assert_eq!(result["chat_id"], "19:new@thread.v2");
    assert_eq!(result["chat_created"], true);
    assert_eq!(body(&graph, 4)["members"].as_array().map(Vec::len), Some(3));
}

#[tokio::test]
async fn an_unclear_answer_to_a_send_is_never_followed_by_a_second_send() {
    for (tool, arguments, target) in [
        ("send_chat_message", to_chat(), vec![chat_with_topic()]),
        (
            "send_channel_message",
            to_channel(),
            vec![named_team(), named_channel()],
        ),
    ] {
        let unclear = |error: &AdkError| {
            assert!(error.message.contains("may or may not be sent"), "{error}");
            assert!(!error.retry.should_retry);
        };
        for status in [500, 503, 504] {
            let mut replies = target.clone();
            replies.push(graph_error(status, "x"));
            let graph = MockGraph::new(replies);
            unclear(&refusal(&graph, tool, arguments.clone()).await);
            assert_eq!(posts(&graph), 1, "{tool} {status}");
        }
        let lost = toolset(Silent::after(target, true));
        let error = run(&lost.toolset, tool, arguments).await;
        unclear(&error.expect_err("no clear answer"));
    }
}

#[tokio::test]
async fn an_unclear_answer_to_the_creation_of_a_chat_sends_no_message() {
    let graph = MockGraph::new(vec![me(), anna(), graph_error(504, "x")]);
    let arguments = json!({"recipients": ["anna@contoso.com"], "message": "hi"});
    let error = refusal(&graph, "send_chat_message", arguments).await;
    assert!(
        error.message.contains("The message was not sent"),
        "{error}"
    );
    assert_eq!(posts(&graph), 1);
}

#[tokio::test]
async fn a_failed_send_names_the_group_it_created() {
    let graph = MockGraph::new(vec![
        me(),
        anna(),
        person(BEN, "Ben", "ben@contoso.com"),
        list(&json!([])),
        (201, json!({"id": "19:new@thread.v2"})),
        graph_error(403, "Forbidden"),
    ]);
    let arguments = json!({"recipients": ["anna@contoso.com", "ben@contoso.com"], "message": "hi"});
    let error = refusal(&graph, "send_chat_message", arguments).await;
    assert!(error.message.contains("19:new@thread.v2"), "{error}");
    assert!(error.message.contains("ChatMessage.Send"), "{error}");
}

#[tokio::test]
async fn a_success_that_cannot_be_read_is_still_a_success() {
    let graph = MockGraph::new(vec![chat_with_topic(), (201, json!("{\"id\": \"7"))]);
    let result = call(&graph, "send_chat_message", to_chat())
        .await
        .expect("sent");
    assert_eq!(result["status"], "sent");
    assert_eq!(result.get("message_id"), None);
}

#[tokio::test(start_paused = true)]
async fn a_throttled_send_waits_as_long_as_graph_asks() {
    let graph = MockGraph::new(vec![
        chat_with_topic(),
        graph_error(429, "TooManyRequests"),
        sent(),
    ]);
    let start = tokio::time::Instant::now();
    call(&graph, "send_chat_message", to_chat())
        .await
        .expect("sent");
    assert!(start.elapsed() >= Duration::from_secs(1));
    assert_eq!(posts(&graph), 2);
}

#[tokio::test]
async fn a_reply_goes_to_its_thread_and_has_no_subject() {
    let graph = MockGraph::new(vec![named_team(), named_channel(), sent()]);
    let mut arguments = to_channel();
    arguments["subject"] = json!("Release");
    arguments["reply_to_message_id"] = json!("1727085300123");
    let result = call(&graph, "send_channel_message", arguments)
        .await
        .expect("sent");
    assert_eq!(result["thread_id"], "1727085300123");
    assert!(graph.calls()[2].ends_with("/messages/1727085300123/replies"));
    assert_eq!(body(&graph, 2).get("subject"), None);
}

#[tokio::test]
async fn refusals_name_the_permission_or_the_place_to_look() {
    let chat = (to_chat(), vec![chat_with_topic()]);
    let post = (to_channel(), vec![named_team(), named_channel()]);
    for (code, tool, (arguments, target), says) in [
        (403, "send_chat_message", &chat, "ChatMessage.Send"),
        (403, "send_channel_message", &post, "ChannelMessage.Send"),
        (404, "send_chat_message", &chat, "list_chats"),
        (404, "send_channel_message", &post, "list_channels"),
        (413, "send_chat_message", &chat, "too long"),
    ] {
        let mut replies = target.clone();
        replies.push(graph_error(code, "x"));
        let graph = MockGraph::new(replies);
        let error = refusal(&graph, tool, arguments.clone()).await;
        assert!(error.message.contains(says), "{code}: {error}");
        assert_eq!(posts(&graph), 1);
    }
}

#[tokio::test]
async fn a_rejected_token_asks_for_the_sign_in() {
    let graph = MockGraph::new(vec![graph_error(401, "InvalidAuthenticationToken")]);
    let error = refusal(&graph, "list_teams", json!({})).await;
    assert_ne!(error.component, ErrorComponent::Tool);
}

#[tokio::test]
async fn an_answer_that_is_cut_off_or_hostile_is_an_error_without_the_token() {
    for reply in [
        (200, json!("{\"value\": [")),
        (200, json!([])),
        graph_error(400, TOKEN),
    ] {
        let error = refusal(&MockGraph::new(vec![reply]), "list_teams", json!({})).await;
        assert_eq!(error.component, ErrorComponent::Tool);
        assert!(!error.message.contains(TOKEN), "{error}");
    }
    // An ID that would leave its place in the path is not used.
    let graph = MockGraph::new(vec![list(
        &json!([{"id": "../../me", "displayName": "Platform"}]),
    )]);
    let arguments = json!({"team": "Platform"});
    refusal(&graph, "list_channels", arguments).await;
    assert_eq!(graph.calls().len(), 1);
}
