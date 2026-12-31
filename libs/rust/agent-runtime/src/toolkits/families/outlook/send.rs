//! The changes: send, reply, mark, move and delete.
//!
//! A mail is made as a draft and then sent, because only a draft has the id
//! that later finds its replies. An account that may send but not write
//! drafts sends directly, and the copy is looked up in Sent Items.

use std::collections::BTreeSet;
use std::time::Duration;

use chrono::{DateTime, TimeDelta, Utc};
use reqwest::Method;
use serde_json::{Map, Value, json};

use super::mail::{Mail, READ, is_all_folders};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::config::is_address;
use crate::toolkits::families::microsoft_delegated::graph::{
    address_text, field, instant_text, is_id, item_id, may_have_happened, odata_text,
    parse_instant, when_unclear,
};
use crate::toolkits::families::microsoft_delegated::named::{
    People, addresses, check_title, compare_people, wrong_people,
};
use crate::toolkits::families::microsoft_delegated::toolset::Failure;
use crate::toolkits::families::microsoft_graph_common::{GraphError, GraphErrorKind};

const WRITE: &str = "Mail.ReadWrite";
const SEND: &str = "Mail.Send";
/// The limit Exchange Online puts on one message.
const MAX_RECIPIENTS: usize = 500;
const SENT_FIELDS: &str = "id,conversationId,internetMessageId,subject,toRecipients,sentDateTime";
const NAME_FIELDS: &str = "id,subject";
const REPLY_FIELDS: &str = "id,conversationId,subject,from,replyTo,toRecipients,ccRecipients";
/// The copy in Sent Items appears a little after the mail is sent.
const LOOKUP_DELAYS: [Duration; 3] = [
    Duration::from_secs(1),
    Duration::from_secs(2),
    Duration::from_secs(4),
];
const OTHER_PEOPLE: &str = "Microsoft would send this reply to other people than the message names, so nothing was sent. Use send_mail and name the people";
const NO_COPY_NOTE: &str = "The message was sent, but its Sent Items copy was not found yet, so message_id / conversation_id are unavailable. Do not resend.";
const MAYBE_SENT: &str = "Microsoft gave no clear answer: the message may have been sent. Do not send it again; ask the person to look in Sent Items first";
const MAYBE_A_DRAFT: &str = "Microsoft gave no clear answer. The message was not sent, but a draft of it may be in Drafts. Do not repeat the call; tell the person";

impl Mail {
    /// A `POST` below the account.
    async fn post(
        &self,
        path: &[&str],
        body: Option<Value>,
        needed: &str,
    ) -> Result<Map<String, Value>, Failure> {
        let url = self.graph.url(path, &[])?;
        self.graph
            .change(Method::POST, url, &[], body, needed)
            .await
    }

