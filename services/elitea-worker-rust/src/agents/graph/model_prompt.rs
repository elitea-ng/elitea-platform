//! The model-prompt boundary of a stored pipeline (ADR-0058 E1.16 #2564,
//! option B).
//!
//! A pipeline's `input` is what the person typed, byte for byte: an HTTP
//! Request, code, database, tool, router or printer node reads it unchanged.
//! The envelope rule applies where text is embedded into a model prompt, and
//! only here: every prompt a pipeline sends to a model (an LLM node, a
//! Decision node, an Agent node's task and variables) is built from
//! [`ModelText`] and [`ModelContent`], whose only constructors are in this
//! module. Each one ends in one of two forms:
//!
//! * **plain text of the turn**, which went through
//!   [`elitea_agent_runtime::untrusted::neutralize`]: the person's own text,
//!   the pipeline author's template text and the model's own earlier turns.
//!   A marker in it reaches the model as `&lt;untrusted`, so it can never
//!   open or close an envelope;
//! * **an envelope the worker wrote**: a state value that a node produced
//!   ([`PipelineSource`], a closed set), with `provenance="tool"` and
//!   `record` = [`state_record`] of its state key, or a block the worker
//!   itself wrote earlier (an attachment of the turn, another participant's
//!   message in the reader's context view).
//!
//! Which form a state value takes is decided by [`PromptOrigins`]: from the
//! pipeline definition (which node kinds write which key), never from the
//! text. A key only the person writes (`input`, `messages`, a HITL `edit`
//! key) is the person's; every key a node writes, and every other key, is
//! untrusted data.
//!
//! A structural test (`model_prompt_boundary_tests.rs`) fails when a file of
//! this directory reaches a model without these types.

use std::collections::{BTreeMap, BTreeSet};

use adk_rust::graph::State;
use adk_rust::{Content, Part};
use elitea_agent_runtime::untrusted::{
    EnvelopeHeader, MessageAuthorKind, Provenance, ProvenanceFields, neutralize, write_envelope,
};
use ring::digest;
use serde::Serialize;
use serde_json::{Map, Value, json};

use super::llm::LlmExecutionError;
use super::yaml::valid_output_key;

/// The attachment blocks of the turn that started the run, beside its typed
/// text: `{"text": <typed>, "parts": [<block>, ...]}`. Only the worker writes
/// it (a reserved key no node may declare); a model prompt that embeds the
/// typed text gets these blocks after it, as the worker wrote them.
pub(crate) const TURN_ATTACHMENTS_STATE_KEY: &str = "__elitea_turn_attachments_v1";

/// Where a saved child pipeline's `input` and `messages` came from: absent or
/// `null` when they are the person's turn; otherwise the [`PipelineSource`]
/// name of the parent's mapping. Only the worker writes it.
pub(crate) const INPUT_ORIGIN_STATE_KEY: &str = "__elitea_input_origin_v1";

/// The bound on one rendered input, before envelope overhead (as before).
pub(super) const MAX_RENDERED_INPUT_BYTES: usize = 64 * 1024;
/// The most messages one mapped list may hold.
const MAX_MESSAGES: usize = 64 * 16;
/// The most blocks one message may hold.
const MAX_MESSAGE_BLOCKS: usize = 64 * 4;
/// The longest record id, in bytes (the envelope's `record` rule).
const MAX_RECORD_BYTES: usize = 128;
/// The prefix of every state record id.
const RECORD_PREFIX: &str = "state:";
/// The prefix of a hashed state record id, after [`RECORD_PREFIX`].
const HASHED_RECORD_PREFIX: &str = "sha256:";

/// The node kind whose output a state value is: the closed set of `source`
/// values the pipeline writes in an envelope (`pipeline:<kind>`).
#[derive(Clone, Copy, Debug, Eq, Ord, PartialEq, PartialOrd)]
pub(crate) enum PipelineSource {
    /// An HTTP Request node's response.
    Http,
    /// A code node's result.
    Code,
    /// A toolkit or MCP node's tool result.
    Toolkit,
    /// A database node's rows.
    Db,
    /// An LLM node's answer (a model can repeat what it read).
    Llm,
    /// An Agent node's answer or its child's outputs.
    Agent,
    /// A state modifier's rendered value.
    StateModifier,
    /// A Map node's collected results.
    Map,
    /// A fixed Parallel node's collected results.
    Parallel,
    /// A `split_out` node's items.
    SplitOut,
    /// An `aggregate` node's result.
    Aggregate,
    /// A key several kinds write, a run variable, a default or a key whose
    /// writer the pipeline does not declare.
    State,
    /// The reader's context view rendered into a template.
    ChatHistory,
    /// A saved child pipeline's `input`, mapped by its parent from data.
    Task,
}

