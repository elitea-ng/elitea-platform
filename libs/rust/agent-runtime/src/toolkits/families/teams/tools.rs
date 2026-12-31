//! The seven Teams tools: what the model is told, and the call of the client
//! that answers each.

use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use serde_json::Value;

use super::catalogue::tool_args_schema;
use super::client::{
    ChannelTarget, ChatFilter, ChatTarget, ChatView, Message, MessageFilter, Search, TeamsClient,
    too_slow,
};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::config::DelegatedToolkitConfig;
use crate::toolkits::families::microsoft_delegated::graph::GraphAccount;
use crate::toolkits::families::microsoft_delegated::toolset::{
    DelegatedToolsetError, Failure, Family, MaterializedDelegatedToolset, Service, ToolSpec, build,
};
use crate::toolkits::families::microsoft_graph_common::{GraphTransport, ReqwestGraphTransport};
use crate::toolkits::policy::ToolAdmissionPolicy;

/// A read ends here. (A search has its own, shorter limit.)
const READ_TIME: Duration = Duration::from_secs(120);
/// The most people one argument names.
const MAX_PEOPLE: usize = 50;

/// In the order the SDK lists them.
const TOOLS: &[ToolSpec] = &[
    ToolSpec {
        name: "list_teams",
        effect: false,
        action: "list the teams",
        description: "List the Microsoft Teams teams the signed-in person is a member of (id, displayName, description).",
    },
    ToolSpec {
        name: "list_channels",
        effect: false,
        action: "list the channels",
        description: "List the channels of a team (id, displayName, membershipType). Returns 50 by default; use name_contains and limit to narrow.",
    },
    ToolSpec {
        name: "list_chats",
        effect: false,
        action: "list the chats",
        description: "List the signed-in person's Teams chats (1:1, group and meeting chats), most recently active first, with member_count, a short members list, the last message and has_unread. Filter by type, topic or member. By default it shows the first 5 other members without IDs; members ('none', 'summary', 'all'), max_members and include_ids change that.",
    },
    ToolSpec {
        name: "find_chat_messages",
        effect: false,
        action: "read the messages",
        description: "Read the messages of one Teams chat (by chat ID, group chat topic, or a person's email for the 1:1 chat), optionally only from given people or with given text. Returns them oldest first with is_new and matched_by, and watermark / latest_message_id to pass as since / after_message_id next time. Without since and after_message_id, new means unread. Text is cut to text_max_chars (text_truncated is set). It does not read channels.",
    },
    ToolSpec {
        name: "search_teams_messages",
        effect: false,
        action: "search the messages",
        description: "Search Teams messages across all chats and channels of the signed-in person (KQL), optionally only from given people and after a date. Each hit has chatId (read the chat with find_chat_messages) or teamId and channelId. It needs a permission that an administrator grants.",
    },
    ToolSpec {
        name: "send_chat_message",
        effect: true,
        action: "send the chat message",
        description: "Send a Teams chat message as the signed-in person, to an existing chat (chat) or to people by email (recipients): one person is the 1:1 chat, several are the group chat with exactly those members, created if needed. With a chat ID, give the topic of the chat too, or the recipients if it has none. Returns message_id and chat_id. To @mention somebody, which notifies them, write @[email] in the message: 'Thanks @[anna@contoso.com], can you review this?'. A plain '@name' notifies nobody. People in mentions who are not in the text are tagged at the start. importance 'high' marks the message Important; 'urgent' notifies again every 2 minutes for 20 minutes. Leave it out for an ordinary message. It is sent once: after an unclear answer, read the chat before you send again.",
    },
    ToolSpec {
        name: "send_channel_message",
        effect: true,
        action: "send the channel message",
        description: "Post a message to a Teams channel as the signed-in person, or reply to a post with reply_to_message_id. With an ID as team or channel, give team_name or channel_name too. Returns message_id and thread_id. To @mention somebody, which notifies them, write @[email] in the message: 'Release is out, @[anna@contoso.com] please verify'. A plain '@name' notifies nobody. People in mentions who are not in the text are tagged at the start. importance 'high' marks the post Important. Leave it out for an ordinary post. It is sent once: after an unclear answer, look in the channel before you send again.",
    },
];

const FAMILY: Family = Family {
    toolkit_type: "teams",
    tools: TOOLS,
    schema: tool_args_schema,
};

/// Every tool this family serves; none needs the run's file store.
pub(crate) fn tool_catalog() -> Vec<(&'static str, bool)> {
    TOOLS.iter().map(|tool| (tool.name, false)).collect()
}

#[cfg(test)]
pub(in crate::toolkits) fn served_tool_names() -> Vec<String> {
    TOOLS.iter().map(|tool| tool.name.to_owned()).collect()
}

pub(crate) fn build_teams_toolset(
    toolkit_name: &str,
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    let transport = ReqwestGraphTransport::new().map_err(|_| DelegatedToolsetError::Invalid)?;
    build_over(toolkit_name, config, policy, Arc::new(transport))
}

