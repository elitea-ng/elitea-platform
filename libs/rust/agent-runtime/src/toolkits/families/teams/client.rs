//! The Graph calls of the Teams tools, as the signed-in person.
//!
//! Every list is bounded: pages of 50, at most [`MAX_CHATS`] chats and
//! [`MAX_MESSAGES`] messages looked at, and an answer of at most
//! [`MAX_ANSWER_BYTES`]. What was cut is always said in the answer.

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use reqwest::Method;
use serde_json::{Map, Value, json};
use tokio::sync::OnceCell;
use tokio::time::Instant;
use zeroize::Zeroizing;

use super::error::{TeamsError, TeamsResult};
use super::send_once::{SEARCH_PATH, SendOnceTransport};
use super::text::{
    self, MessageBody, Part, Person, compact, created, cut, format_day, format_time, html_to_text,
    is_guid, message_parts, message_text, person_segment, pick_by_name, thread_id, time_argument,
};
use crate::toolkits::families::microsoft_graph_common::{
    Collected, Endpoint, GRAPH_ORIGIN, GraphBody, GraphClient, GraphClientOptions, GraphError,
    GraphErrorKind, GraphRequest, GraphResponse, GraphTransport, ReqwestGraphTransport,
    build_graph_url,
};

const PAGE: &str = "50";
const MAX_TEAMS: usize = 1_000;
pub(in crate::toolkits) const MAX_CHATS: usize = 500;
const MAX_MESSAGES: usize = 1_000;
const SEARCH_PAGE: usize = 25;
const MAX_SEARCH_PAGES: usize = 20;
const MAX_SUMMARY_CHARS: usize = 1_000;
const MAX_RESPONSE_BYTES: usize = 8 * 1_024 * 1_024;
/// The most a tool returns, as JSON text.
const MAX_ANSWER_BYTES: usize = 200 * 1_024;
/// A search ends here with what it found.
const SEARCH_TIME: Duration = Duration::from_secs(60);
const HOUR: i64 = 60 * 60 * 1_000;

const USER_FIELDS: &str = "id,displayName,mail,userPrincipalName";
const LOOK_UP_TEAM: &str = "Use list_teams to find it, or pass the team ID";
const LOOK_UP_CHANNEL: &str = "Use list_channels to find it, or pass the channel ID";
const LOOK_UP_CHAT: &str =
    "Use list_chats to find it, or pass the chat ID. For a 1:1 chat pass the person's email";
const WRONG_TEAM: &str =
    " The team does not exist, or you are not a member of it. Look it up with list_teams.";
const WRONG_CHANNEL: &str = " The team, the channel or the post to reply to does not exist, or you cannot see it. Look them up with list_teams and list_channels.";
const WRONG_CHAT: &str = " The chat or the message does not exist, or you are not in the chat. Look it up with list_chats.";

/// The permission each kind of call needs, for the answer to a 403.
mod permission {
    pub(super) const PEOPLE: &str = "User.ReadBasic.All";
    pub(super) const TEAMS: &str = "Team.ReadBasic.All";
    pub(super) const CHANNELS: &str = "Channel.ReadBasic.All";
    pub(super) const POST: &str = "ChannelMessage.Send";
    pub(super) const CHATS: &str = "Chat.Read";
    pub(super) const SEND: &str = "ChatMessage.Send";
    pub(super) const NEW_CHAT: &str = "Chat.Create";
    pub(super) const SEARCH: &str = "ChannelMessage.Read.All";
}

pub(super) struct TeamsClient {
    graph: GraphClient,
    me: OnceCell<Person>,
    /// The people looked up so far, by email or ID in lower case.
    people: Mutex<HashMap<String, Person>>,
}

/// `list_chats`.
pub(super) struct ChatFilter<'a> {
    pub(super) kind: Option<&'a str>,
    pub(super) topic: Option<&'a str>,
    pub(super) member: Option<&'a str>,
    pub(super) unread_only: bool,
    pub(super) limit: usize,
    pub(super) view: ChatView<'a>,
}

/// How much of a chat `list_chats` shows.
pub(super) struct ChatView<'a> {
    pub(super) members: &'a str,
    pub(super) max_members: usize,
    pub(super) ids: bool,
    pub(super) links: bool,
    pub(super) last_message_chars: usize,
}

/// `find_chat_messages`.
pub(super) struct MessageFilter<'a> {
    pub(super) chat: &'a str,
    pub(super) senders: Vec<&'a str>,
    pub(super) since: Option<&'a str>,
    pub(super) after_message_id: Option<&'a str>,
    pub(super) text_contains: Option<&'a str>,
    pub(super) only_new: bool,
    pub(super) include_own: bool,
    pub(super) lookback_hours: i64,
    pub(super) limit: usize,
    pub(super) text_chars: usize,
    pub(super) links: bool,
}

/// `search_teams_messages`.
pub(super) struct Search<'a> {
    pub(super) query: Option<&'a str>,
    pub(super) senders: Vec<&'a str>,
    pub(super) since: Option<&'a str>,
    pub(super) limit: usize,
    pub(super) links: bool,
}

/// What both send tools take.
pub(super) struct Message<'a> {
    pub(super) text: &'a str,
    pub(super) html: bool,
    pub(super) mentions: Vec<&'a str>,
    pub(super) importance: Option<&'a str>,
}

/// Where `send_chat_message` sends.
pub(super) enum ChatTarget<'a> {
    Chat(&'a str),
    People(Vec<&'a str>, Option<&'a str>),
}

/// The point after which a message is new.
#[derive(Clone, Default)]
struct Bound {
    at: Option<i64>,
    /// The bound is a message: others of the same moment are after it.
    inclusive: bool,
    anchor: Option<String>,
}