impl PipelineSource {
    /// Every source, in declaration order.
    pub(crate) const ALL: [Self; 14] = [
        Self::Http,
        Self::Code,
        Self::Toolkit,
        Self::Db,
        Self::Llm,
        Self::Agent,
        Self::StateModifier,
        Self::Map,
        Self::Parallel,
        Self::SplitOut,
        Self::Aggregate,
        Self::State,
        Self::ChatHistory,
        Self::Task,
    ];

    /// The envelope's `source` value.
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::Http => "pipeline:http",
            Self::Code => "pipeline:code",
            Self::Toolkit => "pipeline:toolkit",
            Self::Db => "pipeline:db",
            Self::Llm => "pipeline:llm",
            Self::Agent => "pipeline:agent",
            Self::StateModifier => "pipeline:state_modifier",
            Self::Map => "pipeline:map",
            Self::Parallel => "pipeline:parallel",
            Self::SplitOut => "pipeline:split_out",
            Self::Aggregate => "pipeline:aggregate",
            Self::State => "pipeline:state",
            Self::ChatHistory => "pipeline:chat_history",
            Self::Task => "pipeline:task",
        }
    }

    /// The source a `source` value names.
    pub(crate) fn from_name(name: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|source| source.as_str() == name)
    }

    /// The envelope's provenance kind: a node output is a tool result; the
    /// context view holds other participants' messages.
    const fn provenance(self) -> Provenance {
        match self {
            Self::ChatHistory => Provenance::Message,
            _ => Provenance::Tool,
        }
    }
}

/// How a state value reaches a model prompt.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum PromptOrigin {
    /// The person's own text: plain text of the turn, neutralised.
    Person,
    /// Data a node produced (or whose writer is not known): an envelope.
    Untrusted(PipelineSource),
}

/// Which node kinds write which state keys of one pipeline definition: the
/// only input to [`PromptOrigin`], so the decision never reads the text.
#[derive(Clone, Debug, Default)]
pub(crate) struct PromptOrigins {
    writers: BTreeMap<String, BTreeSet<PipelineSource>>,
    edit_keys: BTreeSet<String>,
}

impl PromptOrigins {
    /// A node of kind `source` writes `key`.
    pub(crate) fn add_writer(&mut self, key: &str, source: PipelineSource) {
        self.writers
            .entry(key.to_owned())
            .or_default()
            .insert(source);
    }

    /// A HITL node writes the person's `edit` value into `key`.
    pub(crate) fn add_edit_key(&mut self, key: &str) {
        self.edit_keys.insert(key.to_owned());
    }

    /// How the value of `key` reaches a model prompt.
    ///
    /// `input` and `messages` (the turn, a resumed text, a Printer or tool
    /// pause answer) and a HITL `edit` key are the person's while no node
    /// writes them; in a saved child pipeline, `input` and `messages` are
    /// what its parent mapped ([`INPUT_ORIGIN_STATE_KEY`]). Every other key
    /// is untrusted: named after its writer when one node kind writes it.
    pub(crate) fn origin(&self, key: &str, state: &State) -> PromptOrigin {
        let writers = self.writers.get(key).filter(|writers| !writers.is_empty());
        if key == "chat_history" && writers.is_none() {
            return PromptOrigin::Untrusted(PipelineSource::ChatHistory);
        }
        let turn_key = matches!(key, "input" | "messages");
        if writers.is_none() && (turn_key || self.edit_keys.contains(key)) {
            if turn_key && let Some(source) = inherited_input_origin(state) {
                return PromptOrigin::Untrusted(source);
            }
            return PromptOrigin::Person;
        }
        match writers {
            Some(writers) if writers.len() == 1 => {
                PromptOrigin::Untrusted(writers.first().copied().unwrap_or(PipelineSource::State))
            }
            _ => PromptOrigin::Untrusted(PipelineSource::State),
        }
    }

    /// Whether a message list under `key` holds turns: user entries are the
    /// person's, model entries the model's own. `messages` does while only
    /// model nodes (LLM, Agent) add to it; the context view always does.
    fn holds_turns(&self, key: &str, state: &State) -> bool {
        match key {
            // The reader's context view, as the worker seeded it: a list a
            // node rewrote is that node's data.
            "chat_history" => self.writers.get(key).is_none_or(BTreeSet::is_empty),
            "messages" => {
                inherited_input_origin(state).is_none()
                    && self.writers.get(key).is_none_or(|writers| {
                        writers.iter().all(|writer| {
                            matches!(writer, PipelineSource::Llm | PipelineSource::Agent)
                        })
                    })
            }
            _ => self.origin(key, state) == PromptOrigin::Person,
        }
    }
}

/// The origin a parent gave a saved child pipeline's `input`, if any. A value
/// that is not a known source name is the generic one: never the person.
fn inherited_input_origin(state: &State) -> Option<PipelineSource> {
    match state.get(INPUT_ORIGIN_STATE_KEY) {
        None | Some(Value::Null) => None,
        Some(Value::String(name)) => {
            Some(PipelineSource::from_name(name).unwrap_or(PipelineSource::State))
        }
        Some(_) => Some(PipelineSource::State),
    }
}

