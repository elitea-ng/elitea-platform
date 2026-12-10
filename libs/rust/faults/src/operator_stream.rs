//! The operator stream: one JSON object per tracing event, nothing for span
//! open or close (span timing belongs to OpenTelemetry).
//!
//! Keys, in order: `time` (RFC 3339, UTC, microseconds), `level`, `msg` (the
//! event message), `target`, `span` (the innermost span's name, when inside
//! one), the event's fields, then the fields of every span in scope, inner
//! span first. A key is written once: an event field wins over a span field,
//! an inner span's over an outer span's. A `cause` field that holds a JSON
//! array of strings (what `fault!` writes) is embedded as that array.
//!
//! Two optional hooks a process registers at startup (ADR-0058 section 11,
//! E8.11a), so this crate stays free of OpenTelemetry and of `regex`:
//!
//! - [`TraceIdSource`] ([`OperatorJsonLayer::with_trace_ids`]): when the
//!   event is inside a span whose OpenTelemetry context is valid, the line
//!   carries `trace_id` (32 lowercase hex) and `span_id` (16 lowercase hex)
//!   right after `span`. A line outside any span, or with an invalid
//!   context, has neither key (never an empty string).
//! - [`Redactor`] ([`OperatorJsonLayer::with_redactor`]): applied to `msg`
//!   and to every string field, event and span fields alike, before the line
//!   is written. A number, a boolean or an empty string never reaches it.
//! - The process's identity ([`OperatorJsonLayer::with_service`], ADR-0058
//!   E8.11b): every line carries `service` and `version` after the ids (or
//!   after `span`). An event or span field of either name is kept under
//!   `field.service` or `field.version`, so a parser never sees a key twice
//!   and the field's value is not lost.

use std::borrow::Cow;
use std::fmt;
use std::io::Write as _;
use std::time::{SystemTime, UNIX_EPOCH};

use serde_json::Value;
use tracing_core::field::{Field, Visit};
use tracing_core::span::{Attributes, Id, Record};
use tracing_core::{Event, Subscriber};
use tracing_subscriber::fmt::MakeWriter;
use tracing_subscriber::layer::{Context, Layer};
use tracing_subscriber::registry::LookupSpan;

/// A redaction pass over one rendered string (the message or a string
/// field). It returns the text unchanged (borrowed) when nothing matched.
pub type Redactor = fn(&str) -> Cow<'_, str>;

/// The OpenTelemetry ids of the current span: what [`TraceIdSource`]
/// returns. All-zero ids are invalid and never written.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct TraceIds {
    pub trace_id: [u8; 16],
    pub span_id: [u8; 8],
}

impl TraceIds {
    /// Whether both ids are valid (not all zero).
    #[must_use]
    pub fn is_valid(&self) -> bool {
        self.trace_id.iter().any(|byte| *byte != 0) && self.span_id.iter().any(|byte| *byte != 0)
    }
}

/// Reads the trace and span id of a span (the innermost span of the event),
/// `None` with no valid context. It gets the span's id and the dispatcher
/// the layer is registered with (a nested `Span::current()` inside a layer
/// sees no dispatcher), e.g. for `tracing_opentelemetry::get_otel_context`.
/// Called before the layer reads any span, with no span extension held.
pub type TraceIdSource = fn(&Id, &tracing_core::Dispatch) -> Option<TraceIds>;

/// The operator stream layer over a writer, e.g. `std::io::stdout`.
pub struct OperatorJsonLayer<W> {
    make_writer: W,
    redactor: Option<Redactor>,
    trace_ids: Option<TraceIdSource>,
    /// `service` and `version` of every line, when set.
    service: Option<(&'static str, &'static str)>,
    /// The dispatcher this layer is part of, for [`TraceIdSource`].
    dispatch: std::sync::OnceLock<tracing_core::dispatcher::WeakDispatch>,
}

impl<W> OperatorJsonLayer<W> {
    #[must_use]
    pub const fn new(make_writer: W) -> Self {
        Self {
            make_writer,
            redactor: None,
            trace_ids: None,
            service: None,
            dispatch: std::sync::OnceLock::new(),
        }
    }

    /// Write `service` and `version` on every line: the process's name (its
    /// OpenTelemetry `service.name`) and its build's version.
    #[must_use]
    pub const fn with_service(mut self, service: &'static str, version: &'static str) -> Self {
        self.service = Some((service, version));
        self
    }

    /// Redact `msg` and every string field of every line with `redactor`.
    #[must_use]
    pub const fn with_redactor(mut self, redactor: Redactor) -> Self {
        self.redactor = Some(redactor);
        self
    }

    /// Write `trace_id` and `span_id` on every line `source` has ids for.
    #[must_use]
    pub const fn with_trace_ids(mut self, source: TraceIdSource) -> Self {
        self.trace_ids = Some(source);
        self
    }