impl Bound {
    const fn from(at: i64) -> Self {
        Self {
            at: Some(at),
            inclusive: true,
            anchor: None,
        }
    }

    fn passes(&self, message: &Value) -> bool {
        let (Some(created), Some(at)) = (created(message), self.at) else {
            return false;
        };
        if self.anchor.is_some() && message["id"].as_str() == self.anchor.as_deref() {
            return false;
        }
        created > at || (self.inclusive && created == at)
    }
}

/// Keeps an answer within [`MAX_ANSWER_BYTES`]: the first item always fits.
struct Room {
    left: usize,
    empty: bool,
}

impl Room {
    const fn new() -> Self {
        Self {
            left: MAX_ANSWER_BYTES,
            empty: true,
        }
    }

    fn takes(&mut self, item: &Value) -> bool {
        let size = item.to_string().len();
        let fits = self.empty || size <= self.left;
        self.empty = false;
        self.left = self.left.saturating_sub(size);
        fits
    }
}

impl TeamsClient {
    pub(super) fn new(token: Zeroizing<String>) -> Result<Self, GraphError> {
        Ok(Self::over(token, Arc::new(ReqwestGraphTransport::new()?)))
    }

    pub(super) fn over(token: Zeroizing<String>, transport: Arc<dyn GraphTransport>) -> Self {
        Self {
            graph: GraphClient::with_transport(
                Endpoint::graph(),
                token,
                None,
                Arc::new(SendOnceTransport::new(transport)),
                GraphClientOptions {
                    max_response_bytes: MAX_RESPONSE_BYTES,
                    default_headers: Vec::new(),
                },
            ),
            me: OnceCell::new(),
            people: Mutex::new(HashMap::new()),
        }
    }

    // -- calls ----------------------------------------------------------------

    async fn get(
        &self,
        path: &str,
        query: &[(&str, &str)],
        needs: &str,
        wrong_address: &str,
    ) -> TeamsResult<Value> {
        self.graph
            .get_object(graph_url(path, query)?)
            .await
            .map(Value::Object)
            .map_err(|error| refused(error, needs, wrong_address))
    }

    /// Up to `limit` items that `keep` accepts, of the first `scan`.
    async fn list(
        &self,
        path: &str,
        query: &[(&str, &str)],
        needs: &str,
        wrong_address: &str,
        (limit, scan): (usize, usize),
        keep: Option<&(dyn Fn(&Value) -> bool + Send + Sync)>,
    ) -> TeamsResult<Collected> {
        self.graph
            .collect(graph_url(path, query)?, limit, scan, keep)
            .await
            .map_err(|error| refused(error, needs, wrong_address))
    }

    async fn post(&self, path: &str, body: Value) -> Result<GraphResponse, GraphError> {
        self.graph
            .request(GraphRequest {
                method: Method::POST,
                url: build_graph_url(path, "v1.0", &[])?,
                headers: Vec::new(),
                body: GraphBody::Json(body),
            })
            .await
    }

    // -- people ---------------------------------------------------------------

    async fn me(&self) -> TeamsResult<&Person> {
        self.me
            .get_or_try_init(|| async {
                let me = self
                    .get("/me", &[("$select", USER_FIELDS)], permission::PEOPLE, "")
                    .await?;
                Ok(self.remember(&me, ""))
            })
            .await
    }

    fn remember(&self, user: &Value, asked_as: &str) -> Person {
        let field = |name: &str| user[name].as_str().unwrap_or_default().to_owned();
        let email = match field("mail") {
            mail if mail.is_empty() => field("userPrincipalName"),
            mail => mail,
        };
        let person = Person {
            id: field("id").to_lowercase(),
            name: field("displayName"),
            email,
        };
        if let Ok(mut people) = self.people.lock() {
            for key in [
                &person.id,
                &person.email.to_lowercase(),
                &asked_as.to_lowercase(),
            ] {
                if !key.is_empty() {
                    people.insert(key.clone(), person.clone());
                }
            }
        }
        person
    }

    fn known(&self, identifier: &str) -> Option<Person> {
        self.people
            .lock()
            .ok()?
            .get(&identifier.to_lowercase())
            .cloned()
    }

    /// The person with the email, sign-in name or user ID.
    async fn person(&self, identifier: &str) -> TeamsResult<Person> {
        let identifier = identifier.trim();
        let by_email = identifier.contains('@');
        if !by_email && !is_guid(identifier) {
            return Err(TeamsError::input(format!(
                "'{}' is not an email or a user ID. Name people by email, for example anna@contoso.com",
                cut(identifier, 200)
            )));
        }
        if let Some(person) = self.known(identifier) {
            return Ok(person);
        }
        let not_found = || {
            TeamsError::not_found(format!(
                "Nobody in the directory has the email or ID '{}'",
                cut(identifier, 200)
            ))
        };
        let path = format!("/users/{}", person_segment(identifier));
        let fields = ("$select", USER_FIELDS);
        let user = match self.get(&path, &[fields], permission::PEOPLE, "").await {
            Ok(user) => user,
            // The email can differ from the sign-in name.
            Err(error) if by_email && matches!(error.status(), Some(400 | 404)) => {
                let filter = format!("mail eq '{}'", identifier.replace('\'', "''"));
                let found = self
                    .get(
                        "/users",
                        &[fields, ("$filter", &filter)],
                        permission::PEOPLE,
                        "",
                    )
                    .await?;
                found["value"].get(0).cloned().ok_or_else(not_found)?
            }
            Err(error) if error.status() == Some(404) => return Err(not_found()),
            Err(error) => return Err(error),
        };
        Ok(self.remember(&user, identifier))
    }

    // -- teams and channels -----------------------------------------------------