/// The state value for [`INPUT_ORIGIN_STATE_KEY`] of a child whose `input`
/// has `origin`.
pub(crate) fn input_origin_value(origin: PromptOrigin) -> Value {
    match origin {
        PromptOrigin::Person => Value::Null,
        PromptOrigin::Untrusted(source) => Value::String(source.as_str().to_owned()),
    }
}

/// The injective `record` id of a state key: `state:` and the key when it is
/// 1 to 122 bytes of ASCII letters, digits, `_`, `-` and `.` (no `:`), else
/// `state:sha256:` and the first 16 hex characters of its SHA-256. Two keys
/// never share an id unless the SHA-256 prefixes collide.
pub(crate) fn state_record(key: &str) -> String {
    let plain = !key.is_empty()
        && key.len() + RECORD_PREFIX.len() <= MAX_RECORD_BYTES
        && key
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'-' | b'.'));
    if plain {
        return format!("{RECORD_PREFIX}{key}");
    }
    let hash = digest::digest(&digest::SHA256, key.as_bytes());
    let mut record = String::with_capacity(RECORD_PREFIX.len() + HASHED_RECORD_PREFIX.len() + 16);
    record.push_str(RECORD_PREFIX);
    record.push_str(HASHED_RECORD_PREFIX);
    for byte in &hash.as_ref()[..8] {
        use std::fmt::Write as _;
        let _ = write!(record, "{byte:02x}");
    }
    record
}

/// `text` from the state key `key` in its envelope.
fn state_envelope(source: PipelineSource, key: &str, text: &str) -> String {
    let record = state_record(key);
    write_envelope(
        &EnvelopeHeader {
            source: source.as_str(),
            author: None,
            fields: ProvenanceFields {
                provenance: Some(source.provenance()),
                record: Some(&record),
                author_is_actor: false,
                step: None,
            },
        },
        text,
    )
}

/// Text bound for a model request. Every byte is either neutralised plain
/// text or an envelope (or attachment block) the worker wrote: no marker of
/// the content can open or close an envelope.
#[derive(Clone, Debug, Default, Eq, PartialEq, Serialize)]
#[serde(transparent)]
pub(crate) struct ModelText(String);

impl ModelText {
    /// Plain text of the turn: the person's own text, the pipeline author's
    /// text or the model's own words, neutralised.
    pub(crate) fn plain(text: &str) -> Self {
        Self(neutralize(text).into_owned())
    }

    /// A value the pipeline author wrote (a `fixed` mapping): a string as it
    /// is, anything else as JSON, neutralised.
    pub(crate) fn author(value: &Value) -> Result<Self, LlmExecutionError> {
        Ok(Self::plain(&value_text(value)?))
    }

    pub(crate) fn as_str(&self) -> &str {
        &self.0
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    /// The text, to hand to the child agent of an Agent node.
    pub(crate) fn into_string(self) -> String {
        self.0
    }
}

/// One content of a model request whose text parts are [`ModelText`].
#[derive(Clone, Debug, Serialize)]
#[serde(transparent)]
pub(crate) struct ModelContent(Content);

impl ModelContent {
    /// A content of one text.
    pub(crate) fn text(role: &str, text: ModelText) -> Self {
        Self(Content::new(role).with_text(text.0))
    }

    fn texts(role: &str, texts: Vec<ModelText>) -> Self {
        Self(texts.into_iter().fold(Content::new(role), |content, text| {
            content.with_text(text.0)
        }))
    }

    /// A content from a checkpoint this run saved before this release
    /// (before the boundary), with every text part neutralised; other parts
    /// (a function call or response) are kept.
    pub(crate) fn neutralized(mut content: Content) -> Self {
        for part in &mut content.parts {
            if let Part::Text { text } = part
                && let std::borrow::Cow::Owned(neutral) = neutralize(text)
            {
                *text = neutral;
            }
        }
        Self(content)
    }

    /// A content the worker built at this boundary and saved in a checkpoint
    /// of this run, read back unchanged: an LLM node's tool-confirmation
    /// replay transcript (worker-owned, digest-bound state no node can
    /// write). Only `llm.rs` restores contents; the boundary test counts it.
    pub(crate) fn restored(content: Content) -> Self {
        Self(content)
    }

    pub(crate) fn role(&self) -> &str {
        &self.0.role
    }

    pub(crate) fn content(&self) -> &Content {
        &self.0
    }

