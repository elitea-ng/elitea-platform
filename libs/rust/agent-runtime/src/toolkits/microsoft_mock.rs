//! A Microsoft Graph that answers from a list, for the suites of the toolkits
//! that act as the signed-in person (`families::microsoft_delegated`).

use std::collections::VecDeque;
use std::sync::{Arc, Mutex};

use adk_core::{AdkError, ReadonlyContext, Tool, Toolset};
use adk_tool::SimpleToolContext;
use async_trait::async_trait;
use reqwest::header::{AUTHORIZATION, HeaderMap, HeaderValue, RETRY_AFTER};
use reqwest::{Request, StatusCode};
use serde_json::{Map, Value, json};

use super::families::microsoft_graph_common::{
    GraphError, GraphErrorKind, GraphTransport, RawResponse,
};
use super::policy::ToolAdmissionPolicy;

pub(super) const AUTHORITY: &str = "https://login.microsoftonline.com/tenant";
pub(super) const CREDENTIAL: &str = "00000000-0000-4000-8000-000000000124";
pub(super) const TOKEN: &str = "delegated-access-token";

/// The status of a reply that never comes: the connection was lost.
pub(super) const LOST: u16 = 0;

/// One request as Graph saw it.
#[derive(Clone, Debug)]
pub(super) struct Seen {
    pub(super) method: String,
    /// The path below the account, for example `/messages/M1`.
    pub(super) path: String,
    pub(super) query: Map<String, Value>,
    pub(super) prefer: String,
    pub(super) authorization: String,
    pub(super) body: Value,
}

pub(super) struct MockGraph {
    replies: Mutex<VecDeque<(u16, Value)>>,
    seen: Mutex<Vec<Seen>>,
}

impl MockGraph {
    pub(super) fn new(replies: Vec<(u16, Value)>) -> Arc<Self> {
        Arc::new(Self {
            replies: Mutex::new(replies.into()),
            seen: Mutex::new(Vec::new()),
        })
    }

    pub(super) fn seen(&self) -> Vec<Seen> {
        self.seen.lock().expect("seen").clone()
    }

    /// `METHOD path` of every request, in order.
    pub(super) fn calls(&self) -> Vec<String> {
        self.seen()
            .iter()
            .map(|seen| format!("{} {}", seen.method, seen.path))
            .collect()
    }
}

#[async_trait]
impl GraphTransport for MockGraph {
    async fn execute(&self, request: Request, _max: usize) -> Result<RawResponse, GraphError> {
        let header = |name: &str| {
            request
                .headers()
                .get(name)
                .and_then(|value| value.to_str().ok())
                .unwrap_or_default()
                .to_owned()
        };
        assert_eq!(request.url().host_str(), Some("graph.microsoft.com"));
        self.seen.lock().expect("seen").push(Seen {
            method: request.method().to_string(),
            path: request.url().path().replacen("/v1.0/me", "", 1),
            query: request
                .url()
                .query_pairs()
                .map(|(name, value)| (name.into_owned(), json!(value)))
                .collect(),
            prefer: header("prefer"),
            authorization: header(AUTHORIZATION.as_str()),
            body: request
                .body()
                .and_then(|body| body.as_bytes())
                .map_or(Value::Null, |bytes| {
                    serde_json::from_slice(bytes).expect("a JSON body")
                }),
        });
        let (status, body) = self
            .replies
            .lock()
            .expect("replies")
            .pop_front()
            .expect("the mock Graph ran out of replies");
        if status == LOST {
            return Err(GraphError::new(GraphErrorKind::ConnectionLost, "lost"));
        }
        let mut headers = HeaderMap::new();
        if status == 429 {
            headers.insert(RETRY_AFTER, HeaderValue::from_static("1"));
        }
        Ok(RawResponse {
            status: StatusCode::from_u16(status).expect("a status"),
            headers,
            body: match &body {
                Value::Null => Vec::new(),
                // A text is sent as it is: a body that is not JSON.
                Value::String(raw) => raw.clone().into_bytes(),
                body => serde_json::to_vec(body).expect("a body"),
            },
            oversize: false,
        })
    }
}

pub(super) fn page(items: &[Value]) -> (u16, Value) {
    (200, json!({"value": items}))
}

pub(super) fn graph_error(status: u16, code: &str) -> (u16, Value) {
    (
        status,
        json!({"error": {"code": code, "message": "Graph says no"}}),
    )
}

/// Settings whose credential field is `field`.
pub(super) fn settings(
    field: &str,
    selected: &[&str],
    mailbox: Option<&str>,
) -> Map<String, Value> {
    json!({
        field: {
            "client_id": "client-id",
            "oauth_discovery_endpoint": AUTHORITY,
            "configuration_uuid": CREDENTIAL,
            "scopes": ["Mail.Read"],
            "mailbox": mailbox,
        },
        "selected_tools": selected,
    })
    .as_object()
    .cloned()
    .expect("settings")
}

/// The tokens a claim carries for [`settings`].
pub(super) fn tokens() -> Map<String, Value> {
    json!({format!("{CREDENTIAL}:{AUTHORITY}"): {"access_token": TOKEN}})
        .as_object()
        .cloned()
        .expect("tokens")
}

pub(super) fn policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new()).expect("a policy"))
}

pub(super) fn context() -> Arc<SimpleToolContext> {
    Arc::new(SimpleToolContext::new("agent"))
}

pub(super) async fn tools(toolset: &dyn Toolset) -> Vec<Arc<dyn Tool>> {
    let readonly: Arc<dyn ReadonlyContext> = context();
    toolset.tools(readonly).await.expect("tools")
}

pub(super) async fn run(
    toolset: &dyn Toolset,
    tool: &str,
    arguments: Value,
) -> Result<Value, AdkError> {
    tools(toolset)
        .await
        .into_iter()
        .find(|candidate| candidate.name() == tool)
        .unwrap_or_else(|| panic!("{tool} is not offered"))
        .execute(context(), arguments)
        .await
}