    /// The message a call names with its id and its subject. The person who
    /// approves the call reads the subject, so it must be the real one.
    async fn named_message<'a>(
        &self,
        arguments: &'a Arguments,
        fields: &str,
        needed: &str,
    ) -> Result<(&'a str, Value), Failure> {
        let id = item_id("message_id", arguments.required("message_id")?)?;
        let subject = arguments.required("subject")?;
        let url = self.graph.url(&["messages", id], &[("$select", fields)])?;
        let message = Value::Object(self.graph.get(url, &[], needed).await?);
        check_title(
            "subject",
            subject,
            "message",
            message.get("subject").and_then(Value::as_str),
        )?;
        Ok((id, message))
    }

    async fn remove_draft(&self, id: &str) {
        if let Ok(url) = self.graph.url(&["messages", id], &[])
            && self
                .graph
                .change(Method::DELETE, url, &[], None, WRITE)
                .await
                .is_err()
        {
            tracing::warn!(
                code = "draft_not_removed",
                "outlook: an unsent draft was left in the mailbox"
            );
        }
    }

    /// Send a draft, and remove it when Graph refuses to send it.
    async fn send_draft(&self, draft: &Value) -> Result<(), Failure> {
        let id = draft
            .get("id")
            .and_then(Value::as_str)
            .filter(|id| is_id(id))
            .ok_or_else(|| {
                Failure::Graph(GraphError::new(
                    GraphErrorKind::InvalidResponse,
                    "Microsoft Graph returned a draft without an id; nothing was sent",
                ))
            })?;
        let Err(failure) = self.post(&["messages", id, "send"], None, SEND).await else {
            return Ok(());
        };
        if may_have_happened(&failure) {
            return Err(when_unclear(failure, MAYBE_SENT));
        }
        if failure.graph_kind() == Some(GraphErrorKind::NotFound) {
            // The draft is gone. If another program sent it, its id names the
            // copy in Sent Items: it is not deleted.
            return Err(Failure::NotFound(format!(
                "the draft is no longer there. {MAYBE_SENT}"
            )));
        }
        self.remove_draft(id).await;
        Err(failure)
    }

    /// The copy of a mail that was sent directly. The mail is sent already, so
    /// a failure here is only "not found".
    async fn sent_copy(
        &self,
        started: DateTime<Utc>,
        subject: Option<&str>,
        conversation: Option<&str>,
    ) -> Option<Value> {
        let mut query = vec![("$select", SENT_FIELDS.to_owned())];
        if let Some(conversation) = conversation {
            query.push(("$top", "50".to_owned()));
            query.push((
                "$filter",
                format!("conversationId eq {}", odata_text(conversation)),
            ));
        } else {
            query.push(("$top", "25".to_owned()));
            query.push((
                "$filter",
                format!("sentDateTime ge {}", instant_text(started)),
            ));
            query.push(("$orderby", "sentDateTime desc".to_owned()));
        }
        let query: Vec<(&str, &str)> = query
            .iter()
            .map(|(name, value)| (*name, value.as_str()))
            .collect();
        for delay in LOOKUP_DELAYS {
            tokio::time::sleep(delay).await;
            let url = self
                .graph
                .url(&["mailFolders", "sentitems", "messages"], &query)
                .ok()?;
            let page = self.graph.get(url, &[], READ).await.ok()?;
            let newest = page
                .get("value")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
                .filter_map(|message| {
                    let sent = message.get("sentDateTime").and_then(Value::as_str)?;
                    let sent = parse_instant(sent).ok()?;
                    let same_subject = subject.is_none_or(|subject| {
                        message
                            .get("subject")
                            .and_then(Value::as_str)
                            .unwrap_or_default()
                            == subject
                    });
                    (sent >= started && same_subject).then_some((sent, message))
                })
                .max_by_key(|(sent, _)| *sent);
            if let Some((_, message)) = newest {
                return Some(message.clone());
            }
        }
        None
    }

    pub(super) async fn send_mail(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let to = arguments.list("to");
        let cc = arguments.list("cc");
        let bcc = arguments.list("bcc");
        if to.is_empty() {
            return Err(Failure::Input(
                "to must name at least one address".to_owned(),
            ));
        }
        if to.len() + cc.len() + bcc.len() > MAX_RECIPIENTS {
            return Err(Failure::Input(format!(
                "a message has at most {MAX_RECIPIENTS} recipients"
            )));
        }
        let subject = arguments.text("subject").unwrap_or_default();
        let mut message = json!({
            "subject": subject,
            "body": {
                "contentType": if arguments.flag("html") { "HTML" } else { "Text" },
                "content": arguments.text("body").unwrap_or_default(),
            },
            "toRecipients": recipients("to", &to)?,
        });
        for (name, field, addresses) in
            [("cc", "ccRecipients", &cc), ("bcc", "bccRecipients", &bcc)]
        {
            if !addresses.is_empty() {
                message[field] = recipients(name, addresses)?;
            }
        }
        match self.post(&["messages"], Some(message.clone()), WRITE).await {
            Ok(draft) => {
                let draft = Value::Object(draft);
                self.send_draft(&draft).await?;
                Ok(Value::Object(sent_result(Some(&draft), &to)))
            }
            Err(failure) if failure.graph_kind() == Some(GraphErrorKind::Forbidden) => {
                let started = search_start();
                self.post(
                    &["sendMail"],
                    Some(json!({"message": message, "saveToSentItems": true})),
                    SEND,
                )
                .await
                .map_err(|failure| when_unclear(failure, MAYBE_SENT))?;
                let copy = self.sent_copy(started, Some(subject), None).await;
                Ok(Value::Object(sent_result(copy.as_ref(), &to)))
            }
            Err(failure) => Err(when_unclear(failure, MAYBE_A_DRAFT)),
        }
    }

    /// Who gets a reply: the reply address of the message, else its sender,
    /// and with `reply_all` its To and Cc. The address of the account itself
    /// is left out when it is known.
    fn reply_people(&self, original: &Value, reply_all: bool) -> BTreeSet<String> {
        let mut people = addresses(original.get("replyTo"));
        if people.is_empty() {
            let sender = address_text(original.get("from")).to_lowercase();
            people.extend((!sender.is_empty()).then_some(sender));
        }
        if reply_all {
            let mut others = addresses(original.get("toRecipients"));
            others.extend(addresses(original.get("ccRecipients")));
            if let Some(mailbox) = self.graph.mailbox() {
                others.remove(&mailbox.to_lowercase());
            }
            people.extend(others);
        }
        people
    }

    pub(super) async fn reply_to_message(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let reply_all = arguments.flag("reply_all");
        let given = arguments.list("to");
        if given.is_empty() {
            return Err(Failure::Input(
                "to must name the people who get the reply".to_owned(),
            ));
        }
        let (id, original) = self.named_message(arguments, REPLY_FIELDS, READ).await?;
        let people = self.reply_people(&original, reply_all);
        // Graph leaves the person out of a reply to all, and only the draft
        // shows which address that is.
        let not_named = match compare_people(&given, &people) {
            People::Same => BTreeSet::new(),
            People::Without(rest) if reply_all && rest.len() == 1 => rest,
            People::Without(_) | People::Others => return Err(wrong_people("to", &people)),
        };
        let comment = json!({"comment": arguments.text("body").unwrap_or_default()});
        let (draft_action, direct_action) = if reply_all {
            ("createReplyAll", "replyAll")
        } else {
            ("createReply", "reply")
        };
        let mut result = match self
            .post(
                &["messages", id, draft_action],
                Some(comment.clone()),
                WRITE,
            )
            .await
        {
            Ok(draft) => {
                let draft = Value::Object(draft);
                let reached = all_recipients(&draft);
                if reached
                    .iter()
                    .any(|address| not_named.contains(address) || !people.contains(address))
                {
                    if let Some(id) = draft
                        .get("id")
                        .and_then(Value::as_str)
                        .filter(|id| is_id(id))
                    {
                        self.remove_draft(id).await;
                    }
                    return Err(if reached.is_subset(&people) {
                        wrong_people("to", &reached)
                    } else {
                        Failure::Input(OTHER_PEOPLE.to_owned())
                    });
                }
                self.send_draft(&draft).await?;
                sent_result(Some(&draft), &[])
            }
            Err(failure) if failure.graph_kind() == Some(GraphErrorKind::Forbidden) => {
                if !not_named.is_empty() {
                    return Err(wrong_people("to", &people));
                }
                let started = search_start();
                self.post(&["messages", id, direct_action], Some(comment), SEND)
                    .await
                    .map_err(|failure| when_unclear(failure, MAYBE_SENT))?;
                let conversation = original.get("conversationId").and_then(Value::as_str);
                // Without the conversation any recent mail would match.
                let copy = match conversation {
                    Some(conversation) => self.sent_copy(started, None, Some(conversation)).await,
                    None => None,
                };
                sent_result(copy.as_ref(), &[])
            }
            Err(failure) => return Err(when_unclear(failure, MAYBE_A_DRAFT)),
        };
        result.insert("in_reply_to".to_owned(), json!(id));
        Ok(Value::Object(result))
    }

    pub(super) async fn mark_as_read(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let id = item_id("message_id", arguments.required("message_id")?)?;
        let is_read = arguments.flag("is_read");
        let url = self.graph.url(&["messages", id], &[])?;
        self.graph
            .change(
                Method::PATCH,
                url,
                &[],
                Some(json!({"isRead": is_read})),
                WRITE,
            )
            .await?;
        Ok(json!(if is_read {
            "Message marked as read"
        } else {
            "Message marked as unread"
        }))
    }

    async fn move_to(&self, id: &str, folder: &str) -> Result<Map<String, Value>, Failure> {
        self.post(
            &["messages", id, "move"],
            Some(json!({"destinationId": folder})),
            WRITE,
        )
        .await
    }

    pub(super) async fn move_message(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let destination = arguments.required("destination_folder")?;
        if is_all_folders(destination) {
            return Err(Failure::Input(
                "destination_folder must name one folder".to_owned(),
            ));
        }
        let (id, _) = self.named_message(arguments, NAME_FIELDS, WRITE).await?;
        let folder = self.resolve_folder(destination).await?;
        self.check_not_deleted(&folder).await?;
        let moved = Value::Object(self.move_to(id, &folder).await?);
        Ok(json!({
            "id": field(&moved, "id"),
            "subject": field(&moved, "subject"),
            "message": format!("Message moved to {destination}"),
        }))
    }

    pub(super) async fn delete_message(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let (id, _) = self.named_message(arguments, NAME_FIELDS, WRITE).await?;
        if arguments.flag("permanent") {
            let url = self.graph.url(&["messages", id], &[])?;
            self.graph
                .change(Method::DELETE, url, &[], None, WRITE)
                .await?;
            return Ok(json!("Message permanently deleted"));
        }
        self.move_to(id, "deleteditems").await?;
        Ok(json!("Message moved to Deleted Items"))
    }
}

