//! The reads: messages, new messages and threads.

use serde_json::{Map, Value, json};

use super::messages::{
    Bound, People, Shown, add_recipients, brief_message, format_message, is_unread, newest,
    received,
};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::graph::{
    GraphAccount, Predicate, TEXT_BODIES, address_text, cut, field, instant_text, item_id,
    mail_address, odata_text, parse_instant,
};
use crate::toolkits::families::microsoft_delegated::toolset::Failure;
use crate::toolkits::families::microsoft_graph_common::{Collected, GraphErrorKind};

pub(super) const READ: &str = "Mail.Read";
pub(super) const PAGE_SIZE: usize = 100;
/// The most messages or folders one call looks at.
pub(super) const MAX_SCAN: usize = 1_000;
/// The most addresses one search names: they go into one request address.
const MAX_PEOPLE: usize = 50;

const LIST_FIELDS: &str = "id,conversationId,subject,from,toRecipients,ccRecipients,receivedDateTime,isRead,hasAttachments";
const SUMMARY_FIELDS: &str = "id,conversationId,parentFolderId,subject,from,toRecipients,ccRecipients,receivedDateTime,isRead,isDraft,hasAttachments";
const CHECK_FIELDS: &str =
    "id,conversationId,subject,from,toRecipients,ccRecipients,receivedDateTime,isRead";
const MESSAGE_FIELDS: &str = "id,conversationId,subject,from,toRecipients,ccRecipients,receivedDateTime,sentDateTime,isRead,importance,hasAttachments";

/// Graph wants the property it sorts by first in the filter; this clause is
/// true for every message.
const ANY_DATE: &str = "receivedDateTime ge 1900-01-01T00:00:00Z";

/// The mail of one account.
pub(in crate::toolkits) struct Mail {
    pub(super) graph: GraphAccount,
}

/// What one search asks for.
struct Search<'a> {
    bound: &'a Bound,
    people: &'a People,
    unread_only: bool,
    only_new: bool,
    fields: &'a str,
    limit: usize,
}

impl Mail {
    pub(super) const fn new(graph: GraphAccount) -> Self {
        Self { graph }
    }

    /// The path of a folder's messages; of the whole mailbox for `all`.
    async fn messages_path(&self, folder: Option<&str>) -> Result<Vec<String>, Failure> {
        let mut path = Vec::new();
        if let Some(folder) = folder.filter(|folder| !is_all_folders(folder)) {
            path.push("mailFolders".to_owned());
            path.push(self.resolve_folder(folder).await?);
        }
        path.push("messages".to_owned());
        Ok(path)
    }

    pub(super) async fn list_messages(
        &self,
        arguments: &Arguments,
        search: Option<&str>,
    ) -> Result<Value, Failure> {
        let limit = arguments.count("limit");
        let unread_only = arguments.flag("unread_only");
        // `search_messages` always shows the preview.
        let fields = if arguments.optional_flag("include_preview").unwrap_or(true) {
            format!("{LIST_FIELDS},bodyPreview")
        } else {
            LIST_FIELDS.to_owned()
        };
        let path = self.messages_path(arguments.text("folder")).await?;
        let found = if let Some(search) = search {
            // Graph takes no sort order or filter beside a search: the answer
            // is sorted by date, and read messages are left out here.
            let quoted = format!("\"{}\"", search.replace('\\', "\\\\").replace('"', "\\\""));
            let page = limit.min(PAGE_SIZE).to_string();
            let url = self.graph.url(
                &segments(&path),
                &[("$top", &page), ("$select", &fields), ("$search", &quoted)],
            )?;
            let unread: Predicate<'_> = &is_unread;
            self.graph
                .collect(
                    url,
                    &[],
                    READ,
                    (limit, MAX_SCAN),
                    unread_only.then_some(unread),
                )
                .await?
        } else {
            let filters = if unread_only {
                vec!["isRead eq false".to_owned()]
            } else {
                Vec::new()
            };
            self.query(&path, filters, &fields, limit, None, false)
                .await?
        };
        let shown = Shown::from_arguments(arguments);
        Ok(found
            .items
            .iter()
            .map(|message| Value::Object(format_message(message, shown)))
            .collect())
    }

