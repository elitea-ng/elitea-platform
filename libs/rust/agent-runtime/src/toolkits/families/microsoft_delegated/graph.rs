//! One person's (or one shared mailbox's) part of Microsoft Graph: `/me` or
//! `/users/{mailbox}`. A refused request names the permission it needs, and a
//! mailbox that cannot be opened says what to change.

use std::sync::Arc;

use chrono::{DateTime, NaiveDate, NaiveDateTime, SubsecRound as _, Utc};
use reqwest::{Method, Url};
use serde_json::{Map, Value};
use zeroize::Zeroizing;

use super::send_once::SendOnceTransport;
use super::toolset::{Account, Failure};
use crate::toolkits::families::microsoft_graph_common::{
    Collected, Endpoint, GRAPH_ORIGIN, GraphBody, GraphClient, GraphClientOptions, GraphError,
    GraphErrorKind, GraphRequest, GraphTransport, ReqwestGraphTransport,
};

/// An id stays valid when the item moves to another folder or a draft is sent.
const IMMUTABLE_IDS: &str = "IdType=\"ImmutableId\"";
/// Bodies as plain text, which is much smaller than HTML.
pub(in crate::toolkits) const TEXT_BODIES: &str = "outlook.body-content-type=\"text\"";

const MAX_ID_BYTES: usize = 1_024;

/// Graph's codes for an address that has no Exchange Online mailbox.
const MAILBOX_CODES: [&str; 3] = [
    "MailboxNotEnabledForRESTAPI",
    "ErrorInvalidUser",
    "ErrorNonExistentMailbox",
];

pub(in crate::toolkits) type Predicate<'a> = &'a (dyn Fn(&Value) -> bool + Send + Sync);

/// The account a toolkit acts in.
pub(in crate::toolkits) struct GraphAccount {
    access_token: Zeroizing<String>,
    mailbox: Option<Box<str>>,
    transport: Arc<dyn GraphTransport>,
    /// Whether every request asks for ids that stay valid (mail only).
    immutable_ids: bool,
}

impl GraphAccount {
    pub(in crate::toolkits) fn new(account: Account) -> Result<Self, GraphError> {
        Ok(Self::with_transport(
            account,
            Arc::new(ReqwestGraphTransport::new()?),
        ))
    }

    pub(in crate::toolkits) fn with_transport(
        account: Account,
        transport: Arc<dyn GraphTransport>,
    ) -> Self {
        Self {
            access_token: account.access_token,
            mailbox: account.mailbox,
            transport,
            immutable_ids: true,
        }
    }

    /// Leave out the header that only mail and calendar items know.
    pub(in crate::toolkits) const fn without_immutable_ids(mut self) -> Self {
        self.immutable_ids = false;
        self
    }

    pub(in crate::toolkits) fn mailbox(&self) -> Option<&str> {
        self.mailbox.as_deref()
    }

    fn client(&self, preferences: &[&str]) -> GraphClient {
        self.client_over(Arc::clone(&self.transport), preferences)
    }

    fn client_over(&self, transport: Arc<dyn GraphTransport>, preferences: &[&str]) -> GraphClient {
        let ids = self.immutable_ids.then_some(IMMUTABLE_IDS);
        let prefer: Vec<&str> = ids.into_iter().chain(preferences.iter().copied()).collect();
        let mut default_headers = Vec::new();
        if !prefer.is_empty() {
            default_headers.push(("Prefer".to_owned(), prefer.join(", ")));
        }
        GraphClient::with_transport(
            Endpoint::graph(),
            self.access_token.clone(),
            None,
            transport,
            GraphClientOptions {
                default_headers,
                ..GraphClientOptions::default()
            },
        )
    }

    /// The address of `segments` below the account. Each one is one path
    /// segment, whatever it holds.
    pub(in crate::toolkits) fn url(
        &self,
        segments: &[&str],
        query: &[(&str, &str)],
    ) -> Result<Url, Failure> {
        let account = match self.mailbox() {
            Some(mailbox) => vec!["users", mailbox],
            None => vec!["me"],
        };
        graph_url(&[&account, segments].concat(), query)
    }

    /// A refused request, with what the person can do about it. `needed` is
    /// the permission of the person's own mailbox.
    fn explain(&self, error: GraphError, needed: &str) -> Failure {
        let detail = error.to_string();
        if MAILBOX_CODES.iter().any(|code| detail.contains(code))
            || detail.contains("mailbox is either inactive")
        {
            return Failure::NotFound(format!("{}. {}", without_hint(&error), self.mailbox_hint()));
        }
        let needed = if self.mailbox.is_some() {
            format!("{needed}.Shared")
        } else {
            needed.to_owned()
        };
        Failure::Graph(error.with_permission(Some(&needed)).with_not_found_hint(
            " The item does not exist or is not visible to the signed-in user; do not retry with the same ID, look it up again.",
        ))
    }

