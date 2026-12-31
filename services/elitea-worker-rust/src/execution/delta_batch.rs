//! Gathering the text deltas of a model turn into fewer output frames (#4841).
//!
//! A model streams its answer in small deltas, often a few characters each.
//! One output frame per delta costs one spool write, one wire round trip and
//! one Main write each, which is the load that limits how many runs one worker
//! can serve (ADR-0074). The batcher holds deltas of one kind of text, of one
//! message, and sends them as one frame after a short time or a size limit.
//!
//! The rules that keep this safe:
//!
//! - The FIRST delta of a stretch goes out at once, so the first token of an
//!   answer is never delayed; batching starts with the second. A stretch ends
//!   at any frame that is not a delta, and at a change of kind or message.
//! - Only a plain text delta is gathered: `agent_llm_chunk`, no references, no
//!   question id, exactly one of an answer text or a thinking text, and a
//!   metadata object that holds nothing but the id of the model event. A delta
//!   that carries anything else (the hierarchy of a nested agent, a fan-out
//!   member, a result reference) is sent as it is and ends the stretch.
//! - Two deltas are joined only when their message, stream, event name, parent
//!   message, agent name, generation and kind are equal (and, for thinking
//!   text, the event id the reader keys its step by). Text is joined by
//!   parsing each JSON string and encoding the joined text again, so a delta is
//!   never split and the bytes of the text are exactly the bytes streamed.
//! - A frame never exceeds the byte limit unless a single delta already does;
//!   such a delta goes out alone, unchanged, and a held batch goes out first.
//! - Whatever is not a delta flushes the held text first (the publisher calls
//!   [`DeltaBatcher::take_held`] before it binds any other frame), so no frame
//!   overtakes text that was streamed before it.

use std::sync::OnceLock;
use std::time::Duration;

use serde_json::Value;
use tokio::time::Instant;

use crate::protocol::elitea::runtime::v1::NodeEventV1;

static CONFIGURED: OnceLock<DeltaBatching> = OnceLock::new();

/// The two settings: how long a batch is held and how much text it holds.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct DeltaBatching {
    flush_after: Duration,
    flush_bytes: usize,
}

impl DeltaBatching {
    /// One frame per delta.
    pub(crate) const OFF: Self = Self {
        flush_after: Duration::ZERO,
        flush_bytes: 0,
    };

    /// `millis` of 0 turns batching off.
    pub(crate) const fn new(millis: u64, bytes: usize) -> Self {
        if millis == 0 {
            return Self::OFF;
        }
        Self {
            flush_after: Duration::from_millis(millis),
            flush_bytes: bytes,
        }
    }

    /// The process-wide setting every publisher bound afterwards starts with.
    /// Set once at start-up; a later call changes nothing.
    pub(crate) fn configure(self) {
        let _ = CONFIGURED.set(self);
    }

    /// The configured setting; one frame per delta until the worker sets one.
    pub(crate) fn configured() -> Self {
        CONFIGURED.get().copied().unwrap_or(Self::OFF)
    }