    /// The content for the model request.
    pub(crate) fn into_content(self) -> Content {
        self.0
    }
}

/// One piece of a prompt under construction.
enum Segment {
    /// Text that is neutralised when the prompt is finished.
    Plain(String),
    /// An envelope or block the worker wrote, kept as it is.
    Written(String),
}

/// A prompt under construction. Adjacent plain pieces are neutralised as one
/// text, so a marker split across a template and a value is caught too.
#[derive(Default)]
struct PromptBuilder {
    segments: Vec<Segment>,
    /// The content bytes, without envelope overhead (the input bound).
    content_bytes: usize,
}

impl PromptBuilder {
    fn plain(&mut self, text: &str) {
        self.content_bytes = self.content_bytes.saturating_add(text.len());
        if let Some(Segment::Plain(last)) = self.segments.last_mut() {
            last.push_str(text);
        } else if !text.is_empty() {
            self.segments.push(Segment::Plain(text.to_owned()));
        }
    }

    fn written(&mut self, text: String, content_bytes: usize) {
        self.content_bytes = self.content_bytes.saturating_add(content_bytes);
        self.segments.push(Segment::Written(text));
    }

    fn append(&mut self, other: Self) {
        self.content_bytes = self.content_bytes.saturating_add(other.content_bytes);
        for segment in other.segments {
            match (segment, self.segments.last_mut()) {
                (Segment::Plain(text), Some(Segment::Plain(last))) => last.push_str(&text),
                (segment, _) => self.segments.push(segment),
            }
        }
    }

    fn check(&self, limit: usize) -> Result<(), LlmExecutionError> {
        if self.content_bytes > limit {
            return Err(prompt_too_large(self.content_bytes, limit));
        }
        Ok(())
    }

    fn finish(self) -> ModelText {
        let mut out = String::new();
        for segment in self.segments {
            match segment {
                Segment::Plain(text) => out.push_str(&neutralize(&text)),
                Segment::Written(text) => out.push_str(&text),
            }
        }
        ModelText(out)
    }
}

/// The attachment blocks of the turn: its typed text and the blocks.
fn turn_attachments(state: &State) -> Option<(&str, Vec<&str>)> {
    let object = state.get(TURN_ATTACHMENTS_STATE_KEY)?.as_object()?;
    let text = object.get("text")?.as_str()?;
    let parts = object
        .get("parts")?
        .as_array()?
        .iter()
        .map(Value::as_str)
        .collect::<Option<Vec<_>>>()?;
    (!parts.is_empty()).then_some((text, parts))
}

/// The state value for [`TURN_ATTACHMENTS_STATE_KEY`]: `None` without blocks.
pub(crate) fn turn_attachments_value(text: &str, parts: &[&str]) -> Option<Value> {
    (!parts.is_empty()).then(|| json!({"text": text, "parts": parts}))
}

/// A state value as prompt text (a string as it is, anything else as JSON).
fn value_text(value: &Value) -> Result<String, LlmExecutionError> {
    bounded_value_text(value, MAX_RENDERED_INPUT_BYTES)
}

/// [`value_text`] under the bound `limit`.
fn bounded_value_text(value: &Value, limit: usize) -> Result<String, LlmExecutionError> {
    let text = match value {
        Value::String(text) => text.clone(),
        value => {
            serde_json::to_string(value).map_err(|_| LlmExecutionError::InvalidInputMapping)?
        }
    };
    if text.contains('\0') {
        return Err(LlmExecutionError::ResourceExhausted);
    }
    if text.len() > limit {
        return Err(prompt_too_large(text.len(), limit));
    }
    Ok(text)
}

/// A prompt text over its bound (issue #4243). `bytes` is what was measured
/// when the bound was passed: the whole prompt can be larger.
pub(super) const fn prompt_too_large(bytes: usize, limit: usize) -> LlmExecutionError {
    LlmExecutionError::PromptTooLarge { bytes, limit }
}

/// The prompt view of one graph state: every model-bound text of a pipeline
/// node is built here.
pub(crate) struct PromptView<'a> {
    state: &'a State,
    origins: &'a PromptOrigins,
    /// The content bound of one value or template (an LLM prompt's by
    /// default; an Agent node's mapping has its own).
    limit: usize,
}

impl<'a> PromptView<'a> {
    pub(crate) const fn new(state: &'a State, origins: &'a PromptOrigins) -> Self {
        Self {
            state,
            origins,
            limit: MAX_RENDERED_INPUT_BYTES,
        }
    }

    /// The same view with the content bound `limit` for [`Self::value`] and
    /// [`Self::template`].
    pub(crate) const fn with_limit(mut self, limit: usize) -> Self {
        self.limit = limit;
        self
    }

    /// How the value of `key` reaches the prompt.
    pub(crate) fn origin(&self, key: &str) -> PromptOrigin {
        self.origins.origin(key, self.state)
    }

    /// Append the value of `key` to `builder` by its origin. The person's
    /// text equal to the turn's typed text gets the turn's attachment blocks
    /// after it, joined as the worker joins them.
    fn push_value(&self, builder: &mut PromptBuilder, key: &str, text: &str) {
        match self.origin(key) {
            PromptOrigin::Person => {
                builder.plain(text);
                if let Some((typed, parts)) = turn_attachments(self.state)
                    && typed == text
                {
                    for part in parts {
                        builder.plain("\n");
                        builder.written(part.to_owned(), part.len());
                    }
                }
            }
            PromptOrigin::Untrusted(source) => {
                if !text.is_empty() {
                    builder.written(state_envelope(source, key, text), text.len());
                }
            }
        }
    }

