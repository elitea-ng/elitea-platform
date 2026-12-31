//! The seven Teams tools: arguments in, one call of the client, a failure in
//! words the model can use.

use std::sync::Arc;
use std::time::Duration;

use adk_core::{Tool, ToolContext};
use adk_tool::BasicToolset;
use async_trait::async_trait;
use serde_json::{Map, Value};

use super::catalogue::tool_args_schema;
use super::client::{
    ChatFilter, ChatTarget, ChatView, Message, MessageFilter, Search, TeamsClient,
};
use super::config::{TeamsBuildError, TeamsToolkitConfig};
use super::error::{TeamsError, TeamsResult};
use super::text::cut;
use crate::toolkits::delegated_auth::{
    DelegatedAuthorizationCatalog, DelegatedAuthorizationRequirement, delegated_authorization_error,
};
use crate::toolkits::families::integer_like::integer_like;
use crate::toolkits::invocation::admit_materialized_toolset;
use crate::toolkits::mcp_error::{McpErrorRedaction, family_visible_from};
use crate::toolkits::policy::{ToolAdmissionDecision, ToolAdmissionPolicy};

/// A read ends here. (A search has its own, shorter limit.)
const READ_TIME: Duration = Duration::from_secs(120);
/// The most people one call names: recipients, mentions or senders.
const MAX_PEOPLE: usize = 50;
const MAX_ARGUMENT_CHARS: usize = 1_000;

pub(crate) struct MaterializedTeamsToolset {
    pub(crate) toolset: BasicToolset,
    pub(crate) delegated_authorization: DelegatedAuthorizationCatalog,
}