/// The toolset over a transport: the real one, or a mocked Graph.
pub(in crate::toolkits) fn build_over(
    toolkit_name: &str,
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    transport: Arc<dyn GraphTransport>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    build(&FAMILY, toolkit_name, config, policy, |account| {
        Ok(Arc::new(TeamsClient::new(GraphAccount::with_transport(
            account, transport,
        ))))
    })
}

#[async_trait]
impl Service for TeamsClient {
    async fn call(&self, tool: &'static str, arguments: &Arguments) -> Result<Value, Failure> {
        // A send has no time limit of its own here: to stop waiting for the
        // answer would not stop the message.
        match tool {
            "send_chat_message" => return send_to_chat(self, arguments).await,
            "send_channel_message" => return send_to_channel(self, arguments).await,
            _ => {}
        }
        tokio::time::timeout(READ_TIME, read(self, tool, arguments))
            .await
            .unwrap_or_else(|_| Err(too_slow()))
    }
}

async fn read(client: &TeamsClient, tool: &str, arguments: &Arguments) -> Result<Value, Failure> {
    let links = arguments.flag("include_links");
    let limit = arguments.count("limit");
    match tool {
        "list_teams" => client.list_teams(text(arguments, "name_contains")).await,
        "list_channels" => {
            let team = required(arguments, "team")?;
            let name = text(arguments, "name_contains");
            client.list_channels(team, name, limit, links).await
        }
        "list_chats" => {
            let filter = ChatFilter {
                kind: arguments.text("chat_type"),
                topic: text(arguments, "topic_contains"),
                member: text(arguments, "member"),
                unread_only: arguments.flag("unread_only"),
                limit,
                view: ChatView {
                    members: arguments.text("members").unwrap_or("summary"),
                    max_members: arguments.count("max_members"),
                    ids: arguments.flag("include_ids"),
                    links,
                    last_message_chars: arguments.count("last_message_chars"),
                },
            };
            client.list_chats(&filter).await
        }
        "find_chat_messages" => {
            let hours = i64::try_from(arguments.count("lookback_hours"));
            let filter = MessageFilter {
                chat: required(arguments, "chat")?,
                senders: people(arguments, "senders")?,
                since: arguments.text("since"),
                after_message_id: arguments.text("after_message_id"),
                text_contains: text(arguments, "text_contains"),
                only_new: arguments.flag("only_new"),
                include_own: arguments.flag("include_own"),
                lookback_hours: hours.unwrap_or(24),
                limit,
                text_chars: arguments.count("text_max_chars"),
                links,
            };
            client.find_chat_messages(&filter).await
        }
        "search_teams_messages" => {
            let search = Search {
                query: text(arguments, "query"),
                senders: people(arguments, "senders")?,
                since: arguments.text("since"),
                limit,
                links,
            };
            client.search(&search).await
        }
        _ => Err(Failure::Input("the tool is not served".to_owned())),
    }
}

async fn send_to_chat(client: &TeamsClient, arguments: &Arguments) -> Result<Value, Failure> {
    let recipients = people(arguments, "recipients")?;
    let topic = text(arguments, "topic");
    let target = match text(arguments, "chat") {
        Some(chat) => ChatTarget::Chat(chat, topic, recipients),
        None if !recipients.is_empty() => ChatTarget::People(recipients, topic),
        None => {
            return Err(Failure::Input(
                "give chat (a chat ID or topic) or recipients (emails)".to_owned(),
            ));
        }
    };
    client
        .send_chat_message(&target, &message(arguments)?)
        .await
}

async fn send_to_channel(client: &TeamsClient, arguments: &Arguments) -> Result<Value, Failure> {
    client
        .send_channel_message(
            &ChannelTarget {
                team: required(arguments, "team")?,
                team_name: text(arguments, "team_name"),
                channel: required(arguments, "channel")?,
                channel_name: text(arguments, "channel_name"),
            },
            text(arguments, "subject"),
            arguments.text("reply_to_message_id"),
            &message(arguments)?,
        )
        .await
}

fn message(arguments: &Arguments) -> Result<Message<'_>, Failure> {
    Ok(Message {
        text: arguments.required("message")?,
        html: arguments.flag("html"),
        mentions: people(arguments, "mentions")?,
        importance: arguments.text("importance"),
    })
}

fn text<'a>(arguments: &'a Arguments, name: &str) -> Option<&'a str> {
    arguments.text(name).map(str::trim)
}

fn required<'a>(arguments: &'a Arguments, name: &str) -> Result<&'a str, Failure> {
    Ok(arguments.required(name)?.trim())
}

fn people<'a>(arguments: &'a Arguments, name: &str) -> Result<Vec<&'a str>, Failure> {
    let people = arguments.list(name);
    if people.len() > MAX_PEOPLE {
        return Err(Failure::Input(format!(
            "{name} names more than {MAX_PEOPLE} people"
        )));
    }
    Ok(people)
}