    fn redact(&self, text: String) -> String {
        match self.redactor {
            Some(redactor) if !text.is_empty() => match redactor(&text) {
                Cow::Borrowed(_) => text,
                Cow::Owned(redacted) => redacted,
            },
            _ => text,
        }
    }

    fn redact_value(&self, value: Value) -> Value {
        match value {
            Value::String(text) => Value::String(self.redact(text)),
            other => other,
        }
    }
}

/// Lowercase hex of `bytes`.
fn hex(bytes: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        out.push(char::from(DIGITS[usize::from(byte >> 4)]));
        out.push(char::from(DIGITS[usize::from(byte & 0x0f)]));
    }
    out
}

/// Fields recorded on a span, in the order they were declared.
struct SpanFields(Fields);

#[derive(Default)]
struct Fields(Vec<(&'static str, Value)>);

impl Fields {
    fn set(&mut self, name: &'static str, value: Value) {
        match self.0.iter_mut().find(|(key, _)| *key == name) {
            Some((_, slot)) => *slot = value,
            None => self.0.push((name, value)),
        }
    }

    fn contains(&self, name: &str) -> bool {
        self.0.iter().any(|(key, _)| *key == name)
    }
}

impl Visit for Fields {
    fn record_debug(&mut self, field: &Field, value: &dyn fmt::Debug) {
        self.set(field.name(), Value::String(format!("{value:?}")));
    }

    fn record_str(&mut self, field: &Field, value: &str) {
        self.set(field.name(), Value::String(value.to_owned()));
    }

    fn record_i64(&mut self, field: &Field, value: i64) {
        self.set(field.name(), Value::from(value));
    }

    fn record_u64(&mut self, field: &Field, value: u64) {
        self.set(field.name(), Value::from(value));
    }

    fn record_i128(&mut self, field: &Field, value: i128) {
        self.set(field.name(), Value::String(value.to_string()));
    }

    fn record_u128(&mut self, field: &Field, value: u128) {
        self.set(field.name(), Value::String(value.to_string()));
    }

    fn record_f64(&mut self, field: &Field, value: f64) {
        let value = serde_json::Number::from_f64(value)
            .map_or_else(|| Value::String(value.to_string()), Value::Number);
        self.set(field.name(), value);
    }

    fn record_bool(&mut self, field: &Field, value: bool) {
        self.set(field.name(), Value::Bool(value));
    }
}

impl<S, W> Layer<S> for OperatorJsonLayer<W>
where
    S: Subscriber + for<'span> LookupSpan<'span>,
    W: for<'writer> MakeWriter<'writer> + 'static,
{
    fn on_new_span(&self, attributes: &Attributes<'_>, id: &Id, context: Context<'_, S>) {
        let _mark = crate::OperatorStreamMark::enter();
        let Some(span) = context.span(id) else {
            return;
        };
        let mut fields = Fields::default();
        attributes.record(&mut fields);
        span.extensions_mut().replace(SpanFields(fields));
    }

    fn on_record(&self, id: &Id, values: &Record<'_>, context: Context<'_, S>) {
        let _mark = crate::OperatorStreamMark::enter();
        let Some(span) = context.span(id) else {
            return;
        };
        // Format outside the extensions lock: a field's Debug may panic.
        let mut recorded = Fields::default();
        values.record(&mut recorded);
        let mut extensions = span.extensions_mut();
        if let Some(SpanFields(fields)) = extensions.get_mut::<SpanFields>() {
            for (name, value) in recorded.0 {
                fields.set(name, value);
            }
        }
    }

    fn on_register_dispatch(&self, subscriber: &tracing_core::Dispatch) {
        let _ = self.dispatch.set(subscriber.downgrade());
    }

    fn on_event(&self, event: &Event<'_>, context: Context<'_, S>) {
        let _mark = crate::OperatorStreamMark::enter();
        let metadata = event.metadata();
        // Before any span is read: the source locks the span's extensions.
        let leaf = context
            .event_scope(event)
            .and_then(|mut scope| scope.next())
            .as_ref()
            .map(tracing_subscriber::registry::SpanRef::id);
        let ids = match (self.trace_ids, leaf) {
            (Some(source), Some(id)) => self
                .dispatch
                .get()
                .and_then(tracing_core::dispatcher::WeakDispatch::upgrade)
                .and_then(|dispatch| source(&id, &dispatch))
                .filter(TraceIds::is_valid),
            _ => None,
        };
        let mut fields = Fields::default();
        event.record(&mut fields);
        let message = fields
            .0
            .iter()
            .position(|(key, _)| *key == "message")
            .map(|index| fields.0.remove(index).1);
        let mut span_name = None;
        if let Some(scope) = context.event_scope(event) {
            for span in scope {
                span_name.get_or_insert(span.name());
                let extensions = span.extensions();
                let Some(SpanFields(span_fields)) = extensions.get::<SpanFields>() else {
                    continue;
                };
                for (key, value) in &span_fields.0 {
                    if !fields.contains(key) {
                        fields.0.push((*key, value.clone()));
                    }
                }
            }
        }
        let mut line = Vec::with_capacity(256);
        line.extend_from_slice(b"{\"time\":\"");
        line.extend_from_slice(rfc3339_utc(SystemTime::now()).as_bytes());
        line.extend_from_slice(b"\",\"level\":\"");
        line.extend_from_slice(metadata.level().as_str().as_bytes());
        line.extend_from_slice(b"\",\"msg\":");
        let message = match message {
            Some(Value::String(text)) => text,
            Some(other) => other.to_string(),
            None => String::new(),
        };
        push_json(&mut line, &Value::String(self.redact(message)));
        line.extend_from_slice(b",\"target\":");
        push_json(&mut line, &Value::String(metadata.target().to_owned()));
        if let Some(name) = span_name {
            line.extend_from_slice(b",\"span\":");
            push_json(&mut line, &Value::String(name.to_owned()));
        }
        if let Some(ids) = ids {
            line.extend_from_slice(b",\"trace_id\":");
            push_json(&mut line, &Value::String(hex(&ids.trace_id)));
            line.extend_from_slice(b",\"span_id\":");
            push_json(&mut line, &Value::String(hex(&ids.span_id)));
        }
        if let Some((service, version)) = self.service {
            line.extend_from_slice(b",\"service\":");
            push_json(&mut line, &Value::String(service.to_owned()));
            line.extend_from_slice(b",\"version\":");
            push_json(&mut line, &Value::String(version.to_owned()));
        }
        for (key, value) in fields.0 {
            if matches!(key, "time" | "level" | "msg" | "target" | "span")
                || (ids.is_some() && matches!(key, "trace_id" | "span_id"))
            {
                continue;
            }
            // The process's identity owns `service` and `version`; a field
            // of that name keeps its value under a prefixed key.
            let key = match key {
                "service" if self.service.is_some() => "field.service",
                "version" if self.service.is_some() => "field.version",
                other => other,
            };
            // A cause array is parsed before redaction, then each element is
            // redacted on its own, so a redactor that rewrites the text can
            // never turn the array into a plain string.
            let value = if key == "cause"
                && let Some(causes) = cause_array(&value)
            {
                Value::Array(
                    causes
                        .into_iter()
                        .map(|cause| self.redact_value(cause))
                        .collect(),
                )
            } else {
                self.redact_value(value)
            };
            line.push(b',');
            push_json(&mut line, &Value::String(key.to_owned()));
            line.push(b':');
            push_json(&mut line, &value);
        }
        line.extend_from_slice(b"}\n");
        let mut writer = self.make_writer.make_writer_for(metadata);
        let _ignored = writer.write_all(&line);
    }
}

fn push_json(line: &mut Vec<u8>, value: &Value) {
    if serde_json::to_writer(&mut *line, value).is_err() {
        line.extend_from_slice(b"null");
    }
}

fn cause_array(value: &Value) -> Option<Vec<Value>> {
    let Value::String(text) = value else {
        return None;
    };
    if !text.starts_with('[') {
        return None;
    }
    let Ok(Value::Array(causes)) = serde_json::from_str::<Value>(text) else {
        return None;
    };
    causes.iter().all(Value::is_string).then_some(causes)
}

/// `YYYY-MM-DDTHH:MM:SS.ffffffZ`.
pub(crate) fn rfc3339_utc(time: SystemTime) -> String {
    let since = time.duration_since(UNIX_EPOCH).unwrap_or_default();
    let seconds = since.as_secs();
    let micros = since.subsec_micros();
    let days = i64::try_from(seconds / 86_400).unwrap_or(0);
    let rest = seconds % 86_400;
    let (year, month, day) = civil_from_days(days);
    format!(
        "{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}.{micros:06}Z",
        rest / 3600,
        (rest % 3600) / 60,
        rest % 60
    )
}

/// Howard Hinnant's `civil_from_days`: days since 1970-01-01 to a date.
fn civil_from_days(days: i64) -> (i64, u32, u32) {
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let day_of_era = z.rem_euclid(146_097);
    let year_of_era =
        (day_of_era - day_of_era / 1460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
    let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
    let shifted_month = (5 * day_of_year + 2) / 153;
    let day = day_of_year - (153 * shifted_month + 2) / 5 + 1;
    let month = if shifted_month < 10 {
        shifted_month + 3
    } else {
        shifted_month - 9
    };
    let year = year_of_era + era * 400 + i64::from(month <= 2);
    (
        year,
        u32::try_from(month).unwrap_or(1),
        u32::try_from(day).unwrap_or(1),
    )
}