/// Build the selected tools. Without a token each one asks for the sign-in.
/// The Access setting has narrowed the selection before this
/// (`toolkits::toolkit_access`).
pub(crate) fn build_teams_toolset(
    toolkit_name: &str,
    config: TeamsToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<MaterializedTeamsToolset, TeamsBuildError> {
    let kinds = selection(&config.selected_tools)?;
    let mut delegated_authorization = DelegatedAuthorizationCatalog::default();
    let requirement = config.requirement;
    let toolset = if let Some(token) = config.access_token {
        let redaction = McpErrorRedaction::new([token.as_str()], "");
        let client = TeamsClient::new(token).map_err(|_| TeamsBuildError::InvalidConfiguration)?;
        admit(toolkit_name, &kinds, requirement, client, redaction, policy)?
    } else {
        for kind in &kinds {
            if policy.tool_decision("teams", kind.name()) == ToolAdmissionDecision::Allowed {
                delegated_authorization
                    .insert(kind.name(), requirement.clone())
                    .map_err(|()| TeamsBuildError::InvalidDefinition)?;
            }
        }
        let tools = kinds
            .iter()
            .map(|kind| {
                Arc::new(SignInTool {
                    kind: *kind,
                    description: kind.described(toolkit_name),
                    requirement: requirement.clone(),
                }) as Arc<dyn Tool>
            })
            .collect();
        admit_materialized_toolset(toolkit_name, "teams", policy, tools)
            .map_err(|_| TeamsBuildError::InvalidDefinition)?
    };
    Ok(MaterializedTeamsToolset {
        toolset,
        delegated_authorization,
    })
}

fn admit(
    toolkit_name: &str,
    kinds: &[TeamsToolKind],
    requirement: DelegatedAuthorizationRequirement,
    client: TeamsClient,
    redaction: McpErrorRedaction,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<BasicToolset, TeamsBuildError> {
    let shared = Arc::new(Shared {
        client,
        requirement,
        redaction,
    });
    let tools = kinds
        .iter()
        .map(|kind| {
            Arc::new(TeamsTool {
                kind: *kind,
                description: kind.described(toolkit_name),
                shared: Arc::clone(&shared),
            }) as Arc<dyn Tool>
        })
        .collect();
    admit_materialized_toolset(toolkit_name, "teams", policy, tools)
        .map_err(|_| TeamsBuildError::InvalidDefinition)
}

/// The toolset of a signed-in toolkit over a fake Graph.
#[cfg(test)]
pub(in crate::toolkits) fn test_toolset_over(
    config: TeamsToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    transport: Arc<dyn crate::toolkits::families::microsoft_graph_common::GraphTransport>,
) -> Result<BasicToolset, TeamsBuildError> {
    let kinds = selection(&config.selected_tools)?;
    let token = config
        .access_token
        .ok_or(TeamsBuildError::InvalidConfiguration)?;
    let redaction = McpErrorRedaction::new([token.as_str()], "");
    let client = TeamsClient::over(token, transport);
    admit(
        "team chat",
        &kinds,
        config.requirement,
        client,
        redaction,
        policy,
    )
}

/// The selected tools in the family's order; an unknown name is left out (the
/// run's notice names it).
fn selection(selected: &[Box<str>]) -> Result<Vec<TeamsToolKind>, TeamsBuildError> {
    let kinds: Vec<TeamsToolKind> = TeamsToolKind::ALL
        .into_iter()
        .filter(|kind| selected.iter().any(|name| &**name == kind.name()))
        .collect();
    if kinds.is_empty() {
        Err(TeamsBuildError::UnsupportedSelection)
    } else {
        Ok(kinds)
    }
}

/// Every tool this family serves; none needs the run's file store.
pub(crate) fn tool_catalog() -> Vec<(&'static str, bool)> {
    TeamsToolKind::ALL
        .into_iter()
        .map(|kind| (kind.name(), false))
        .collect()
}

#[cfg(test)]
pub(in crate::toolkits) fn served_tool_names() -> Vec<String> {
    TeamsToolKind::ALL
        .into_iter()
        .map(|kind| kind.name().to_owned())
        .collect()
}

#[derive(Clone, Copy)]
enum TeamsToolKind {
    ListTeams,
    ListChannels,
    ListChats,
    FindChatMessages,
    SearchMessages,
    SendChatMessage,
    SendChannelMessage,
}

impl TeamsToolKind {
    const ALL: [Self; 7] = [
        Self::ListTeams,
        Self::ListChannels,
        Self::ListChats,
        Self::FindChatMessages,
        Self::SearchMessages,
        Self::SendChatMessage,
        Self::SendChannelMessage,
    ];

    const fn name(self) -> &'static str {
        match self {
            Self::ListTeams => "list_teams",
            Self::ListChannels => "list_channels",
            Self::ListChats => "list_chats",
            Self::FindChatMessages => "find_chat_messages",
            Self::SearchMessages => "search_teams_messages",
            Self::SendChatMessage => "send_chat_message",
            Self::SendChannelMessage => "send_channel_message",
        }
    }

    const fn sends(self) -> bool {
        matches!(self, Self::SendChatMessage | Self::SendChannelMessage)
    }

    const fn description(self) -> &'static str {
        match self {
            Self::ListTeams => {
                "List the Microsoft Teams teams the signed-in person is a member of (id, displayName, description)."
            }
            Self::ListChannels => {
                "List the channels of a team (id, displayName, membershipType). Returns 50 by default; use name_contains and limit to narrow."
            }
            Self::ListChats => {
                "List the signed-in person's Teams chats (1:1, group and meeting chats), most recently active first, with member_count, a short members list, the last message and has_unread. Filter by type, topic or member. By default it shows the first 5 other members without IDs; members ('none', 'summary', 'all'), max_members and include_ids change that."
            }
            Self::FindChatMessages => {
                "Read the messages of one Teams chat (by chat ID, group chat topic, or a person's email for the 1:1 chat), optionally only from given people or with given text. Returns them oldest first with is_new and matched_by, and watermark / latest_message_id to pass as since / after_message_id next time. Without since and after_message_id, new means unread. Text is cut to text_max_chars (text_truncated is set). It does not read channels."
            }
            Self::SearchMessages => {
                "Search Teams messages across all chats and channels of the signed-in person (KQL), optionally only from given people and after a date. Each hit has chatId (read the chat with find_chat_messages) or teamId and channelId. It needs a permission that an administrator grants."
            }
            Self::SendChatMessage => {
                "Send a Teams chat message as the signed-in person, to an existing chat (chat) or to people by email (recipients): one person is the 1:1 chat, several are the group chat with exactly those members, created if needed. Returns message_id and chat_id. To @mention somebody, which notifies them, write @[email] in the message: 'Thanks @[anna@contoso.com], can you review this?'. A plain '@name' notifies nobody. People in mentions who are not in the text are tagged at the start. importance 'high' marks the message Important; 'urgent' notifies again every 2 minutes for 20 minutes. Leave it out for an ordinary message. It is sent once: after an unclear answer, read the chat before you send again."
            }
            Self::SendChannelMessage => {
                "Post a message to a Teams channel as the signed-in person, or reply to a post with reply_to_message_id. Returns message_id and thread_id. To @mention somebody, which notifies them, write @[email] in the message: 'Release is out, @[anna@contoso.com] please verify'. A plain '@name' notifies nobody. People in mentions who are not in the text are tagged at the start. importance 'high' marks the post Important. Leave it out for an ordinary post. It is sent once: after an unclear answer, look in the channel before you send again."
            }
        }
    }

    fn described(self, toolkit_name: &str) -> Box<str> {
        format!("{}\nToolkit: {toolkit_name}", self.description()).into_boxed_str()
    }
}

