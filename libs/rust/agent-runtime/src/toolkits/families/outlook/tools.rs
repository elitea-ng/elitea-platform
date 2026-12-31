//! The twelve Outlook tools, and which part of the family answers each.

use std::sync::Arc;

use async_trait::async_trait;
use serde_json::Value;

use super::catalogue::tool_args_schema;
use super::mail::Mail;
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::config::DelegatedToolkitConfig;
use crate::toolkits::families::microsoft_delegated::graph::GraphAccount;
use crate::toolkits::families::microsoft_delegated::toolset::{
    DelegatedToolsetError, Failure, Family, MaterializedDelegatedToolset, Service, ToolSpec, build,
};
use crate::toolkits::policy::ToolAdmissionPolicy;

/// In the order the SDK lists them.
const TOOLS: &[ToolSpec] = &[
    ToolSpec {
        name: "list_messages",
        effect: false,
        action: "list the messages",
        description: "List email messages from a mail folder (inbox, sentitems, drafts, etc.). Compact by default: a 200-char preview and at most 5 To/Cc recipients per message (to_more / cc_more give the rest); use include_preview, preview_chars, max_recipients or include_ids to adjust",
    },
    ToolSpec {
        name: "get_message",
        effect: false,
        action: "read the message",
        description: "Get a specific email message by its ID. The body is plain text and capped at 8000 characters by default (body_truncated / body_total_chars say when it was cut); use body_format='html', max_body_chars (0 = no limit) or max_recipients to adjust",
    },
    ToolSpec {
        name: "send_mail",
        effect: true,
        action: "send the message",
        description: "Send a new email message. Returns message_id and conversation_id of the sent message; store them to later detect replies with get_thread_messages",
    },
    ToolSpec {
        name: "reply_to_message",
        effect: true,
        action: "send the reply",
        description: "Reply to an email message. Returns message_id and conversation_id of the sent reply",
    },
    ToolSpec {
        name: "mark_as_read",
        effect: true,
        action: "mark the message",
        description: "Mark an email as read or unread",
    },
    ToolSpec {
        name: "list_folders",
        effect: false,
        action: "list the folders",
        description: "List mail folders including nested subfolders (path and ID for each). Returns 20 by default; use parent, depth, name_contains, sort_by and limit to narrow or page through large mailboxes",
    },
    ToolSpec {
        name: "move_message",
        effect: true,
        action: "move the message",
        description: "Move an email to a different folder. Not for Deleted Items: use delete_message",
    },
    ToolSpec {
        name: "delete_message",
        effect: true,
        action: "delete the message",
        description: "Delete an email message",
    },
    ToolSpec {
        name: "search_messages",
        effect: false,
        action: "search the messages",
        description: "Search for email messages using a KQL query (from:, to:, subject:, body:, received:, ...)",
    },
    ToolSpec {
        name: "check_new_messages",
        effect: false,
        action: "check for new messages",
        description: "Quickly check whether new or unread emails are present, optionally only from given senders or sent to given distribution lists. Returns has_new, counts, a few latest messages and a watermark / latest_message_id to pass as since / after_message_id next time. The latest messages are brief (id, from, subject, time); use latest_limit to change how many",
    },
    ToolSpec {
        name: "find_new_messages",
        effect: false,
        action: "find new messages",
        description: "Find emails from given people and/or sent to given distribution lists and identify which are new (received after since / after_message_id, or unread when neither is given). Each message has is_new and matched_by; the result has a watermark / latest_message_id for the next call. Previews and recipient lists are capped (preview_chars, max_recipients)",
    },
    ToolSpec {
        name: "get_thread_messages",
        effect: false,
        action: "read the thread",
        description: "Get all messages of an email thread (conversation) across folders, oldest first, and identify new messages in it (after since / after_message_id, or unread). Reports new_replies_count (new messages not sent by the mailbox owner). With include_body each body is capped at 2000 characters by default (max_body_chars)",
    },
];

const FAMILY: Family = Family {
    toolkit_type: "outlook",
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

pub(crate) fn build_outlook_toolset(
    toolkit_name: &str,
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    build(&FAMILY, toolkit_name, config, policy, |account| {
        Ok(Arc::new(Mail::new(GraphAccount::new(account)?)))
    })
}

/// The toolset over a mocked Graph.
#[cfg(test)]
pub(in crate::toolkits) fn test_build(
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    transport: Arc<dyn crate::toolkits::families::microsoft_graph_common::GraphTransport>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    build(&FAMILY, "mail", config, policy, |account| {
        Ok(Arc::new(Mail::new(GraphAccount::with_transport(
            account, transport,
        ))))
    })
}

#[async_trait]
impl Service for Mail {
    async fn call(&self, tool: &'static str, arguments: &Arguments) -> Result<Value, Failure> {
        match tool {
            "list_messages" => {
                self.list_messages(arguments, arguments.text("search"))
                    .await
            }
            "search_messages" => {
                let query = arguments.required("query")?;
                self.list_messages(arguments, Some(query)).await
            }
            "get_message" => self.get_message(arguments).await,
            "check_new_messages" => self.check_new_messages(arguments).await,
            "find_new_messages" => self.find_new_messages(arguments).await,
            "get_thread_messages" => self.get_thread_messages(arguments).await,
            "list_folders" => self.list_folders(arguments).await,
            "send_mail" => self.send_mail(arguments).await,
            "reply_to_message" => self.reply_to_message(arguments).await,
            "mark_as_read" => self.mark_as_read(arguments).await,
            "move_message" => self.move_message(arguments).await,
            "delete_message" => self.delete_message(arguments).await,
            _ => Err(Failure::Input("the tool is not served".to_owned())),
        }
    }
}