    /// The whole value of `key` (a `variable` mapping); a missing key is
    /// empty, as before.
    pub(crate) fn value(&self, key: &str) -> Result<ModelText, LlmExecutionError> {
        let text = self
            .state
            .get(key)
            .map(|value| bounded_value_text(value, self.limit))
            .transpose()?
            .unwrap_or_default();
        let mut builder = PromptBuilder::default();
        self.push_value(&mut builder, key, &text);
        builder.check(self.limit)?;
        Ok(builder.finish())
    }

    /// A structured (non-text) value of `key` that keeps its type (an Agent
    /// node's variable): the person's with its strings neutralised; a node's
    /// with every non-empty string in an envelope naming its writer and key.
    pub(crate) fn structured_value(&self, key: &str) -> Result<Value, LlmExecutionError> {
        let Some(value) = self.state.get(key) else {
            return Ok(Value::Null);
        };
        let mapped = match self.origin(key) {
            PromptOrigin::Person => neutralized_value(value),
            PromptOrigin::Untrusted(source) => map_strings(value, &mut |text| {
                if text.is_empty() {
                    String::new()
                } else {
                    state_envelope(source, key, text)
                }
            }),
        };
        // Envelope overhead per string is bounded by the value's own bound.
        let encoded =
            serde_json::to_vec(&mapped).map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        if encoded.len() > 4 * self.limit {
            return Err(LlmExecutionError::ResourceExhausted);
        }
        Ok(mapped)
    }

    /// A template (an `fstring` mapping): the author's text is plain, each
    /// `{key}` the value of `key` by its origin, an unknown key kept as
    /// written. `{chat_history}` (a list) keeps its newest messages that fit,
    /// as JSON in one envelope.
    pub(crate) fn template(&self, template: &str) -> Result<ModelText, LlmExecutionError> {
        Ok(self.template_builder(template)?.finish())
    }