struct Shared {
    client: TeamsClient,
    requirement: DelegatedAuthorizationRequirement,
    redaction: McpErrorRedaction,
}

struct TeamsTool {
    kind: TeamsToolKind,
    description: Box<str>,
    shared: Arc<Shared>,
}

#[async_trait]
impl Tool for TeamsTool {
    fn name(&self) -> &str {
        self.kind.name()
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn is_read_only(&self) -> bool {
        !self.kind.sends()
    }

    fn is_concurrency_safe(&self) -> bool {
        !self.kind.sends()
    }

    fn parameters_schema(&self) -> Option<Value> {
        tool_args_schema(self.kind.name())
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_core::Result<Value> {
        let sends = self.kind.sends();
        self.run(&arguments).await.map_err(|error| {
            family_visible_from(
                error.into_adk(&self.shared.requirement, sends),
                &self.shared.redaction,
            )
        })
    }
}

impl TeamsTool {
    async fn run(&self, arguments: &Value) -> TeamsResult<Value> {
        let arguments = Arguments::new(self.kind.name(), arguments)?;
        if self.kind.sends() {
            // A send has no limit of its own here: to stop waiting for the
            // answer would not stop the message.
            return self.send(&arguments).await;
        }
        tokio::time::timeout(READ_TIME, self.read(&arguments))
            .await
            .unwrap_or_else(|_| Err(TeamsError::too_slow()))
    }

    async fn read(&self, arguments: &Arguments<'_>) -> TeamsResult<Value> {
        let client = &self.shared.client;
        match self.kind {
            TeamsToolKind::ListTeams => client.list_teams(arguments.text("name_contains")?).await,
            TeamsToolKind::ListChannels => {
                client
                    .list_channels(
                        arguments.required("team")?,
                        arguments.text("name_contains")?,
                        arguments.count("limit", 50, 1, 500)?,
                        arguments.flag("include_links", false)?,
                    )
                    .await
            }
            TeamsToolKind::ListChats => {
                let filter = ChatFilter {
                    kind: arguments.choice("chat_type", &["oneOnOne", "group", "meeting"])?,
                    topic: arguments.text("topic_contains")?,
                    member: arguments.text("member")?,
                    unread_only: arguments.flag("unread_only", false)?,
                    limit: arguments.count("limit", 50, 1, 500)?,
                    view: ChatView {
                        members: arguments
                            .choice("members", &["none", "summary", "all"])?
                            .unwrap_or("summary"),
                        max_members: arguments.count("max_members", 5, 0, 100)?,
                        ids: arguments.flag("include_ids", false)?,
                        links: arguments.flag("include_links", false)?,
                        last_message_chars: arguments.count("last_message_chars", 300, 0, 4_000)?,
                    },
                };
                client.list_chats(&filter).await
            }
            TeamsToolKind::FindChatMessages => {
                let hours = arguments.count("lookback_hours", 24, 1, 24 * 90)?;
                let filter = MessageFilter {
                    chat: arguments.required("chat")?,
                    senders: arguments.people("senders")?,
                    since: arguments.text("since")?,
                    after_message_id: arguments.text("after_message_id")?,
                    text_contains: arguments.text("text_contains")?,
                    only_new: arguments.flag("only_new", true)?,
                    include_own: arguments.flag("include_own", false)?,
                    lookback_hours: i64::try_from(hours).unwrap_or(24),
                    limit: arguments.count("limit", 50, 1, 500)?,
                    text_chars: arguments.count("text_max_chars", 1_000, 0, 4_000)?,
                    links: arguments.flag("include_links", false)?,
                };
                client.find_chat_messages(&filter).await
            }
            _ => {
                let search = Search {
                    query: arguments.text("query")?,
                    senders: arguments.people("senders")?,
                    since: arguments.text("since")?,
                    limit: arguments.count("limit", 25, 1, 200)?,
                    links: arguments.flag("include_links", false)?,
                };
                client.search(&search).await
            }
        }
    }

    async fn send(&self, arguments: &Arguments<'_>) -> TeamsResult<Value> {
        let client = &self.shared.client;
        let message = Message {
            text: arguments.message()?,
            html: arguments.flag("html", false)?,
            mentions: arguments.people("mentions")?,
            importance: arguments.choice("importance", &["normal", "high", "urgent"])?,
        };
        if matches!(self.kind, TeamsToolKind::SendChannelMessage) {
            let target = (arguments.required("team")?, arguments.required("channel")?);
            let subject = arguments.text("subject")?;
            let reply_to = arguments.text("reply_to_message_id")?;
            return client
                .send_channel_message(target, subject, reply_to, &message)
                .await;
        }
        let recipients = arguments.people("recipients")?;
        let target = match (arguments.text("chat")?, recipients.is_empty()) {
            (Some(chat), true) => ChatTarget::Chat(chat),
            (None, false) => ChatTarget::People(recipients, arguments.text("topic")?),
            (Some(_), false) => {
                return Err(TeamsError::input(
                    "Give chat or recipients, not both: the message goes to one chat",
                ));
            }
            (None, true) => {
                return Err(TeamsError::input(
                    "Give chat (a chat ID or topic) or recipients (emails)",
                ));
            }
        };
        client.send_chat_message(&target, &message).await
    }
}

/// A tool of a toolkit nobody signed in to: any call asks for the sign-in.
struct SignInTool {
    kind: TeamsToolKind,
    description: Box<str>,
    requirement: DelegatedAuthorizationRequirement,
}

#[async_trait]
impl Tool for SignInTool {
    fn name(&self) -> &str {
        self.kind.name()
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn is_read_only(&self) -> bool {
        !self.kind.sends()
    }

    fn is_concurrency_safe(&self) -> bool {
        !self.kind.sends()
    }

    fn parameters_schema(&self) -> Option<Value> {
        tool_args_schema(self.kind.name())
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        _arguments: Value,
    ) -> adk_core::Result<Value> {
        Err(delegated_authorization_error(&self.requirement))
    }
}

// ---------------------------------------------------------------------------
// Arguments
// ---------------------------------------------------------------------------

/// The arguments of one call. An empty text is an argument left out.
struct Arguments<'a>(&'a Map<String, Value>);

impl<'a> Arguments<'a> {
    /// A name the tool does not have is refused: a mistyped filter or
    /// recipient must not be passed over in silence.
    fn new(tool: &str, arguments: &'a Value) -> TeamsResult<Self> {
        let arguments = arguments
            .as_object()
            .ok_or_else(|| TeamsError::input("The arguments must be an object"))?;
        let schema = tool_args_schema(tool).unwrap_or_default();
        match arguments
            .keys()
            .find(|name| schema["properties"].get(name.as_str()).is_none())
        {
            Some(name) => Err(TeamsError::input(format!(
                "{tool} has no argument '{}'",
                cut(name, 64)
            ))),
            None => Ok(Self(arguments)),
        }
    }

    fn text(&self, name: &str) -> TeamsResult<Option<&'a str>> {
        let text = match self.0.get(name) {
            None | Some(Value::Null) => return Ok(None),
            Some(Value::String(text)) => text.trim(),
            Some(_) => return Err(TeamsError::input(format!("{name} must be a text"))),
        };
        if text.chars().count() > MAX_ARGUMENT_CHARS || text.contains('\0') {
            return Err(TeamsError::input(format!(
                "{name} must be at most {MAX_ARGUMENT_CHARS} characters"
            )));
        }
        Ok(Some(text).filter(|text| !text.is_empty()))
    }

    fn required(&self, name: &str) -> TeamsResult<&'a str> {
        self.text(name)?
            .ok_or_else(|| TeamsError::input(format!("{name} is required")))
    }