    pub(crate) const fn enabled(self) -> bool {
        !self.flush_after.is_zero()
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum TextKind {
    Answer,
    Thinking,
}

/// What two deltas must share to be joined.
#[derive(Clone, Debug, Eq, PartialEq)]
struct JoinKey {
    kind: TextKind,
    message_id: Option<String>,
    stream_id: Option<String>,
    sio_event: Option<String>,
    parent_message_id: Option<String>,
    agent_name: Option<String>,
    execution_generation: Option<String>,
    /// The id the metadata carries; part of the key for thinking text only.
    thinking_run_id: Option<String>,
}

/// A delta that may be gathered, with its text decoded.
pub(crate) struct PlainDelta {
    key: JoinKey,
    text: String,
    /// The bytes the text takes in the frame (JSON-escaped, no quotes).
    escaped_bytes: usize,
}

impl PlainDelta {
    /// `None` for anything that is not a plain text delta.
    pub(crate) fn parse(event: &NodeEventV1) -> Option<Self> {
        if event.r#type != "agent_llm_chunk"
            || event.references != b"[]"
            || event.question_id.is_some()
        {
            return None;
        }
        let metadata: Value = serde_json::from_slice(&event.response_metadata).ok()?;
        let object = metadata.as_object()?;
        if object.len() != 1 {
            return None;
        }
        let run_id = object.get("tool_run_id")?.as_str()?;
        let content: Value = serde_json::from_slice(&event.content).ok()?;
        let (kind, text) = match (content, event.thinking.as_deref()) {
            (Value::String(text), None) if !text.is_empty() => (TextKind::Answer, text),
            (Value::Null, Some(text)) if !text.is_empty() => (TextKind::Thinking, text.to_owned()),
            _ => return None,
        };
        let escaped_bytes = escaped_len(&text);
        Some(Self {
            key: JoinKey {
                kind,
                message_id: event.message_id.clone(),
                stream_id: event.stream_id.clone(),
                sio_event: event.sio_event.clone(),
                parent_message_id: event.parent_message_id.clone(),
                agent_name: event.agent_name.clone(),
                execution_generation: event.execution_generation.clone(),
                thinking_run_id: (kind == TextKind::Thinking).then(|| run_id.to_owned()),
            },
            text,
            escaped_bytes,
        })
    }
}

fn escaped_len(text: &str) -> usize {
    serde_json::to_vec(text).map_or(usize::MAX, |encoded| encoded.len().saturating_sub(2))
}

/// One frame ready to be bound: the event, and when its first delta happened.
pub(crate) struct Outgoing {
    pub(crate) event: NodeEventV1,
    pub(crate) occurred_at_unix_millis: i64,
    /// The text bytes the frame carries, for the batch-size metric.
    pub(crate) text_bytes: usize,
}

struct Held {
    first: NodeEventV1,
    key: JoinKey,
    text: String,
    escaped_bytes: usize,
    joined: usize,
    occurred_at_unix_millis: i64,
    deadline: Instant,
}

impl Held {
    fn into_outgoing(self) -> Result<Outgoing, serde_json::Error> {
        let text_bytes = self.escaped_bytes;
        let mut event = self.first;
        if self.joined > 1 {
            // The event of one delta is sent exactly as it was projected; a
            // joined one is that event with the joined text.
            let encoded = serde_json::to_vec(&self.text)?;
            match self.key.kind {
                TextKind::Answer => event.content = encoded,
                TextKind::Thinking => event.thinking = Some(self.text),
            }
        }
        Ok(Outgoing {
            event,
            occurred_at_unix_millis: self.occurred_at_unix_millis,
            text_bytes,
        })
    }
}

/// What the publisher does with one offered delta.
pub(crate) enum Offer {
    /// The delta joined the held batch or became it; nothing goes out.
    Held,
    /// Send `flush` (a batch that was held), then `immediate`. The delta, when
    /// it is not `immediate`, is held after the flush.
    Send {
        flush: Option<Box<Outgoing>>,
        immediate: Option<Box<Outgoing>>,
    },
}

/// The held batch and whether a stretch of deltas is open.
pub(crate) struct DeltaBatcher {
    config: DeltaBatching,
    held: Option<Held>,
    stretch_open: bool,
}

impl DeltaBatcher {
    pub(crate) const fn new(config: DeltaBatching) -> Self {
        Self {
            config,
            held: None,
            stretch_open: false,
        }
    }

    pub(crate) const fn enabled(&self) -> bool {
        self.config.enabled()
    }

    /// When the held batch is due, if one is held.
    pub(crate) fn deadline(&self) -> Option<Instant> {
        self.held.as_ref().map(|held| held.deadline)
    }

    pub(crate) const fn has_held(&self) -> bool {
        self.held.is_some()
    }

    /// Take the held batch for sending, ready to bind, and keep the stretch
    /// open: more text of the same kind may follow it.
    pub(crate) fn take_held(&mut self) -> Option<Outgoing> {
        self.held.take()?.into_outgoing().ok()
    }

    fn take_held_boxed(&mut self) -> Option<Box<Outgoing>> {
        self.take_held().map(Box::new)
    }

    /// Drop the held text and end the stretch. Used when Main rejected a frame
    /// (a stop or a deadline): the run is over, and text that would follow the
    /// rejected frame can never be published.
    pub(crate) fn discard(&mut self) {
        self.held = None;
        self.stretch_open = false;
    }

    /// A frame that is not a delta is about to be sent: the stretch ends.
    pub(crate) fn end_stretch(&mut self) {
        self.stretch_open = false;
    }

    /// Put a delta back that was taken for sending and not sent because a
    /// frame before it failed: it is held and due at once.
    pub(crate) fn restore(&mut self, outgoing: Outgoing, now: Instant) {
        let Some(delta) = PlainDelta::parse(&outgoing.event) else {
            return;
        };
        self.held = Some(Held {
            first: outgoing.event,
            key: delta.key,
            text: delta.text,
            escaped_bytes: delta.escaped_bytes,
            joined: 1,
            occurred_at_unix_millis: outgoing.occurred_at_unix_millis,
            deadline: now,
        });
    }

    /// Offer one delta (`event`, parsed as `delta`) at `now`.
    pub(crate) fn offer(
        &mut self,
        event: NodeEventV1,
        delta: PlainDelta,
        occurred_at_unix_millis: i64,
        now: Instant,
    ) -> Offer {
        let limit = self.config.flush_bytes;
        if let Some(held) = self.held.as_mut()
            && held.key == delta.key
            && held.escaped_bytes.saturating_add(delta.escaped_bytes) <= limit
        {
            held.text.push_str(&delta.text);
            held.escaped_bytes += delta.escaped_bytes;
            held.joined += 1;
            if held.escaped_bytes >= limit {
                return Offer::Send {
                    flush: self.take_held_boxed(),
                    immediate: None,
                };
            }
            return Offer::Held;
        }
        // The held batch (a different message or kind, or one this delta would
        // overfill) goes out first. A change of key opens a new stretch.
        let same_key = self.held.as_ref().is_none_or(|held| held.key == delta.key);
        let flush = self.take_held_boxed();
        if !same_key {
            self.stretch_open = false;
        }
        let outgoing = Outgoing {
            text_bytes: delta.escaped_bytes,
            event,
            occurred_at_unix_millis,
        };
        if !self.stretch_open || delta.escaped_bytes >= limit {
            // The first delta of a stretch, or one that fills a frame alone.
            self.stretch_open = true;
            return Offer::Send {
                flush,
                immediate: Some(Box::new(outgoing)),
            };
        }
        self.held = Some(Held {
            first: outgoing.event,
            key: delta.key,
            text: delta.text,
            escaped_bytes: delta.escaped_bytes,
            joined: 1,
            occurred_at_unix_millis,
            deadline: now + self.config.flush_after,
        });
        match flush {
            Some(flush) => Offer::Send {
                flush: Some(flush),
                immediate: None,
            },
            None => Offer::Held,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const CONFIG: DeltaBatching = DeltaBatching::new(100, 4096);

    fn chunk(message: &str, text: &str) -> NodeEventV1 {
        NodeEventV1 {
            r#type: "agent_llm_chunk".to_owned(),
            stream_id: Some("stream".to_owned()),
            message_id: Some(message.to_owned()),
            content: serde_json::to_vec(&Value::String(text.to_owned())).expect("json"),
            response_metadata: br#"{"tool_run_id":"e1"}"#.to_vec(),
            references: b"[]".to_vec(),
            ..NodeEventV1::default()
        }
    }

    fn thought(message: &str, text: &str, run: &str) -> NodeEventV1 {
        NodeEventV1 {
            content: b"null".to_vec(),
            thinking: Some(text.to_owned()),
            response_metadata: format!(r#"{{"tool_run_id":"{run}"}}"#).into_bytes(),
            ..chunk(message, "")
        }
    }

    fn offer(batcher: &mut DeltaBatcher, event: NodeEventV1, now: Instant) -> Offer {
        let delta = PlainDelta::parse(&event).expect("plain delta");
        batcher.offer(event, delta, 1, now)
    }

    fn text_of(outgoing: &Outgoing) -> String {
        match &outgoing.event.thinking {
            Some(text) => text.clone(),
            None => serde_json::from_slice::<String>(&outgoing.event.content).expect("string"),
        }
    }

    #[test]
    fn the_first_delta_goes_out_at_once_and_the_rest_are_held_and_joined() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(CONFIG);
        let Offer::Send { flush, immediate } = offer(&mut batcher, chunk("m", "He"), now) else {
            panic!("the first delta goes out");
        };
        assert!(flush.is_none());
        assert_eq!(text_of(&immediate.expect("immediate")), "He");
        assert!(matches!(
            offer(&mut batcher, chunk("m", "llo"), now),
            Offer::Held
        ));
        assert!(matches!(
            offer(&mut batcher, chunk("m", " wörld"), now),
            Offer::Held
        ));
        let held = batcher.take_held().expect("held");
        assert_eq!(text_of(&held), "llo wörld");
        assert_eq!(held.occurred_at_unix_millis, 1);
        assert!(batcher.take_held().is_none());
    }

    #[test]
    fn a_single_held_delta_is_sent_exactly_as_it_was_projected() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(CONFIG);
        let _ = offer(&mut batcher, chunk("m", "a"), now);
        let original = chunk("m", "quote \" and \\ and \n");
        let _ = offer(&mut batcher, original.clone(), now);
        assert_eq!(batcher.take_held().expect("held").event, original);
    }

    #[test]
    fn joined_text_is_the_streamed_text_whatever_it_holds() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(CONFIG);
        let _ = offer(&mut batcher, chunk("m", "first"), now);
        let parts = ["\"q\"", "\\", "\u{1}\n\t", "é", "日本語", "🙂", "<&>"];
        for part in parts {
            assert!(matches!(
                offer(&mut batcher, chunk("m", part), now),
                Offer::Held
            ));
        }
        assert_eq!(text_of(&batcher.take_held().expect("held")), parts.concat());
    }

    #[test]
    fn a_change_of_message_kind_or_thinking_step_flushes_and_opens_a_new_stretch() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(CONFIG);
        let _ = offer(&mut batcher, chunk("m", "a"), now);
        let _ = offer(&mut batcher, chunk("m", "b"), now);
        // Another message: the held text goes first, the new delta at once.
        let Offer::Send { flush, immediate } = offer(&mut batcher, chunk("n", "c"), now) else {
            panic!("send");
        };
        assert_eq!(text_of(&flush.expect("flush")), "b");
        assert_eq!(text_of(&immediate.expect("immediate")), "c");
        // Thinking after answer text of the same message.
        let _ = offer(&mut batcher, chunk("n", "d"), now);
        let Offer::Send { flush, immediate } = offer(&mut batcher, thought("n", "t1", "r1"), now)
        else {
            panic!("send");
        };
        assert_eq!(text_of(&flush.expect("flush")), "d");
        assert_eq!(text_of(&immediate.expect("immediate")), "t1");
        // The same kind with another thinking step is another key.
        let _ = offer(&mut batcher, thought("n", "t2", "r1"), now);
        let Offer::Send { flush, immediate } = offer(&mut batcher, thought("n", "t3", "r2"), now)
        else {
            panic!("send");
        };
        assert_eq!(text_of(&flush.expect("flush")), "t2");
        assert_eq!(text_of(&immediate.expect("immediate")), "t3");
    }

    #[test]
    fn a_batch_that_would_pass_the_limit_goes_out_before_the_delta_is_held() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(DeltaBatching::new(100, 512));
        let _ = offer(&mut batcher, chunk("m", "x"), now);
        let big = "y".repeat(300);
        let _ = offer(&mut batcher, chunk("m", &big), now);
        let Offer::Send { flush, immediate } = offer(&mut batcher, chunk("m", &big), now) else {
            panic!("send");
        };
        assert_eq!(text_of(&flush.expect("flush")), big);
        assert!(immediate.is_none());
        assert_eq!(text_of(&batcher.take_held().expect("held")), big);
    }