    pub(super) async fn list_teams(&self, name: Option<&str>) -> TeamsResult<Value> {
        let found = self
            .list(
                "/me/joinedTeams",
                &[("$select", "id,displayName,description")],
                permission::TEAMS,
                "",
                (MAX_TEAMS, MAX_TEAMS),
                Some(&named(name)),
            )
            .await?;
        let fields = ["id", "displayName", "description"];
        let teams = found.items.iter().map(|team| pick(team, &fields)).collect();
        Ok(listing(
            "teams",
            teams,
            found.has_more,
            "You are in no team with this name, or in no team at all.",
        ))
    }

    async fn team_id(&self, team: &str) -> TeamsResult<String> {
        if is_guid(team) {
            return Ok(team.to_owned());
        }
        let teams = self
            .list(
                "/me/joinedTeams",
                &[("$select", "id,displayName")],
                permission::TEAMS,
                "",
                (MAX_TEAMS, MAX_TEAMS),
                None,
            )
            .await?;
        let id = pick_by_name(&teams.items, "displayName", team, "Team", LOOK_UP_TEAM)?;
        if is_guid(&id) {
            Ok(id)
        } else {
            Err(unreadable())
        }
    }

    pub(super) async fn list_channels(
        &self,
        team: &str,
        name: Option<&str>,
        limit: usize,
        links: bool,
    ) -> TeamsResult<Value> {
        let team_id = self.team_id(team).await?;
        let found = self
            .list(
                &format!("/teams/{team_id}/channels"),
                &[(
                    "$select",
                    "id,displayName,description,membershipType,webUrl",
                )],
                permission::CHANNELS,
                WRONG_TEAM,
                (limit, MAX_TEAMS),
                Some(&named(name)),
            )
            .await?;
        let fields = [
            "id",
            "displayName",
            "description",
            "membershipType",
            "webUrl",
        ];
        let fields = &fields[..if links { 5 } else { 4 }];
        let channels = found
            .items
            .iter()
            .map(|channel| pick(channel, fields))
            .collect();
        let mut result = listing(
            "channels",
            channels,
            found.has_more,
            "The team has no channel with this name that you can see.",
        );
        result["team_id"] = json!(team_id);
        Ok(result)
    }

    async fn channel_id(&self, team_id: &str, channel: &str) -> TeamsResult<String> {
        if thread_id(channel)? {
            if channel.ends_with("@unq.gbl.spaces") {
                return Err(TeamsError::input(
                    "channel is the ID of a chat, not of a channel. Use send_chat_message for a chat, or list_channels to find the channel",
                ));
            }
            return Ok(channel.to_owned());
        }
        let channels = self
            .list(
                &format!("/teams/{team_id}/channels"),
                &[("$select", "id,displayName")],
                permission::CHANNELS,
                WRONG_TEAM,
                (MAX_TEAMS, MAX_TEAMS),
                None,
            )
            .await?;
        let id = pick_by_name(
            &channels.items,
            "displayName",
            channel,
            "Channel",
            LOOK_UP_CHANNEL,
        )?;
        checked_thread(id)
    }

    // -- chats ----------------------------------------------------------------

    async fn chats_where(
        &self,
        limit: usize,
        keep: &(dyn Fn(&Value) -> bool + Send + Sync),
        members: bool,
    ) -> TeamsResult<Vec<Value>> {
        let query = [("$top", PAGE), ("$expand", "members")];
        let query = &query[..if members { 2 } else { 1 }];
        let found = self
            .list(
                "/me/chats",
                query,
                permission::CHATS,
                "",
                (limit, MAX_CHATS),
                Some(keep),
            )
            .await?;
        Ok(found.items)
    }

    /// The chat whose members are exactly `members`.
    async fn chat_of(
        &self,
        kind: &str,
        members: &HashSet<String>,
        topic: Option<&str>,
    ) -> TeamsResult<Option<String>> {
        let topic = topic.map(str::to_lowercase);
        let keep = |chat: &Value| {
            chat["chatType"] == kind
                && member_ids(chat) == *members
                && topic
                    .as_ref()
                    .is_none_or(|topic| lower(chat, "topic").trim() == topic)
        };
        self.chats_where(1, &keep, true)
            .await?
            .first()
            .map(|chat| checked_thread(chat["id"].as_str().unwrap_or_default().to_owned()))
            .transpose()
    }

    /// A chat by ID, by the topic of a group chat, or by a person's email.
    async fn chat_id(&self, chat: &str) -> TeamsResult<String> {
        if thread_id(chat)? {
            if chat.ends_with("@thread.tacv2") {
                return Err(TeamsError::input(
                    "chat is the ID of a channel, not of a chat. Use send_channel_message or search_teams_messages for a channel, or list_chats to find the chat",
                ));
            }
            return Ok(chat.to_owned());
        }
        if is_email(chat) {
            let other = self.person(chat).await?;
            let members = HashSet::from([self.me().await?.id.clone(), other.id]);
            return self.chat_of("oneOnOne", &members, None).await?.ok_or_else(|| {
                TeamsError::not_found(format!(
                    "You have no 1:1 chat with '{chat}'. send_chat_message with this email in recipients starts one"
                ))
            });
        }
        let chats = self
            .chats_where(MAX_CHATS, &|chat| chat["topic"].is_string(), false)
            .await?;
        checked_thread(pick_by_name(&chats, "topic", chat, "Chat", LOOK_UP_CHAT)?)
    }

