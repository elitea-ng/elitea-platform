//! What a message looks like to the model, and which messages are new.

use std::collections::BTreeSet;

use chrono::{DateTime, Utc};
use serde_json::{Map, Value, json};

use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::graph::{
    address_text, cut, field, instant_text, mail_address, parse_instant,
};

/// How much of each message an answer shows.
#[derive(Clone, Copy)]
pub(super) struct Shown {
    pub(super) recipients: usize,
    pub(super) preview: usize,
    pub(super) conversation_ids: bool,
}

impl Shown {
    /// `search_messages` declares none of these: it shows the defaults.
    pub(super) fn from_arguments(arguments: &Arguments) -> Self {
        Self {
            recipients: arguments.optional_count("max_recipients").unwrap_or(5),
            preview: arguments.optional_count("preview_chars").unwrap_or(200),
            conversation_ids: arguments.flag("include_ids"),
        }
    }
}

/// `to` and `cc`, capped, with how many more there are.
pub(super) fn add_recipients(item: &mut Map<String, Value>, message: &Value, limit: usize) {
    for (name, source, more) in [
        ("to", "toRecipients", "to_more"),
        ("cc", "ccRecipients", "cc_more"),
    ] {
        let all = recipients(message, source);
        let shown = all
            .iter()
            .take(limit)
            .map(|recipient| mail_address(Some(recipient)))
            .collect();
        item.insert(name.to_owned(), Value::Array(shown));
        if all.len() > limit {
            item.insert(more.to_owned(), json!(all.len() - limit));
        }
    }
}

fn recipients<'a>(message: &'a Value, source: &str) -> &'a [Value] {
    message
        .get(source)
        .and_then(Value::as_array)
        .map_or(&[], Vec::as_slice)
}

pub(super) fn format_message(message: &Value, shown: Shown) -> Map<String, Value> {
    let mut item = Map::new();
    item.insert("id".to_owned(), field(message, "id"));
    if shown.conversation_ids {
        item.insert(
            "conversationId".to_owned(),
            field(message, "conversationId"),
        );
    }
    item.insert("subject".to_owned(), field(message, "subject"));
    item.insert("from".to_owned(), mail_address(message.get("from")));
    add_recipients(&mut item, message, shown.recipients);
    for name in ["receivedDateTime", "isRead"] {
        item.insert(name.to_owned(), field(message, name));
    }
    if message.get("hasAttachments").is_some() {
        item.insert(
            "hasAttachments".to_owned(),
            field(message, "hasAttachments"),
        );
    }
    if let Some(preview) = message.get("bodyPreview") {
        let (preview, _) = cut(preview.as_str().unwrap_or_default(), shown.preview);
        item.insert("bodyPreview".to_owned(), Value::String(preview));
    }
    item
}

pub(super) fn brief_message(message: &Value) -> Value {
    json!({
        "id": field(message, "id"),
        "subject": field(message, "subject"),
        "from": mail_address(message.get("from")),
        "receivedDateTime": field(message, "receivedDateTime"),
        "isRead": field(message, "isRead"),
    })
}

pub(super) fn is_unread(message: &Value) -> bool {
    message.get("isRead") == Some(&Value::Bool(false))
}

/// Graph writes UTC times in one form, so their texts sort by time.
pub(super) fn received(message: &Value) -> &str {
    message
        .get("receivedDateTime")
        .and_then(Value::as_str)
        .unwrap_or_default()
}

pub(super) fn newest(messages: &[Value]) -> Option<&Value> {
    messages.iter().max_by_key(|message| received(message))
}

/// The point after which a message counts as new.
pub(super) struct Bound {
    /// `None`: there is no point, and new means unread.
    pub(super) after: Option<DateTime<Utc>>,
    /// The messages at the very time count too (the point is a message).
    pub(super) inclusive: bool,
    /// The message the point was taken from, under each of its ids.
    pub(super) not_new: Vec<String>,
    /// That message.
    pub(super) anchor: Option<Map<String, Value>>,
}

impl Bound {
    pub(super) fn is_new(&self, message: &Value) -> bool {
        let Some(after) = self.after else {
            return is_unread(message);
        };
        let excluded = message
            .get("id")
            .and_then(Value::as_str)
            .is_some_and(|id| self.not_new.iter().any(|known| known == id));
        let Ok(time) = parse_instant(received(message)) else {
            return false;
        };
        !excluded && (time > after || (self.inclusive && time == after))
    }

    pub(super) fn text(&self) -> Option<String> {
        self.after.map(instant_text)
    }

    /// The newest time seen, never older than the point itself.
    pub(super) fn watermark(&self, newest: Option<&Value>) -> Option<String> {
        newest
            .and_then(|message| parse_instant(received(message)).ok())
            .max(self.after)
            .map(instant_text)
    }

    pub(super) fn anchor_id(&self) -> Value {
        self.anchor
            .as_ref()
            .and_then(|anchor| anchor.get("id").cloned())
            .unwrap_or(Value::Null)
    }
}

/// The people a search asks for.
pub(super) struct People {
    pub(super) senders: BTreeSet<String>,
    pub(super) recipients: BTreeSet<String>,
}

impl People {
    pub(super) fn from_arguments(arguments: &Arguments) -> Self {
        let addresses = |name: &str| {
            arguments
                .list(name)
                .into_iter()
                .map(str::to_lowercase)
                .collect()
        };
        Self {
            senders: addresses("senders"),
            recipients: addresses("recipients"),
        }
    }

    pub(super) fn is_anyone(&self) -> bool {
        self.senders.is_empty() && self.recipients.is_empty()
    }

    /// Why a message matches: `from:…`, `to:…`, `cc:…`.
    pub(super) fn matches(&self, message: &Value) -> Vec<String> {
        let mut reasons = Vec::new();
        let sender = address_text(message.get("from")).to_lowercase();
        if self.senders.contains(&sender) {
            reasons.push(format!("from:{sender}"));
        }
        for (source, label) in [("toRecipients", "to"), ("ccRecipients", "cc")] {
            for recipient in recipients(message, source) {
                let address = address_text(Some(recipient)).to_lowercase();
                if self.recipients.contains(&address) {
                    reasons.push(format!("{label}:{address}"));
                }
            }
        }
        reasons
    }
}