    /// The message as it was written; its size is checked once the mentions
    /// are in it.
    fn message(&self) -> TeamsResult<&'a str> {
        self.0
            .get("message")
            .and_then(Value::as_str)
            .ok_or_else(|| TeamsError::input("message is required"))
    }

    fn choice(&self, name: &str, choices: &[&str]) -> TeamsResult<Option<&'a str>> {
        match self.text(name)? {
            Some(text) if !choices.contains(&text) => Err(TeamsError::input(format!(
                "{name} must be one of: {}",
                choices.join(", ")
            ))),
            text => Ok(text),
        }
    }

    fn flag(&self, name: &str, default: bool) -> TeamsResult<bool> {
        match self.0.get(name) {
            None | Some(Value::Null) => Ok(default),
            Some(Value::Bool(flag)) => Ok(*flag),
            Some(Value::String(text)) if text.eq_ignore_ascii_case("true") => Ok(true),
            Some(Value::String(text)) if text.eq_ignore_ascii_case("false") => Ok(false),
            Some(_) => Err(TeamsError::input(format!("{name} must be true or false"))),
        }
    }

    fn count(&self, name: &str, default: usize, min: usize, max: usize) -> TeamsResult<usize> {
        match self.0.get(name) {
            None | Some(Value::Null) => Ok(default),
            Some(value) => integer_like(value)
                .and_then(|count| usize::try_from(count).ok())
                .filter(|count| (min..=max).contains(count))
                .ok_or_else(|| {
                    TeamsError::input(format!("{name} must be a number from {min} to {max}"))
                }),
        }
    }

    fn people(&self, name: &str) -> TeamsResult<Vec<&'a str>> {
        let wrong = || {
            TeamsError::input(format!(
                "{name} must be a list of at most {MAX_PEOPLE} people"
            ))
        };
        let people = match self.0.get(name) {
            None | Some(Value::Null) => return Ok(Vec::new()),
            Some(Value::Array(people)) if people.len() <= MAX_PEOPLE => people,
            Some(_) => return Err(wrong()),
        };
        people
            .iter()
            .map(|who| {
                who.as_str()
                    .map(str::trim)
                    .filter(|who| who.len() <= MAX_ARGUMENT_CHARS)
                    .ok_or_else(wrong)
            })
            .filter(|who| !matches!(who, Ok("")))
            .collect()
    }
}