    pub(super) async fn list_chats(&self, filter: &ChatFilter<'_>) -> TeamsResult<Value> {
        let member_id = match filter.member {
            Some(member) if is_email(member) => Some(self.person(member).await?.id),
            _ => None,
        };
        let me = self.me().await?.id.clone();
        let topic = filter.topic.map(str::to_lowercase);
        let member = filter.member.map(str::to_lowercase);
        let keep = |chat: &Value| {
            filter.kind.is_none_or(|kind| chat["chatType"] == kind)
                && topic
                    .as_ref()
                    .is_none_or(|topic| lower(chat, "topic").contains(topic))
                && (!filter.unread_only || unread(chat) == Some(true))
                && member
                    .as_ref()
                    .is_none_or(|member| has_member(chat, member_id.as_deref(), member))
        };
        let filtered =
            filter.kind.is_some() || topic.is_some() || member.is_some() || filter.unread_only;
        // Graph reads the members chat by chat, so a small page is a fast one.
        let top = if filtered { 50 } else { filter.limit.min(50) }.to_string();
        let query = [
            ("$top", top.as_str()),
            ("$expand", "members,lastMessagePreview"),
            ("$orderby", "lastMessagePreview/createdDateTime desc"),
        ];
        let window = (filter.limit, MAX_CHATS);
        let newest_first = self
            .list(
                "/me/chats",
                &query,
                permission::CHATS,
                "",
                window,
                Some(&keep),
            )
            .await;
        let found = match newest_first {
            // Not every tenant takes the order.
            Err(error) if error.status() == Some(400) => {
                self.list(
                    "/me/chats",
                    &query[..2],
                    permission::CHATS,
                    "",
                    window,
                    Some(&keep),
                )
                .await?
            }
            other => other?,
        };
        let mut room = Room::new();
        let chats: Vec<Value> = found
            .items
            .iter()
            .map(|chat| show_chat(chat, &me, &filter.view))
            .take_while(|chat| room.takes(chat))
            .collect();
        let truncated = found.has_more || chats.len() < found.items.len();
        Ok(listing(
            "chats",
            chats,
            truncated,
            "No chat matches. Leave out a filter to see more.",
        ))
    }

    // -- reading a chat ---------------------------------------------------------

    /// The bound `since` and `after_message_id` set; the later one wins.
    async fn bound(&self, path: &str, filter: &MessageFilter<'_>) -> TeamsResult<Bound> {
        let since = match filter.since {
            Some(since) => Bound {
                at: Some(time_argument(since)?),
                ..Bound::default()
            },
            None => Bound::default(),
        };
        let Some(id) = filter.after_message_id else {
            return Ok(since);
        };
        let id = text::message_id("after_message_id", id)?;
        let anchor = self
            .get(&format!("{path}/{id}"), &[], permission::CHATS, WRONG_CHAT)
            .await?;
        let at = created(&anchor).ok_or_else(|| {
            TeamsError::not_found(format!(
                "The message '{id}' has no time. Pass since in its place"
            ))
        })?;
        if since.at.is_some_and(|since| since >= at) {
            return Ok(since);
        }
        Ok(Bound {
            anchor: Some(id.to_owned()),
            ..Bound::from(at)
        })
    }

    pub(super) async fn find_chat_messages(
        &self,
        filter: &MessageFilter<'_>,
    ) -> TeamsResult<Value> {
        let chat_id = self.chat_id(filter.chat).await?;
        let chat = self
            .get(
                &format!("/chats/{chat_id}"),
                &[],
                permission::CHATS,
                WRONG_CHAT,
            )
            .await?;
        let path = format!("/chats/{chat_id}/messages");
        let bound = self.bound(&path, filter).await?;
        let read_until = match bound.at {
            Some(_) => None,
            None => last_read(&chat),
        };
        let window = window(filter, &bound, read_until);
        let senders = self.senders(&filter.senders).await?;
        let me = self.me().await?.id.clone();
        // A message changes at or after its creation, so this keeps every
        // message created in the window. Graph takes no filter on creation.
        let from = window.at.unwrap_or_default() - 1_000;
        let changed_after = format!("lastModifiedDateTime gt {}", format_time(from));
        let scanned = self
            .list(
                &path,
                &[
                    ("$top", PAGE),
                    ("$orderby", "lastModifiedDateTime desc"),
                    ("$filter", &changed_after),
                ],
                permission::CHATS,
                WRONG_CHAT,
                (MAX_MESSAGES, MAX_MESSAGES),
                None,
            )
            .await?;
        let mut in_window: Vec<&Value> = scanned
            .items
            .iter()
            .filter(|message| is_written_by_a_person(message) && window.passes(message))
            .collect();
        in_window.sort_by_key(|message| created(message));
        let selection = Selection {
            filter,
            bound: &bound,
            read_until,
            senders,
            me,
        };
        let selected: Vec<Value> = in_window
            .iter()
            .filter_map(|message| self.select(message, &selection))
            .collect();
        let new_means = match (bound.at, read_until) {
            (Some(at), _) => format!("created after {}", format_time(at)),
            (None, Some(_)) => "unread".to_owned(),
            (None, None) => format!("created in the last {}h", filter.lookback_hours),
        };
        let newest = in_window.last().copied();
        let mut result = page(selected, newest, &bound, filter.limit, scanned.has_more);
        result["chat_id"] = json!(chat_id);
        result["new_means"] = json!(new_means);
        result["window_start"] = json!(window.at.map(format_time));
        for (name, field) in [("chat_type", "chatType"), ("topic", "topic")] {
            if chat[field].is_string() {
                result[name] = chat[field].clone();
            }
        }
        Ok(result)
    }

    /// Who the messages may be from: user IDs, and names in lower case.
    async fn senders(&self, wanted: &[&str]) -> TeamsResult<HashMap<String, String>> {
        let mut senders = HashMap::new();
        for sender in wanted {
            let key = if sender.contains('@') {
                self.person(sender).await?.id
            } else {
                sender.to_lowercase()
            };
            senders.insert(key, (*sender).to_owned());
        }
        Ok(senders)
    }