    /// The address itself is not repeated: the credential shows it.
    fn mailbox_hint(&self) -> &'static str {
        if self.mailbox.is_none() {
            "The signed-in user has no Exchange Online mailbox (inactive, deleted or on-premises); do not retry, ask the user to check their Microsoft 365 mailbox"
        } else {
            "The Mailbox of the Outlook credential is not a mailbox the signed-in user can open. A distribution list or a Microsoft 365 group has no mailbox of its own: its mail is in the inbox of each member. Do not retry; tell the user to clear Mailbox to use their own mailbox, and find mail sent to the list with recipients or a 'to:' search. A shared mailbox needs Full Access for the user and the .Shared permissions"
        }
    }

    pub(in crate::toolkits) async fn get(
        &self,
        url: Url,
        preferences: &[&str],
        needed: &str,
    ) -> Result<Map<String, Value>, Failure> {
        self.client(preferences)
            .get_object(url)
            .await
            .map_err(|error| self.explain(error, needed))
    }

    /// Up to `max_items` items that match, scanning at most `max_scan`.
    pub(in crate::toolkits) async fn collect(
        &self,
        url: Url,
        preferences: &[&str],
        needed: &str,
        (max_items, max_scan): (usize, usize),
        predicate: Option<Predicate<'_>>,
    ) -> Result<Collected, Failure> {
        self.client(preferences)
            .collect(url, max_items, max_scan, predicate)
            .await
            .map_err(|error| self.explain(error, needed))
    }

    /// A read that Graph takes as a `POST` with a query as its body.
    pub(in crate::toolkits) async fn query(
        &self,
        url: Url,
        preferences: &[&str],
        body: Value,
        needed: &str,
    ) -> Result<Map<String, Value>, Failure> {
        let request = GraphRequest {
            method: Method::POST,
            url,
            headers: Vec::new(),
            body: GraphBody::Json(body),
        };
        self.client(preferences)
            .request(request)
            .await
            .map_err(|error| self.explain(error, needed))?
            .json_object()
            .map_err(Failure::from)
    }

    /// A change, which is sent once (`send_once`). The answer is empty for a
    /// request Graph only accepts, and for one whose answer cannot be read.
    pub(in crate::toolkits) async fn change(
        &self,
        method: Method,
        url: Url,
        preferences: &[&str],
        body: Option<Value>,
        needed: &str,
    ) -> Result<Map<String, Value>, Failure> {
        let request = GraphRequest {
            method,
            url,
            headers: Vec::new(),
            body: body.map_or(GraphBody::Empty, GraphBody::Json),
        };
        let transport = Arc::new(SendOnceTransport::new(Arc::clone(&self.transport)));
        let response = self
            .client_over(transport, preferences)
            .request(request)
            .await
            .map_err(|error| self.explain(error, needed))?;
        if response.body.is_empty() {
            return Ok(Map::new());
        }
        response.json_object().map_err(Failure::from)
    }
}

/// The address of `segments` below the version, for what is not part of an
/// account (`/teams/…`, `/chats/…`). Each one is one path segment, whatever it
/// holds; an id from outside goes through [`path_id`] first.
pub(in crate::toolkits) fn graph_url(
    segments: &[&str],
    query: &[(&str, &str)],
) -> Result<Url, Failure> {
    let invalid = || Failure::Input("the request address is not valid".to_owned());
    let mut url = Url::parse(GRAPH_ORIGIN).map_err(|_| invalid())?;
    url.path_segments_mut()
        .map_err(|()| invalid())?
        .clear()
        .push("v1.0")
        .extend(segments);
    if !query.is_empty() {
        url.query_pairs_mut().extend_pairs(query);
    }
    Ok(url)
}

/// The error without the general hint of its kind.
fn without_hint(error: &GraphError) -> String {
    let text = error.to_string();
    text.strip_suffix(error.hint())
        .unwrap_or(&text)
        .trim_end_matches('.')
        .to_owned()
}

/// Whether the answer to a change was lost, so it may have been made.
pub(in crate::toolkits) fn may_have_happened(failure: &Failure) -> bool {
    failure.graph_kind() == Some(GraphErrorKind::ConnectionLost)
}

/// A change with no clear answer, told in the words of the family: what may
/// have happened, and where the person looks. Every other failure stays.
pub(in crate::toolkits) fn when_unclear(failure: Failure, sentence: &str) -> Failure {
    if may_have_happened(&failure) {
        Failure::Graph(GraphError::new(GraphErrorKind::ConnectionLost, sentence))
    } else {
        failure
    }
}

/// An item id as Graph writes one, which is safe in a path.
pub(in crate::toolkits) fn item_id<'a>(name: &str, value: &'a str) -> Result<&'a str, Failure> {
    let value = value.trim();
    if is_id(value) {
        Ok(value)
    } else {
        Err(Failure::Input(format!(
            "{name} is not a Microsoft Graph id: pass the id exactly as another tool returned it"
        )))
    }
}