    #[test]
    fn a_delta_larger_than_the_limit_goes_out_alone_after_the_held_batch() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(DeltaBatching::new(100, 512));
        let _ = offer(&mut batcher, chunk("m", "x"), now);
        let _ = offer(&mut batcher, chunk("m", "held"), now);
        let huge = "z".repeat(5000);
        let Offer::Send { flush, immediate } = offer(&mut batcher, chunk("m", &huge), now) else {
            panic!("send");
        };
        assert_eq!(text_of(&flush.expect("flush")), "held");
        let immediate = immediate.expect("immediate");
        assert_eq!(immediate.event, chunk("m", &huge));
        assert!(batcher.take_held().is_none());
    }

    #[test]
    fn a_full_batch_goes_out_without_waiting_for_its_time() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(DeltaBatching::new(100, 512));
        let _ = offer(&mut batcher, chunk("m", "x"), now);
        let _ = offer(&mut batcher, chunk("m", &"a".repeat(256)), now);
        let Offer::Send { flush, immediate } =
            offer(&mut batcher, chunk("m", &"b".repeat(256)), now)
        else {
            panic!("a full batch is sent");
        };
        assert_eq!(text_of(&flush.expect("flush")).len(), 512);
        assert!(immediate.is_none());
        assert!(batcher.deadline().is_none());
    }

    #[test]
    fn anything_but_plain_text_is_not_a_delta() {
        let mut nested = chunk("m", "a");
        nested.response_metadata = br#"{"tool_run_id":"e1","parent_agent_call_id":"c"}"#.to_vec();
        assert!(PlainDelta::parse(&nested).is_none());
        let mut referenced = chunk("m", "a");
        referenced.references = br#"[{"a":1}]"#.to_vec();
        assert!(PlainDelta::parse(&referenced).is_none());
        let mut asked = chunk("m", "a");
        asked.question_id = Some("q".to_owned());
        assert!(PlainDelta::parse(&asked).is_none());
        let mut both = chunk("m", "a");
        both.thinking = Some("t".to_owned());
        assert!(PlainDelta::parse(&both).is_none());
        let mut other = chunk("m", "a");
        other.r#type = "agent_llm_end".to_owned();
        assert!(PlainDelta::parse(&other).is_none());
        assert!(PlainDelta::parse(&chunk("m", "")).is_none());
        let mut not_text = chunk("m", "a");
        not_text.content = b"{\"x\":1}".to_vec();
        assert!(PlainDelta::parse(&not_text).is_none());
    }

    #[test]
    fn hierarchy_fields_keep_deltas_apart() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(CONFIG);
        let _ = offer(&mut batcher, chunk("m", "a"), now);
        let _ = offer(&mut batcher, chunk("m", "b"), now);
        let mut child = chunk("m", "c");
        child.agent_name = Some("child".to_owned());
        let Offer::Send { flush, immediate } = offer(&mut batcher, child, now) else {
            panic!("send");
        };
        assert_eq!(text_of(&flush.expect("flush")), "b");
        assert_eq!(text_of(&immediate.expect("immediate")), "c");
    }

    #[test]
    fn the_deadline_is_the_time_of_the_first_held_delta_plus_the_window() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(CONFIG);
        let _ = offer(&mut batcher, chunk("m", "a"), now);
        assert!(batcher.deadline().is_none());
        let later = now + Duration::from_millis(30);
        let _ = offer(&mut batcher, chunk("m", "b"), later);
        let _ = offer(
            &mut batcher,
            chunk("m", "c"),
            later + Duration::from_millis(50),
        );
        assert_eq!(batcher.deadline(), Some(later + Duration::from_millis(100)));
    }

    #[test]
    fn a_frame_that_is_not_a_delta_ends_the_stretch() {
        let now = Instant::now();
        let mut batcher = DeltaBatcher::new(CONFIG);
        let _ = offer(&mut batcher, chunk("m", "a"), now);
        let _ = offer(&mut batcher, chunk("m", "b"), now);
        let _ = batcher.take_held();
        batcher.end_stretch();
        let Offer::Send { immediate, .. } = offer(&mut batcher, chunk("m", "c"), now) else {
            panic!("the first delta after a tool call goes out");
        };
        assert!(immediate.is_some());
    }

    #[test]
    fn a_disabled_batcher_is_off_and_the_default_is_off() {
        assert!(!DeltaBatching::OFF.enabled());
        assert!(!DeltaBatching::new(0, 4096).enabled());
        assert!(DeltaBatching::new(10, 512).enabled());
    }
}