    /// A prompt composed of several pieces (a Decision node's prompt).
    pub(crate) fn composer(&self) -> PromptComposer<'_> {
        PromptComposer {
            view: self,
            builder: PromptBuilder::default(),
        }
    }

    fn template_builder(&self, template: &str) -> Result<PromptBuilder, LlmExecutionError> {
        let (skeleton, uses) = self.render_template(template, "[]")?;
        if uses == 0 {
            skeleton.check(self.limit)?;
            return Ok(skeleton);
        }
        let Some(Value::Array(history)) = self.state.get("chat_history") else {
            skeleton.check(self.limit)?;
            return Ok(skeleton);
        };
        let mut budget = self.limit.saturating_sub(skeleton.content_bytes) / uses + 2;
        loop {
            let fitting = newest_json_fitting(history, budget)?;
            let (rendered, _) = self.render_template(template, &fitting)?;
            if rendered.content_bytes <= self.limit {
                return Ok(rendered);
            }
            let over = rendered.content_bytes - self.limit;
            if budget <= 2 {
                return Err(prompt_too_large(rendered.content_bytes, self.limit));
            }
            budget = budget.saturating_sub(over.div_ceil(uses).max(1)).max(2);
        }
    }

    /// The origin of what `template` renders: the person's when every key it
    /// interpolates is the person's (or it interpolates none), otherwise data
    /// ([`PipelineSource::Task`]).
    pub(crate) fn template_origin(&self, template: &str) -> PromptOrigin {
        let untrusted = template_keys(template)
            .filter(|key| self.state.contains_key(*key))
            .any(|key| self.origin(key) != PromptOrigin::Person);
        if untrusted {
            PromptOrigin::Untrusted(PipelineSource::Task)
        } else {
            PromptOrigin::Person
        }
    }

    /// Render `template`, with `{chat_history}` (a list) as `history`, and
    /// count how often it was. The bound is checked by the caller.
    fn render_template(
        &self,
        template: &str,
        history: &str,
    ) -> Result<(PromptBuilder, usize), LlmExecutionError> {
        let mut uses = 0_usize;
        let mut builder = PromptBuilder::default();
        let mut cursor = 0;
        while let Some(relative_open) = template[cursor..].find('{') {
            let open = cursor + relative_open;
            builder.plain(&template[cursor..open]);
            let Some(relative_end) = template[open + 1..].find('}') else {
                builder.plain(&template[open..]);
                cursor = template.len();
                break;
            };
            let end = open + 1 + relative_end;
            let key = &template[open + 1..end];
            if valid_output_key(key)
                && key
                    .bytes()
                    .all(|byte| byte == b'_' || byte.is_ascii_alphanumeric())
            {
                match (key, self.state.get(key)) {
                    ("chat_history", Some(Value::Array(_))) => {
                        uses += 1;
                        let source = match self.origin(key) {
                            PromptOrigin::Untrusted(source) => source,
                            PromptOrigin::Person => PipelineSource::ChatHistory,
                        };
                        builder.written(state_envelope(source, key, history), history.len());
                    }
                    (_, Some(value)) => {
                        let text = bounded_value_text(value, self.limit)?;
                        self.push_value(&mut builder, key, &text);
                    }
                    (_, None) => builder.plain(&template[open..=end]),
                }
                cursor = end + 1;
            } else {
                builder.plain("{");
                cursor = open + 1;
            }
            // A runaway template stops early; the exact bound is the caller's.
            if builder.content_bytes > 4 * self.limit {
                return Err(prompt_too_large(builder.content_bytes, self.limit));
            }
        }
        if cursor < template.len() {
            builder.plain(&template[cursor..]);
        }
        Ok((builder, uses))
    }

    /// A message list under `key` (a `variable` mapping into `messages` or
    /// `chat_history`).
    pub(crate) fn messages(&self, key: &str) -> Result<Vec<ModelContent>, LlmExecutionError> {
        let value = self
            .state
            .get(key)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        let form = if self.origins.holds_turns(key, self.state) {
            // The context view holds earlier turns: this turn's attachments
            // belong to `messages` (or another key only the person writes).
            ListForm::Turns {
                attachments: key != "chat_history",
            }
        } else {
            match self.origin(key) {
                PromptOrigin::Untrusted(source) => ListForm::Untrusted(source),
                PromptOrigin::Person => ListForm::Turns { attachments: true },
            }
        };
        self.message_list(key, value, form)
    }

    /// A message list the pipeline author wrote (a `fixed` mapping): plain.
    pub(crate) fn fixed_messages(
        &self,
        value: &Value,
    ) -> Result<Vec<ModelContent>, LlmExecutionError> {
        self.message_list("", value, ListForm::Turns { attachments: false })
    }

    fn message_list(
        &self,
        key: &str,
        value: &Value,
        form: ListForm,
    ) -> Result<Vec<ModelContent>, LlmExecutionError> {
        let values = value
            .as_array()
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        if values.len() > MAX_MESSAGES {
            return Err(LlmExecutionError::ResourceExhausted);
        }
        values
            .iter()
            .map(|message| self.message(key, message, form))
            .collect()
    }

    fn message(
        &self,
        key: &str,
        message: &Value,
        form: ListForm,
    ) -> Result<ModelContent, LlmExecutionError> {
        let object = message
            .as_object()
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        let role = object
            .get("role")
            .and_then(Value::as_str)
            .filter(|role| matches!(*role, "user" | "assistant" | "model" | "tool"))
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        let role = if role == "assistant" { "model" } else { role };
        let blocks = message_blocks(object.get("content"))?;
        let seeded = object
            .get("additional_kwargs")
            .and_then(|additional| additional.get(crate::agents::assembly::CONTEXT_VIEW_MARKER_KEY))
            .and_then(Value::as_bool)
            == Some(true);
        let mut texts = Vec::with_capacity(blocks.len());
        for block in &blocks {
            if block.is_empty() {
                continue;
            }
            let text = match form {
                ListForm::Untrusted(source) => ModelText(state_envelope(source, key, block)),
                ListForm::Turns { .. } if role == "tool" => {
                    ModelText(state_envelope(PipelineSource::State, key, block))
                }
                // The reader's context view: the worker wrote another
                // participant's message as an envelope; keep exactly that.
                ListForm::Turns { .. }
                    if role == "user" && seeded && peer_message_envelope(block) =>
                {
                    ModelText(block.clone())
                }
                ListForm::Turns { .. } => ModelText::plain(block),
            };
            texts.push(text);
        }
        if let ListForm::Turns { attachments: true } = form
            && role == "user"
            && !seeded
            && blocks.len() <= 1
            && let Some((typed, parts)) = turn_attachments(self.state)
            && blocks.first().map_or("", String::as_str) == typed
        {
            texts.extend(parts.into_iter().map(|part| ModelText(part.to_owned())));
        }
        if texts.is_empty() {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        Ok(ModelContent::texts(role, texts))
    }
}

/// The keys a template interpolates (`{key}` with a valid state key name).
fn template_keys(template: &str) -> impl Iterator<Item = &str> {
    template.split('{').skip(1).filter_map(|rest| {
        let key = &rest[..rest.find('}')?];
        (valid_output_key(key)
            && key
                .bytes()
                .all(|byte| byte == b'_' || byte.is_ascii_alphanumeric()))
        .then_some(key)
    })
}

/// A prompt composed of the author's text, state values and templates, in
/// order; finished once, so a marker split across two pieces is caught.
pub(crate) struct PromptComposer<'a> {
    view: &'a PromptView<'a>,
    builder: PromptBuilder,
}