/// Everybody a draft goes to.
fn all_recipients(draft: &Value) -> BTreeSet<String> {
    ["toRecipients", "ccRecipients", "bccRecipients"]
        .iter()
        .flat_map(|name| addresses(draft.get(name)))
        .collect()
}

/// The earliest time a mail sent now can have: clocks differ a little.
fn search_start() -> DateTime<Utc> {
    Utc::now() - TimeDelta::minutes(2)
}

fn recipients(name: &str, addresses: &[&str]) -> Result<Value, Failure> {
    addresses
        .iter()
        .enumerate()
        .map(|(position, address)| {
            if is_address(address) {
                Ok(json!({"emailAddress": {"address": address}}))
            } else {
                Err(Failure::Input(format!(
                    "entry {} of {name} is not a mail address",
                    position + 1
                )))
            }
        })
        .collect()
}

fn sent_result(sent: Option<&Value>, asked_for: &[&str]) -> Map<String, Value> {
    let value = |name: &str| sent.map_or(Value::Null, |message| field(message, name));
    let to: Vec<&str> = sent.map_or_else(
        || asked_for.to_vec(),
        |message| {
            message
                .get("toRecipients")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
                .map(|recipient| address_text(Some(recipient)))
                .collect()
        },
    );
    let mut result = Map::new();
    result.insert("status".to_owned(), json!("sent"));
    result.insert("message_id".to_owned(), value("id"));
    result.insert("conversation_id".to_owned(), value("conversationId"));
    result.insert("internet_message_id".to_owned(), value("internetMessageId"));
    result.insert("subject".to_owned(), value("subject"));
    result.insert("to".to_owned(), json!(to));
    if sent.is_none() {
        result.insert("note".to_owned(), json!(NO_COPY_NOTE));
    }
    result
}