/// An id that holds more than [`item_id`] takes: a chat or channel id has
/// `:`, `@` and `.` in it. It can never be more, or less, than one segment.
pub(in crate::toolkits) fn path_id<'a>(name: &str, value: &'a str) -> Result<&'a str, Failure> {
    let value = value.trim();
    let one_segment = !matches!(value, "" | "." | "..")
        && value.len() <= MAX_ID_BYTES
        && !value.chars().any(|c| {
            c.is_control() || c.is_whitespace() || matches!(c, '/' | '\\' | '?' | '#' | '%')
        });
    if one_segment {
        Ok(value)
    } else {
        Err(Failure::Input(format!(
            "{name} is not a Microsoft Graph id: pass the id exactly as another tool returned it"
        )))
    }
}

pub(in crate::toolkits) fn is_id(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_ID_BYTES
        && value
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'_' | b'=' | b'+'))
}

/// An ISO 8601 date or time as an instant with second precision. Without an
/// offset it is UTC, as the tools' argument descriptions say.
pub(in crate::toolkits) fn parse_instant(value: &str) -> Result<DateTime<Utc>, Failure> {
    let text = value.trim();
    DateTime::parse_from_rfc3339(text)
        .map(|time| time.with_timezone(&Utc))
        .ok()
        .or_else(|| parse_local(text).map(|time| time.and_utc()))
        .map(|time| time.trunc_subsecs(0))
        .ok_or_else(|| {
            let shown: String = text.chars().take(40).collect();
            Failure::Input(format!(
                "'{shown}' is not a date or time. Use ISO 8601, e.g. 2026-09-23T10:15:00Z or 2026-09-23"
            ))
        })
}

/// A date or a time without an offset.
pub(in crate::toolkits) fn parse_local(text: &str) -> Option<NaiveDateTime> {
    [
        "%Y-%m-%dT%H:%M:%S%.f",
        "%Y-%m-%dT%H:%M",
        "%Y-%m-%d %H:%M:%S%.f",
        "%Y-%m-%d %H:%M",
    ]
    .iter()
    .find_map(|format| NaiveDateTime::parse_from_str(text, format).ok())
    .or_else(|| {
        NaiveDate::parse_from_str(text, "%Y-%m-%d")
            .ok()
            .and_then(|date| date.and_hms_opt(0, 0, 0))
    })
}

pub(in crate::toolkits) fn instant_text(time: DateTime<Utc>) -> String {
    time.format("%Y-%m-%dT%H:%M:%SZ").to_string()
}

/// A string literal of an `OData` filter.
pub(in crate::toolkits) fn odata_text(value: &str) -> String {
    format!("'{}'", value.replace('\'', "''"))
}

/// `{"address": …, "name": …}` of a Graph recipient; `{}` when it has none.
pub(in crate::toolkits) fn mail_address(recipient: Option<&Value>) -> Value {
    recipient
        .and_then(|recipient| recipient.get("emailAddress"))
        .filter(|address| address.is_object())
        .cloned()
        .unwrap_or_else(|| Value::Object(Map::new()))
}

/// The address text of a Graph recipient, or an empty text.
pub(in crate::toolkits) fn address_text(recipient: Option<&Value>) -> &str {
    recipient
        .and_then(|recipient| recipient.get("emailAddress"))
        .and_then(|address| address.get("address"))
        .and_then(Value::as_str)
        .unwrap_or_default()
}

/// `text` cut to `limit` characters (0 is no limit), and whether it was cut.
pub(in crate::toolkits) fn cut(text: &str, limit: usize) -> (String, bool) {
    match text.char_indices().nth(limit) {
        Some((end, _)) if limit > 0 => (text[..end].to_owned(), true),
        _ => (text.to_owned(), false),
    }
}

/// A field of a Graph item, `null` when it is absent.
pub(in crate::toolkits) fn field(item: &Value, name: &str) -> Value {
    item.get(name).cloned().unwrap_or(Value::Null)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn an_id_from_outside_stays_one_segment_of_its_path() {
        for id in ["19:a_b-c=+@thread.v2", "19:x@unq.gbl.spaces", "é"] {
            let id = path_id("chat", id).expect("an id");
            let url = graph_url(&["chats", id, "messages"], &[]).expect("a url");
            assert_eq!(url.host_str(), Some("graph.microsoft.com"));
            assert_eq!(url.path_segments().map(Iterator::count), Some(4), "{url}");
            assert!(url.path().starts_with("/v1.0/chats/"), "{url}");
            assert!(url.path().ends_with("/messages"), "{url}");
        }
        for id in [
            "",
            " ",
            ".",
            "..",
            "19:a/../../me",
            "19:a\\b",
            "19:a?x=1",
            "19:a#b",
            "19:a%2Fb",
            "%2e%2e",
            "19:a\nb",
            "19:a b",
            &"x".repeat(MAX_ID_BYTES + 1),
        ] {
            assert!(path_id("chat", id).is_err(), "{id:?}");
        }
        // Even an id nobody checked cannot leave its place.
        let url = graph_url(&["chats", "../../me?x#y"], &[]).expect("a url");
        assert_eq!(url.path(), "/v1.0/chats/..%2F..%2Fme%3Fx%23y");
        assert_eq!((url.query(), url.fragment()), (None, None));
    }
}