    /// Messages by filter, sorted by the time they were received. When Graph
    /// says the filter is too complex to sort, they are sorted here.
    async fn query(
        &self,
        path: &[String],
        mut filters: Vec<String>,
        fields: &str,
        limit: usize,
        predicate: Option<Predicate<'_>>,
        oldest_first: bool,
    ) -> Result<Collected, Failure> {
        if filters
            .first()
            .is_some_and(|filter| !filter.starts_with("receivedDateTime"))
        {
            filters.insert(0, ANY_DATE.to_owned());
        }
        let filter = filters.join(" and ");
        let page = limit.clamp(1, PAGE_SIZE).to_string();
        let order = if oldest_first {
            "receivedDateTime asc"
        } else {
            "receivedDateTime desc"
        };
        let mut query = vec![("$select", fields)];
        if !filter.is_empty() {
            query.push(("$filter", &filter));
        }
        let mut sorted = query.clone();
        sorted.extend([("$top", page.as_str()), ("$orderby", order)]);
        let url = self.graph.url(&segments(path), &sorted)?;
        match self
            .graph
            .collect(url, &[], READ, (limit, MAX_SCAN), predicate)
            .await
        {
            Err(Failure::Graph(error))
                if error.status() == Some(400) && too_complex(&error.to_string()) => {}
            answer => return answer,
        }
        let whole_page = PAGE_SIZE.to_string();
        query.push(("$top", &whole_page));
        let url = self.graph.url(&segments(path), &query)?;
        let mut found = self
            .graph
            .collect(url, &[], READ, (MAX_SCAN, MAX_SCAN), predicate)
            .await?;
        found
            .items
            .sort_by(|left, right| received(left).cmp(received(right)));
        if !oldest_first {
            found.items.reverse();
        }
        found.has_more |= found.items.len() > limit;
        found.items.truncate(limit);
        Ok(found)
    }

    /// The fields that identify one message.
    pub(super) async fn message_reference(
        &self,
        name: &str,
        message_id: &str,
        advice: &str,
    ) -> Result<Map<String, Value>, Failure> {
        let id = item_id(name, message_id)?;
        let url = self.graph.url(
            &["messages", id],
            &[(
                "$select",
                "id,conversationId,subject,receivedDateTime,sentDateTime",
            )],
        )?;
        self.graph.get(url, &[], READ).await.map_err(|failure| {
            if failure.graph_kind() == Some(GraphErrorKind::NotFound) {
                Failure::NotFound(format!(
                    "the message of {name} was not found: it was deleted, or the id is not one these tools returned and the message was moved{advice}"
                ))
            } else {
                failure
            }
        })
    }

    /// `since` and `after_message_id` as one point; the later one wins.
    async fn bound(&self, arguments: &Arguments) -> Result<Bound, Failure> {
        let since = arguments.text("since").map(parse_instant).transpose()?;
        let mut bound = Bound {
            after: since,
            inclusive: false,
            not_new: Vec::new(),
            anchor: None,
        };
        let Some(message_id) = arguments.text("after_message_id") else {
            return Ok(bound);
        };
        let anchor = self
            .message_reference(
                "after_message_id",
                message_id,
                ". Pass since with a time instead",
            )
            .await?;
        let time = ["receivedDateTime", "sentDateTime"]
            .iter()
            .find_map(|name| anchor.get(*name).and_then(Value::as_str))
            .and_then(|time| parse_instant(time).ok());
        if time.is_some() && time >= since {
            bound.after = time;
            // Messages of the same second are not lost; the anchor is left out.
            bound.inclusive = true;
            bound.not_new.push(message_id.trim().to_owned());
            if let Some(id) = anchor.get("id").and_then(Value::as_str) {
                bound.not_new.push(id.to_owned());
            }
        }
        bound.anchor = Some(anchor);
        Ok(bound)
    }