impl PromptComposer<'_> {
    /// Text the pipeline (or its author) wrote: plain.
    pub(crate) fn author(&mut self, text: &str) {
        self.builder.plain(text);
    }

    /// The value of `key` by its origin (a missing key is empty).
    pub(crate) fn value(&mut self, key: &str) -> Result<(), LlmExecutionError> {
        let text = self
            .view
            .state
            .get(key)
            .map(value_text)
            .transpose()?
            .unwrap_or_default();
        self.view.push_value(&mut self.builder, key, &text);
        self.builder.check(self.view.limit)
    }

    /// A template, as [`PromptView::template`] renders it.
    pub(crate) fn template(&mut self, template: &str) -> Result<(), LlmExecutionError> {
        let rendered = self.view.template_builder(template)?;
        self.builder.append(rendered);
        self.builder.check(self.view.limit)
    }

    /// The content bytes so far, without envelope overhead.
    pub(crate) const fn content_bytes(&self) -> usize {
        self.builder.content_bytes
    }

    pub(crate) fn finish(self) -> ModelText {
        self.builder.finish()
    }
}

/// How a message list's entries reach the prompt.
#[derive(Clone, Copy)]
enum ListForm {
    /// Turns: user entries are the person's (with the turn's attachments when
    /// `attachments`), model entries the model's own, tool entries data.
    Turns { attachments: bool },
    /// Data: every entry's text in its envelope.
    Untrusted(PipelineSource),
}

/// The text blocks of a message's `content`: one string, or a list of
/// strings and `text` blocks (any other block is refused, as before).
fn message_blocks(value: Option<&Value>) -> Result<Vec<String>, LlmExecutionError> {
    let value = value.ok_or(LlmExecutionError::InvalidInputMapping)?;
    if value.is_string() {
        return Ok(vec![value_text(value)?]);
    }
    let blocks = value
        .as_array()
        .filter(|blocks| blocks.len() <= MAX_MESSAGE_BLOCKS)
        .ok_or(LlmExecutionError::InvalidInputMapping)?;
    let mut total = 0_usize;
    let mut texts = Vec::with_capacity(blocks.len());
    for block in blocks {
        let text = match block {
            Value::String(_) => value_text(block)?,
            Value::Object(block) => {
                let kind = block.get("type").and_then(Value::as_str).unwrap_or("text");
                if !matches!(kind, "text" | "input_text" | "output_text") {
                    return Err(LlmExecutionError::InvalidInputMapping);
                }
                block
                    .get("text")
                    .map(value_text)
                    .transpose()?
                    .ok_or(LlmExecutionError::InvalidInputMapping)?
            }
            _ => return Err(LlmExecutionError::InvalidInputMapping),
        };
        total = total
            .checked_add(text.len())
            .ok_or(LlmExecutionError::ResourceExhausted)?;
        if total > MAX_RENDERED_INPUT_BYTES {
            return Err(prompt_too_large(total, MAX_RENDERED_INPUT_BYTES));
        }
        texts.push(text);
    }
    Ok(texts)
}

/// The newest items of `items` whose compact JSON array fits in `budget`
/// bytes, oldest first (`[]` when none does).
fn newest_json_fitting(items: &[Value], budget: usize) -> Result<String, LlmExecutionError> {
    let mut kept = Vec::new();
    let mut used = 2_usize;
    for item in items.iter().rev() {
        let encoded =
            serde_json::to_string(item).map_err(|_| LlmExecutionError::InvalidInputMapping)?;
        let cost = encoded.len() + usize::from(!kept.is_empty());
        if used + cost > budget {
            break;
        }
        used += cost;
        kept.push(encoded);
    }
    kept.reverse();
    Ok(format!("[{}]", kept.join(",")))
}

/// Whether `text` is exactly another participant's message as the worker
/// writes it into a conversation history: one writer-form envelope with
/// `source="message"` and an author.
/// The message id line the worker may put before it (`[message <id>]`, #1831)
/// is allowed.
pub(crate) fn peer_message_envelope(text: &str) -> bool {
    let text = text
        .strip_prefix("[message ")
        .and_then(|rest| rest.split_once("]\n"))
        .filter(|(id, _)| {
            !id.is_empty()
                && id.len() <= 64
                && id
                    .bytes()
                    .all(|byte| byte.is_ascii_alphanumeric() || byte == b'-')
        })
        .map_or(text, |(_, rest)| rest);
    text.starts_with("<untrusted source=\"message\" from=\"") && writer_envelope(text)
}