    fn select(&self, message: &Value, selection: &Selection<'_>) -> Option<Value> {
        let filter = selection.filter;
        let sender_id = lower(&message["from"]["user"], "id");
        let from_me = sender_id == selection.me;
        let is_new = match (selection.bound.at, selection.read_until) {
            (Some(_), _) => selection.bound.passes(message),
            (None, Some(read)) => !from_me && created(message) > Some(read),
            (None, None) => true,
        };
        if (from_me && !filter.include_own) || (filter.only_new && !is_new) {
            return None;
        }
        let mut matched_by = Vec::new();
        if !selection.senders.is_empty() {
            let name = sender_name(message).trim().to_lowercase();
            let label = selection
                .senders
                .get(&sender_id)
                .or_else(|| selection.senders.get(&name))?;
            matched_by.push(format!("from:{label}"));
        }
        let text = message_text(message);
        if let Some(wanted) = filter.text_contains {
            if !text.to_lowercase().contains(&wanted.to_lowercase()) {
                return None;
            }
            matched_by.push(format!("text:{wanted}"));
        }
        let mut item = self.show_message(message, &text, filter);
        item["is_new"] = json!(is_new);
        item["from_me"] = json!(from_me);
        if !matched_by.is_empty() {
            item["matched_by"] = json!(matched_by);
        }
        Some(item)
    }

    fn show_message(&self, message: &Value, text: &str, filter: &MessageFilter<'_>) -> Value {
        let user = &message["from"]["user"];
        let email = user["id"].as_str().and_then(|id| self.known(id));
        let limit = match filter.text_chars {
            0 => text::MAX_TEXT_CHARS,
            limit => limit,
        };
        let shown = cut(text, limit);
        let links = |value: &Value| {
            if filter.links {
                value.clone()
            } else {
                Value::Null
            }
        };
        let items = |name: &str| message[name].as_array().cloned().unwrap_or_default();
        let attachments = items("attachments")
            .iter()
            .map(|attachment| {
                compact([
                    ("name", attachment["name"].clone()),
                    ("contentType", attachment["contentType"].clone()),
                    ("contentUrl", links(&attachment["contentUrl"])),
                ])
            })
            .collect();
        let mentions = items("mentions")
            .iter()
            .map(|mention| mention["mentionText"].clone())
            .filter(Value::is_string)
            .collect();
        let unless = |field: &str, usual: &Value| match &message[field] {
            value if value == usual => Value::Null,
            value => value.clone(),
        };
        compact([
            ("id", message["id"].clone()),
            ("replyToId", message["replyToId"].clone()),
            ("createdDateTime", message["createdDateTime"].clone()),
            (
                "lastModifiedDateTime",
                unless("lastModifiedDateTime", &message["createdDateTime"]),
            ),
            (
                "from",
                compact([
                    ("id", user["id"].clone()),
                    ("displayName", json!(sender_name(message))),
                    ("email", json!(email.map(|person| person.email))),
                ]),
            ),
            ("subject", message["subject"].clone()),
            ("text", json!(shown)),
            (
                "text_truncated",
                if shown.len() < text.len() {
                    json!(true)
                } else {
                    Value::Null
                },
            ),
            ("importance", unless("importance", &json!("normal"))),
            ("webUrl", links(&message["webUrl"])),
            ("mentions", Value::Array(mentions)),
            ("attachments", Value::Array(attachments)),
        ])
    }

    // -- search -----------------------------------------------------------------

    pub(super) async fn search(&self, search: &Search<'_>) -> TeamsResult<Value> {
        let since = search.since.map(time_argument).transpose()?;
        let query = search_query(search, since)?;
        let deadline = Instant::now() + SEARCH_TIME;
        let mut messages: Vec<Value> = Vec::new();
        let mut room = Room::new();
        let mut from = 0;
        let mut more = true;
        let mut out_of_time = false;
        for _ in 0..MAX_SEARCH_PAGES {
            let call = self.search_page(&query, from, SEARCH_PAGE.min(search.limit));
            let Ok(answer) = tokio::time::timeout_at(deadline, call).await else {
                if from == 0 {
                    return Err(TeamsError::too_slow());
                }
                out_of_time = true;
                break;
            };
            let (hits, has_more) = answer?;
            from += hits.len();
            more = has_more && !hits.is_empty();
            for hit in &hits {
                let sent = created(&hit["resource"]);
                // The search takes a day; the exact time is applied here.
                if since.is_some_and(|since| sent.is_some_and(|sent| sent <= since)) {
                    continue;
                }
                let item = show_hit(hit, search.links);
                if messages.len() == search.limit || !room.takes(&item) {
                    more = true;
                    break;
                }
                messages.push(item);
            }
            if !more || messages.len() == search.limit || room.left == 0 {
                break;
            }
        }
        let mut result = json!({
            "query": query,
            "count": messages.len(),
            "more_available": more,
        });
        if messages.is_empty() {
            result["note"] = json!("No message matches.");
        }
        if out_of_time {
            result["note"] = json!(
                "The search reached its time limit. These are the messages found so far; make the query narrower for the rest."
            );
        }
        result["messages"] = Value::Array(messages);
        Ok(result)
    }

    async fn search_page(
        &self,
        query: &str,
        from: usize,
        size: usize,
    ) -> TeamsResult<(Vec<Value>, bool)> {
        let body = json!({"requests": [{
            "entityTypes": ["chatMessage"],
            "query": {"queryString": query},
            "from": from,
            "size": size,
        }]});
        let answer = self
            .post(SEARCH_PATH, body)
            .await
            .and_then(|response| response.json_object())
            .map_err(|error| refused(error, permission::SEARCH, ""))?;
        let mut hits = Vec::new();
        let mut more = false;
        for container in each(answer.get("value"))
            .iter()
            .flat_map(|response| each(response.get("hitsContainers")))
        {
            hits.extend(each(container.get("hits")).iter().cloned());
            more |= container["moreResultsAvailable"] == true;
        }
        Ok((hits, more))
    }