    /// New (or all) messages from and to the given people. Graph filters the
    /// time, the read state and the senders; recipients are matched here.
    async fn search(
        &self,
        folder: Option<&str>,
        search: &Search<'_>,
    ) -> Result<Collected, Failure> {
        let people = search.people;
        if people.senders.len() + people.recipients.len() > MAX_PEOPLE {
            return Err(Failure::Input(format!(
                "senders and recipients name more than {MAX_PEOPLE} addresses together"
            )));
        }
        let after = search.bound.after.filter(|_| search.only_new);
        let mut filters = Vec::new();
        if let Some(after) = after {
            filters.push(format!(
                "receivedDateTime {} {}",
                if search.bound.inclusive { "ge" } else { "gt" },
                instant_text(after)
            ));
        }
        if search.unread_only {
            filters.push("isRead eq false".to_owned());
        }
        if !people.senders.is_empty() && people.recipients.is_empty() {
            let senders: Vec<String> = people
                .senders
                .iter()
                .map(|address| format!("from/emailAddress/address eq {}", odata_text(address)))
                .collect();
            filters.push(format!("({})", senders.join(" or ")));
        }
        let predicate = |message: &Value| {
            (after.is_none() || search.bound.is_new(message))
                && (people.is_anyone() || !people.matches(message).is_empty())
        };
        let path = self.messages_path(folder).await?;
        // Oldest first when it looks for new mail, so that a cut answer can be
        // continued from its watermark.
        self.query(
            &path,
            filters,
            search.fields,
            search.limit,
            Some(&predicate),
            after.is_some(),
        )
        .await
    }

    pub(super) async fn check_new_messages(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let bound = self.bound(arguments).await?;
        let people = People::from_arguments(arguments);
        let shown = arguments.count("latest_limit");
        let mut path = None;
        let mut folder = None;
        if let Some(name) = arguments
            .text("folder")
            .filter(|folder| !is_all_folders(folder))
        {
            let id = self.resolve_folder(name).await?;
            let url = self.graph.url(
                &["mailFolders", &id],
                &[("$select", "id,displayName,unreadItemCount,totalItemCount")],
            )?;
            folder = Some(Value::Object(self.graph.get(url, &[], READ).await?));
            path = Some(id);
        }
        let unread = bound.after.is_none();
        // The folder's own counter is exact, so only a few messages are read.
        let counter = folder
            .as_ref()
            .filter(|_| unread && people.is_anyone())
            .map(|folder| folder.get("unreadItemCount").and_then(Value::as_u64));
        let found = self
            .search(
                path.as_deref(),
                &Search {
                    bound: &bound,
                    people: &people,
                    unread_only: unread,
                    only_new: true,
                    fields: CHECK_FIELDS,
                    limit: if counter.is_some() {
                        shown.max(1)
                    } else {
                        MAX_SCAN
                    },
                },
            )
            .await?;
        let (new_count, unread_count, truncated) = match counter {
            Some(count) => {
                let count = count.unwrap_or(0);
                (json!(count), json!(count), false)
            }
            None => (
                json!(found.items.len()),
                json!(found.items.iter().filter(|item| is_unread(item)).count()),
                found.has_more,
            ),
        };
        let mut latest: Vec<&Value> = found.items.iter().collect();
        latest.sort_by(|left, right| received(right).cmp(received(left)));
        let newest = newest(&found.items);
        Ok(json!({
            "has_new": new_count != json!(0),
            "new_count": new_count,
            "unread_count": unread_count,
            "folder": folder.as_ref().map_or_else(|| json!("all"), |folder| field(folder, "displayName")),
            "folder_unread_count": folder.as_ref().map(|folder| field(folder, "unreadItemCount")),
            "new_since": bound.text(),
            "latest": latest.into_iter().take(shown).map(brief_message).collect::<Vec<_>>(),
            "latest_message_id": newest.map_or_else(|| bound.anchor_id(), |message| field(message, "id")),
            "latest_received_at": newest.map(|message| field(message, "receivedDateTime")),
            "watermark": bound.watermark(newest),
            "truncated": truncated,
        }))
    }