/// Whether `text` is exactly one envelope as the writer writes it: a header
/// of known fields in the writer's form and content with no marker left.
fn writer_envelope(text: &str) -> bool {
    let Some(body) = text
        .strip_prefix("<untrusted")
        .and_then(|rest| rest.strip_suffix("\n</untrusted>"))
    else {
        return false;
    };
    let Some(end) = body.find(">\n") else {
        return false;
    };
    let (header, inner) = (&body[..end], &body[end + 2..]);
    let Some(fields) = header_fields(header) else {
        return false;
    };
    let author = match (fields.get("from"), fields.get("kind").copied()) {
        (Some(name), Some("agent")) => Some((MessageAuthorKind::Agent, *name)),
        (Some(name), Some("person")) => Some((MessageAuthorKind::Person, *name)),
        (None, None) => None,
        _ => return false,
    };
    let provenance = match fields.get("provenance") {
        Some(name) => match Provenance::from_name(name) {
            Some(provenance) => Some(provenance),
            None => return false,
        },
        None => None,
    };
    let author_is_actor = match fields.get("author_is_actor").copied() {
        None => false,
        Some("true") => true,
        Some(_) => return false,
    };
    let Some(source) = fields.get("source") else {
        return false;
    };
    let rebuilt = write_envelope(
        &EnvelopeHeader {
            source,
            author,
            fields: ProvenanceFields {
                provenance,
                record: fields.get("record").copied(),
                author_is_actor,
                step: fields.get("step").copied(),
            },
        },
        inner,
    );
    rebuilt == text
}

/// The attributes of an envelope header in the writer's form (each a single
/// space, a known name, `="`, a value without `"`, `<`, `>` or a line break,
/// `"`), or `None`.
fn header_fields(mut header: &str) -> Option<BTreeMap<&str, &str>> {
    const KNOWN: [&str; 7] = [
        "source",
        "from",
        "kind",
        "provenance",
        "record",
        "author_is_actor",
        "step",
    ];
    let mut fields = BTreeMap::new();
    while !header.is_empty() {
        let rest = header.strip_prefix(' ')?;
        let equals = rest.find("=\"")?;
        let name = &rest[..equals];
        let after = &rest[equals + 2..];
        let close = after.find('"')?;
        let value = &after[..close];
        if !KNOWN.contains(&name)
            || value.contains(['<', '>', '\r', '\n'])
            || fields.insert(name, value).is_some()
        {
            return None;
        }
        header = &after[close + 1..];
    }
    Some(fields)
}

/// `value` with every string in it (keys too) neutralised: a structured
/// value of the person's mapped into a child agent's variables keeps its type
/// and cannot pose as an envelope.
pub(crate) fn neutralized_value(value: &Value) -> Value {
    map_strings(value, &mut |text| neutralize(text).into_owned())
}

/// `value` with every string leaf passed through `leaf` and every object key
/// neutralised.
fn map_strings(value: &Value, leaf: &mut impl FnMut(&str) -> String) -> Value {
    match value {
        Value::String(text) => Value::String(leaf(text)),
        Value::Array(items) => {
            Value::Array(items.iter().map(|item| map_strings(item, leaf)).collect())
        }
        Value::Object(object) => Value::Object(
            object
                .iter()
                .map(|(key, value)| (neutralize(key).into_owned(), map_strings(value, leaf)))
                .collect::<Map<_, _>>(),
        ),
        other => other.clone(),
    }
}

/// The frozen form of a built LLM input: a fixed Parallel or Map LLM branch
/// is frozen against its parent state and run later from this value (a
/// reserved key no node can write).
pub(crate) fn frozen_model_input(
    system: &ModelText,
    task: &ModelContent,
    history: &[ModelContent],
) -> Value {
    json!({FROZEN_MODEL_INPUT_KEY: {"system": system, "task": task, "history": history}})
}

const FROZEN_MODEL_INPUT_KEY: &str = "model_input_v2";

/// A thawed LLM input: system, task and history.
pub(crate) type ThawedModelInput = (ModelText, ModelContent, Vec<ModelContent>);

/// A built LLM input thawed from [`frozen_model_input`]; `None` when `value`
/// is the earlier frozen form (the mapped values).
pub(crate) fn thawed_model_input(
    value: &Value,
) -> Option<Result<ThawedModelInput, LlmExecutionError>> {
    let frozen = value.as_object()?.get(FROZEN_MODEL_INPUT_KEY)?;
    Some((|| {
        let object = frozen
            .as_object()
            .filter(|object| object.len() == 3)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        let system = object
            .get("system")
            .and_then(Value::as_str)
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        let task = object
            .get("task")
            .cloned()
            .and_then(|task| serde_json::from_value::<Content>(task).ok())
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        let history = object
            .get("history")
            .cloned()
            .and_then(|history| serde_json::from_value::<Vec<Content>>(history).ok())
            .ok_or(LlmExecutionError::InvalidInputMapping)?;
        if task.role != "user" && task.role != "tool" {
            return Err(LlmExecutionError::InvalidInputMapping);
        }
        Ok((
            ModelText(system.to_owned()),
            ModelContent(task),
            history.into_iter().map(ModelContent).collect(),
        ))
    })())
}

#[cfg(test)]
#[path = "model_prompt_tests.rs"]
mod tests;