    // -- sending ----------------------------------------------------------------

    /// The message as Graph takes it. Everybody it mentions is looked up
    /// first, so a wrong mention sends nothing and starts no chat.
    async fn message(&self, message: &Message<'_>, subject: Option<&str>) -> TeamsResult<Value> {
        if message.text.trim().is_empty() {
            return Err(TeamsError::input("message must not be empty"));
        }
        let parts = message_parts(message.text);
        let mut placed = HashMap::new();
        for part in &parts {
            if let Part::Mention(who) = part {
                placed.insert(*who, self.person(who).await?);
            }
        }
        let mut tagged: HashSet<String> = placed.values().map(|person| person.id.clone()).collect();
        let mut leading = Vec::new();
        for who in &message.mentions {
            let person = self.person(who).await?;
            if tagged.insert(person.id.clone()) {
                leading.push(person);
            }
        }
        // A mention exists only in HTML, so plain text around one is escaped.
        let html = message.html || !tagged.is_empty();
        let mut body = MessageBody::new(html);
        for person in &leading {
            body.mention(person);
            body.text(" ");
        }
        for part in parts {
            match part {
                Part::Mention(who) => {
                    if let Some(person) = placed.get(who) {
                        body.mention(person);
                    }
                }
                Part::Text(text) if html && !message.html => body.escaped(text),
                Part::Text(text) => body.text(text),
            }
        }
        body.into_payload(subject, message.importance)
    }

    async fn new_chat(&self, members: &[&str], topic: Option<&str>) -> TeamsResult<String> {
        let group = members.len() > 2;
        let bound: Vec<Value> = members
            .iter()
            .map(|id| {
                json!({
                    "@odata.type": "#microsoft.graph.aadUserConversationMember",
                    "roles": ["owner"],
                    "user@odata.bind": format!("{GRAPH_ORIGIN}/v1.0/users('{id}')"),
                })
            })
            .collect();
        let mut chat = json!({
            "chatType": if group { "group" } else { "oneOnOne" },
            "members": bound,
        });
        if let (true, Some(topic)) = (group, topic) {
            chat["topic"] = json!(topic);
        }
        let unclear = || {
            TeamsError::unclear(
                "Microsoft Teams gave no clear answer when the chat was opened. The message was not sent. Look for the chat with list_chats before you try again",
            )
        };
        let response =
            self.post("/chats", chat)
                .await
                .map_err(|error| match error.kind() {
                    GraphErrorKind::ConnectionLost => unclear(),
                    _ => refused(error, permission::NEW_CHAT, "")
                        .with_note("The message was not sent."),
                })?;
        let id = response
            .json_object()
            .ok()
            .and_then(|chat| chat.get("id")?.as_str().map(str::to_owned));
        checked_thread(id.ok_or_else(unclear)?).map_err(|_| unclear())
    }

    /// The chat with the people, and whether it was created now.
    async fn chat_with(&self, people: &[&str], topic: Option<&str>) -> TeamsResult<(String, bool)> {
        let me = self.me().await?.id.clone();
        let mut members = vec![me.clone()];
        for who in people {
            let id = self.person(who).await?.id;
            if !members.contains(&id) {
                members.push(id);
            }
        }
        let set: HashSet<String> = members.iter().cloned().collect();
        let members: Vec<&str> = members.iter().map(String::as_str).collect();
        match members.len() {
            1 => Err(TeamsError::input(
                "recipients must name at least one person other than you",
            )),
            // Graph returns the 1:1 chat that exists and makes no second one.
            2 => match self.new_chat(&members, None).await {
                Ok(id) => Ok((id, false)),
                Err(error) if error.status() == Some(403) => {
                    match self.chat_of("oneOnOne", &set, None).await {
                        Ok(Some(id)) => Ok((id, false)),
                        _ => Err(error),
                    }
                }
                Err(error) => Err(error),
            },
            _ => match self.chat_of("group", &set, topic).await? {
                Some(id) => Ok((id, false)),
                None => Ok((self.new_chat(&members, topic).await?, true)),
            },
        }
    }

    pub(super) async fn send_chat_message(
        &self,
        target: &ChatTarget<'_>,
        message: &Message<'_>,
    ) -> TeamsResult<Value> {
        let payload = self.message(message, None).await?;
        let (chat_id, chat_created) = match target {
            ChatTarget::Chat(chat) if is_email(chat) => self.chat_with(&[*chat], None).await?,
            ChatTarget::Chat(chat) => (self.chat_id(chat).await?, false),
            ChatTarget::People(people, topic) => self.chat_with(people, *topic).await?,
        };
        let sent = self
            .send(
                &format!("/chats/{chat_id}/messages"),
                payload,
                permission::SEND,
                WRONG_CHAT,
                "Read the chat with find_chat_messages and include_own=true before you send it again",
            )
            .await
            .map_err(|error| {
                if chat_created {
                    error.with_note(&format!(
                        "The group chat was created: use chat='{chat_id}' from now on."
                    ))
                } else {
                    error
                }
            })?;
        Ok(compact([
            ("status", json!("sent")),
            ("message_id", field(&sent, "id")),
            ("chat_id", json!(chat_id)),
            ("chat_created", json!(chat_created)),
            ("createdDateTime", field(&sent, "createdDateTime")),
            ("web_url", field(&sent, "webUrl")),
        ]))
    }