    pub(super) async fn find_new_messages(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let bound = self.bound(arguments).await?;
        let people = People::from_arguments(arguments);
        let only_new = arguments.flag("only_new");
        let fields = if arguments.flag("include_preview") {
            format!("{SUMMARY_FIELDS},bodyPreview")
        } else {
            SUMMARY_FIELDS.to_owned()
        };
        let found = self
            .search(
                arguments.text("folder"),
                &Search {
                    bound: &bound,
                    people: &people,
                    unread_only: arguments.flag("unread_only"),
                    only_new,
                    fields: &fields,
                    limit: arguments.count("limit"),
                },
            )
            .await?;
        let shown = Shown::from_arguments(arguments);
        let messages: Vec<Value> = found
            .items
            .iter()
            .map(|message| {
                let mut item = format_message(message, shown);
                item.insert("is_new".to_owned(), json!(bound.is_new(message)));
                if !people.is_anyone() {
                    item.insert("matched_by".to_owned(), json!(people.matches(message)));
                }
                Value::Object(item)
            })
            .collect();
        let newest = newest(&found.items);
        Ok(json!({
            "count": messages.len(),
            "new_count": found.items.iter().filter(|message| bound.is_new(message)).count(),
            "unread_count": found.items.iter().filter(|message| is_unread(message)).count(),
            "messages": messages,
            "new_since": bound.text(),
            "order": if only_new && bound.after.is_some() { "oldest_first" } else { "newest_first" },
            "latest_message_id": newest.map_or_else(|| bound.anchor_id(), |message| field(message, "id")),
            "watermark": bound.watermark(newest),
            "truncated": found.has_more,
        }))
    }

    /// The conversation a thread request names, by its id or by a message.
    async fn conversation(&self, arguments: &Arguments, bound: &Bound) -> Result<String, Failure> {
        if let Some(id) = arguments.text("conversation_id") {
            return item_id("conversation_id", id).map(str::to_owned);
        }
        let message_id = arguments.text("message_id");
        let same = message_id.is_none() || message_id == arguments.text("after_message_id");
        let read;
        let reference = match (&bound.anchor, message_id) {
            (Some(anchor), _) if same => anchor,
            (_, Some(message_id)) => {
                read = self.message_reference("message_id", message_id, "").await?;
                &read
            }
            _ => {
                return Err(Failure::Input(
                    "give message_id, conversation_id or after_message_id".to_owned(),
                ));
            }
        };
        reference
            .get("conversationId")
            .and_then(Value::as_str)
            .map(str::to_owned)
            .ok_or_else(|| Failure::NotFound("the message belongs to no conversation".to_owned()))
    }

    pub(super) async fn get_thread_messages(
        &self,
        arguments: &Arguments,
    ) -> Result<Value, Failure> {
        let bound = self.bound(arguments).await?;
        let conversation = self.conversation(arguments, &bound).await?;
        let include_body = arguments.flag("include_body");
        let fields = format!(
            "{SUMMARY_FIELDS},{}",
            if include_body {
                "uniqueBody"
            } else {
                "bodyPreview"
            }
        );
        // Graph refuses to sort by time beside this filter: sorted here.
        let url = self.graph.url(
            &["messages"],
            &[
                ("$top", &PAGE_SIZE.to_string()),
                ("$select", &fields),
                (
                    "$filter",
                    &format!("conversationId eq {}", odata_text(&conversation)),
                ),
            ],
        )?;
        let preferences: &[&str] = if include_body { &[TEXT_BODIES] } else { &[] };
        let mut found = self
            .graph
            .collect(url, preferences, READ, (MAX_SCAN, MAX_SCAN), None)
            .await?;
        found
            .items
            .sort_by(|left, right| received(left).cmp(received(right)));

        let sent_folder = self.sent_folder().await;
        let shown = Shown::from_arguments(arguments);
        let body_limit = arguments.count("max_body_chars");
        let mut new_replies = 0_usize;
        let mut new_count = 0_usize;
        let mut messages = Vec::with_capacity(found.items.len());
        for message in &found.items {
            let is_new = bound.is_new(message);
            let from_me = self.is_from_me(message, sent_folder.as_deref());
            let is_draft = field(message, "isDraft");
            new_count += usize::from(is_new);
            new_replies += usize::from(is_new && !from_me && is_draft != Value::Bool(true));
            if arguments.flag("only_new") && !is_new {
                continue;
            }
            let mut item = format_message(message, shown);
            item.insert("isDraft".to_owned(), is_draft);
            item.insert("from_me".to_owned(), json!(from_me));
            item.insert("is_new".to_owned(), json!(is_new));
            if include_body {
                let content = message
                    .pointer("/uniqueBody/content")
                    .and_then(Value::as_str)
                    .unwrap_or_default();
                let (body, was_cut) = cut(content, body_limit);
                item.insert("body".to_owned(), Value::String(body));
                if was_cut {
                    item.insert("body_truncated".to_owned(), Value::Bool(true));
                }
            }
            messages.push(Value::Object(item));
        }
        // The newest are kept.
        let left_out = messages.len().saturating_sub(arguments.count("limit"));
        messages.drain(..left_out);
        let newest = newest(&found.items);
        Ok(json!({
            "conversation_id": conversation,
            "total_in_thread": found.items.len(),
            "count": messages.len(),
            "messages": messages,
            "new_count": new_count,
            "new_replies_count": new_replies,
            "new_since": bound.text(),
            "latest_message_id": newest.map(|message| field(message, "id")),
            "latest_received_at": newest.map(|message| field(message, "receivedDateTime")),
            "watermark": bound.watermark(newest),
            "truncated": found.has_more || left_out > 0,
        }))
    }