    pub(super) async fn send_channel_message(
        &self,
        (team, channel): (&str, &str),
        subject: Option<&str>,
        reply_to: Option<&str>,
        message: &Message<'_>,
    ) -> TeamsResult<Value> {
        let reply_to = reply_to
            .map(|id| text::message_id("reply_to_message_id", id))
            .transpose()?;
        // A reply has no subject of its own.
        let subject = subject.filter(|_| reply_to.is_none());
        let payload = self.message(message, subject).await?;
        let team_id = self.team_id(team).await?;
        let channel_id = self.channel_id(&team_id, channel).await?;
        let mut path = format!("/teams/{team_id}/channels/{channel_id}/messages");
        if let Some(id) = reply_to {
            path = format!("{path}/{id}/replies");
        }
        let sent = self
            .send(
                &path,
                payload,
                permission::POST,
                WRONG_CHANNEL,
                "Look in the channel, or use search_teams_messages, before you send it again",
            )
            .await?;
        let message_id = field(&sent, "id");
        let thread = reply_to.map_or_else(|| message_id.clone(), |id| json!(id));
        Ok(compact([
            ("status", json!("sent")),
            ("message_id", message_id),
            ("thread_id", thread),
            ("team_id", json!(team_id)),
            ("channel_id", json!(channel_id)),
            ("createdDateTime", field(&sent, "createdDateTime")),
            ("web_url", field(&sent, "webUrl")),
        ]))
    }