    /// The id of Sent Items. A thread is still useful without it.
    async fn sent_folder(&self) -> Option<String> {
        let url = self
            .graph
            .url(&["mailFolders", "sentitems"], &[("$select", "id")])
            .ok()?;
        let folder = self.graph.get(url, &[], READ).await.ok()?;
        folder.get("id").and_then(Value::as_str).map(str::to_owned)
    }

    fn is_from_me(&self, message: &Value, sent_folder: Option<&str>) -> bool {
        let in_sent = sent_folder.is_some()
            && message.get("parentFolderId").and_then(Value::as_str) == sent_folder;
        in_sent
            || self.graph.mailbox().is_some_and(|mailbox| {
                address_text(message.get("from")).eq_ignore_ascii_case(mailbox)
            })
    }

    pub(super) async fn get_message(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let id = item_id("message_id", arguments.required("message_id")?)?;
        let include_body = arguments.flag("include_body");
        let fields = if include_body {
            format!("{MESSAGE_FIELDS},body")
        } else {
            MESSAGE_FIELDS.to_owned()
        };
        let as_text = include_body && arguments.text("body_format") == Some("text");
        let preferences: &[&str] = if as_text { &[TEXT_BODIES] } else { &[] };
        let url = self.graph.url(&["messages", id], &[("$select", &fields)])?;
        let message = Value::Object(self.graph.get(url, preferences, READ).await?);
        let mut result = Map::new();
        for name in [
            "id",
            "conversationId",
            "subject",
            "receivedDateTime",
            "sentDateTime",
            "isRead",
            "importance",
            "hasAttachments",
        ] {
            result.insert(name.to_owned(), field(&message, name));
        }
        result.insert("from".to_owned(), mail_address(message.get("from")));
        add_recipients(&mut result, &message, arguments.count("max_recipients"));
        if include_body {
            let content = message
                .pointer("/body/content")
                .and_then(Value::as_str)
                .unwrap_or_default();
            let (body, was_cut) = cut(content, arguments.count("max_body_chars"));
            result.insert("body".to_owned(), Value::String(body));
            result.insert(
                "bodyContentType".to_owned(),
                message
                    .pointer("/body/contentType")
                    .cloned()
                    .unwrap_or_else(|| json!("text")),
            );
            if was_cut {
                result.insert("body_truncated".to_owned(), Value::Bool(true));
                result.insert(
                    "body_total_chars".to_owned(),
                    json!(content.chars().count()),
                );
            }
        }
        Ok(Value::Object(result))
    }
}

fn segments(path: &[String]) -> Vec<&str> {
    path.iter().map(String::as_str).collect()
}

pub(super) fn is_all_folders(folder: &str) -> bool {
    let folder = folder.trim();
    folder == "*" || folder.eq_ignore_ascii_case("all")
}

fn too_complex(detail: &str) -> bool {
    detail.contains("InefficientFilter") || detail.contains("too complex")
}