    /// One send. A success with an answer that cannot be read is a success.
    async fn send(
        &self,
        path: &str,
        payload: Value,
        needs: &str,
        wrong_address: &str,
        check: &str,
    ) -> TeamsResult<Map<String, Value>> {
        match self.post(path, payload).await {
            Ok(response) => Ok(response.json_object().unwrap_or_default()),
            Err(error) if error.kind() == GraphErrorKind::ConnectionLost => {
                Err(TeamsError::unclear(format!(
                    "Microsoft Teams gave no clear answer, so the message may or may not be sent. It was not sent a second time. {check}"
                )))
            }
            Err(error) if error.status() == Some(413) => Err(TeamsError::input(
                "Microsoft Teams refused the message because it is too long. Nothing was sent. Make it shorter, or send it in parts",
            )),
            Err(error) => {
                Err(refused(error, needs, wrong_address).with_note("The message was not sent."))
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/// What decides whether a message of the window is returned.
struct Selection<'a> {
    filter: &'a MessageFilter<'a>,
    bound: &'a Bound,
    read_until: Option<i64>,
    senders: HashMap<String, String>,
    me: String,
}

fn graph_url(path: &str, query: &[(&str, &str)]) -> TeamsResult<reqwest::Url> {
    let query: Vec<(String, String)> = query
        .iter()
        .map(|(name, value)| ((*name).to_owned(), (*value).to_owned()))
        .collect();
    Ok(build_graph_url(path, "v1.0", &query)?)
}

/// A refusal with the permission the call needs, or with where to look the
/// address up.
fn refused(error: GraphError, needs: &str, wrong_address: &str) -> TeamsError {
    let malformed = error.status() == Some(400) && !wrong_address.is_empty();
    let mut error = error.with_permission(Some(needs));
    if !wrong_address.is_empty() {
        error = error.with_not_found_hint(wrong_address);
    }
    let error = TeamsError::from(error);
    if malformed {
        error.with_note(wrong_address.trim())
    } else {
        error
    }
}

fn unreadable() -> TeamsError {
    GraphError::new(
        GraphErrorKind::InvalidResponse,
        "Microsoft Graph returned an ID this toolkit cannot use",
    )
    .into()
}

/// An ID from an answer of Graph, before it becomes part of a path.
fn checked_thread(id: String) -> TeamsResult<String> {
    match thread_id(&id) {
        Ok(true) => Ok(id),
        _ => Err(unreadable()),
    }
}

fn is_email(text: &str) -> bool {
    text.contains('@') && !text.contains(char::is_whitespace)
}

fn each(list: Option<&Value>) -> &[Value] {
    list.and_then(Value::as_array)
        .map(Vec::as_slice)
        .unwrap_or_default()
}

fn field(object: &Map<String, Value>, name: &str) -> Value {
    object.get(name).cloned().unwrap_or_default()
}

fn lower(object: &Value, name: &str) -> String {
    object[name].as_str().unwrap_or_default().to_lowercase()
}

/// The named members that are not empty.
fn pick(item: &Value, fields: &[&str]) -> Value {
    fields
        .iter()
        .filter(|name| item[**name].as_str().is_some_and(|text| !text.is_empty()))
        .map(|name| ((*name).to_owned(), item[*name].clone()))
        .collect::<Map<_, _>>()
        .into()
}

fn named(part: Option<&str>) -> impl Fn(&Value) -> bool + Send + Sync + use<> {
    let part = part.map(str::to_lowercase);
    move |item| {
        part.as_ref()
            .is_none_or(|part| lower(item, "displayName").contains(part))
    }
}

/// A list, with a sentence when it is empty and a flag when it is cut.
fn listing(name: &str, items: Vec<Value>, truncated: bool, when_empty: &str) -> Value {
    let mut result = json!({"count": items.len(), "truncated": truncated});
    if items.is_empty() {
        result["note"] = json!(when_empty);
    }
    result[name] = Value::Array(items);
    result
}

fn member_ids(chat: &Value) -> HashSet<String> {
    each(chat.get("members"))
        .iter()
        .map(|member| lower(member, "userId"))
        .filter(|id| !id.is_empty())
        .collect()
}

fn has_member(chat: &Value, id: Option<&str>, name: &str) -> bool {
    each(chat.get("members")).iter().any(|member| {
        id.is_some_and(|id| lower(member, "userId") == id)
            || lower(member, "email") == name
            || lower(member, "displayName") == name
    })
}

fn last_read(chat: &Value) -> Option<i64> {
    text::parse_time(chat["viewpoint"]["lastMessageReadDateTime"].as_str()?)
}

/// Whether the last message came after the person last read the chat.
fn unread(chat: &Value) -> Option<bool> {
    Some(created(&chat["lastMessagePreview"])? > last_read(chat)?)
}

fn sender_name(message: &Value) -> &str {
    let from = &message["from"];
    from["user"]["displayName"]
        .as_str()
        .or_else(|| from["application"]["displayName"].as_str())
        .unwrap_or_default()
}

/// Not a system event (a member was added, a call started), not deleted.
fn is_written_by_a_person(message: &Value) -> bool {
    message["messageType"].as_str().unwrap_or("message") == "message"
        && message["deletedDateTime"].is_null()
}

fn show_chat(chat: &Value, me: &str, view: &ChatView<'_>) -> Value {
    let all = each(chat.get("members"));
    let others: Vec<&Value> = all
        .iter()
        .filter(|member| lower(member, "userId") != me)
        .collect();
    let most = match view.members {
        "none" => 0,
        "all" => others.len(),
        _ => view.max_members,
    };
    let fields = ["displayName", "email", "userId"];
    let fields = &fields[..if view.ids { 3 } else { 2 }];
    let members: Vec<Value> = others
        .iter()
        .take(most)
        .map(|member| pick(member, fields))
        .collect();
    let cut_members = view.members != "none" && members.len() < others.len();
    let preview = &chat["lastMessagePreview"];
    let text = message_text(preview);
    let last_message = compact([
        (
            "id",
            if view.ids {
                preview["id"].clone()
            } else {
                Value::Null
            },
        ),
        ("createdDateTime", preview["createdDateTime"].clone()),
        ("from", json!(sender_name(preview))),
        ("text", json!(cut(&text, view.last_message_chars))),
    ]);
    compact([
        ("id", chat["id"].clone()),
        ("chatType", chat["chatType"].clone()),
        ("topic", chat["topic"].clone()),
        (
            "webUrl",
            if view.links {
                chat["webUrl"].clone()
            } else {
                Value::Null
            },
        ),
        ("member_count", json!(all.len())),
        ("members", Value::Array(members)),
        (
            "members_truncated",
            if cut_members {
                json!(true)
            } else {
                Value::Null
            },
        ),
        ("lastMessage", last_message),
        ("has_unread", json!(unread(chat))),
    ])
}

/// The time from which messages are looked at.
fn window(filter: &MessageFilter<'_>, bound: &Bound, read_until: Option<i64>) -> Bound {
    if let (true, Some(read)) = (filter.only_new, read_until) {
        return Bound {
            at: Some(read),
            ..Bound::default()
        };
    }
    let lookback = chrono::Utc::now().timestamp_millis() - filter.lookback_hours * HOUR;
    match bound.at {
        Some(at) if filter.only_new || at <= lookback => bound.clone(),
        _ => Bound::from(lookback),
    }
}

/// The oldest messages that fit, and where the next call goes on.
fn page(
    selected: Vec<Value>,
    newest: Option<&Value>,
    bound: &Bound,
    limit: usize,
    scan_was_cut: bool,
) -> Value {
    let found = selected.len();
    let mut room = Room::new();
    let messages: Vec<Value> = selected
        .into_iter()
        .take(limit)
        .take_while(|message| room.takes(message))
        .collect();
    let was_cut = messages.len() < found;
    let last = if was_cut { messages.last() } else { newest };
    let watermark = match last.and_then(created) {
        Some(at) if was_cut => Some(at),
        at => at.max(bound.at),
    };
    let new = messages
        .iter()
        .filter(|message| message["is_new"] == true)
        .count();
    let mut result = json!({
        "count": messages.len(),
        "new_count": new,
        "truncated": was_cut || scan_was_cut,
    });
    if let Some(at) = watermark {
        result["watermark"] = json!(format_time(at));
    }
    if let Some(last) = last {
        result["latest_message_id"] = last["id"].clone();
    }
    if messages.is_empty() {
        result["note"] = json!(
            "No message matches. With only_new=false you also see messages that are read already."
        );
    }
    result["messages"] = Value::Array(messages);
    result
}

/// The words, the people and the day as one KQL query.
fn search_query(search: &Search<'_>, since: Option<i64>) -> TeamsResult<String> {
    let mut parts = Vec::new();
    let senders: Vec<String> = search
        .senders
        .iter()
        .map(|sender| format!("from:\"{}\"", sender.replace('"', "")))
        .collect();
    if !senders.is_empty() {
        parts.push(format!("({})", senders.join(" OR ")));
    }
    if let Some(since) = since {
        parts.push(format!("sent>={}", format_day(since)));
    }
    match search.query {
        // Alone, the query stays as it was written.
        Some(query) if parts.is_empty() => parts.push(query.to_owned()),
        Some(query) => parts.insert(0, format!("({query})")),
        None => {}
    }
    if parts.is_empty() {
        return Err(TeamsError::input("Give query, senders or since"));
    }
    Ok(parts.join(" AND "))
}

fn show_hit(hit: &Value, links: bool) -> Value {
    let message = &hit["resource"];
    let sender = &message["from"]["emailAddress"];
    let summary = html_to_text(hit["summary"].as_str().unwrap_or_default());
    compact([
        ("id", message["id"].clone()),
        ("chatId", message["chatId"].clone()),
        ("teamId", message["channelIdentity"]["teamId"].clone()),
        ("channelId", message["channelIdentity"]["channelId"].clone()),
        ("createdDateTime", message["createdDateTime"].clone()),
        (
            "from",
            compact([
                ("displayName", sender["name"].clone()),
                ("email", sender["address"].clone()),
            ]),
        ),
        ("subject", message["subject"].clone()),
        ("summary", json!(cut(&summary, MAX_SUMMARY_CHARS))),
        (
            "webLink",
            if links {
                message["webLink"].clone()
            } else {
                Value::Null
            },
        ),
    ])
}
