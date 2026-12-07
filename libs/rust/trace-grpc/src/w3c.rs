//! The W3C Trace Context codec: `traceparent` and `tracestate` on an
//! `http::HeaderMap`, and nothing else (no baggage).

use opentelemetry::trace::{SpanContext, SpanId, TraceFlags, TraceId, TraceState};
use std::str::FromStr as _;

/// The `traceparent` header.
pub const TRACEPARENT: &str = "traceparent";
/// The `tracestate` header.
pub const TRACESTATE: &str = "tracestate";

/// The longest `tracestate` this codec reads or writes (the W3C limit a
/// vendor must propagate is 512 bytes); a longer one is dropped.
const MAX_TRACESTATE_BYTES: usize = 512;

/// Write `context` as `traceparent` (and `tracestate` when it has one) on
/// `headers`, replacing any value there. An invalid context writes nothing
/// and removes nothing.
pub fn inject(context: &SpanContext, headers: &mut http::HeaderMap) {
    if !context.is_valid() {
        return;
    }
    let flags = context.trace_flags().to_u8() & TraceFlags::SAMPLED.to_u8();
    let parent = format!(
        "00-{}-{}-{flags:02x}",
        context.trace_id(),
        context.span_id()
    );
    let Ok(parent) = http::HeaderValue::from_str(&parent) else {
        return;
    };
    headers.insert(TRACEPARENT, parent);
    let state = context.trace_state().header();
    match http::HeaderValue::from_str(&state) {
        Ok(value) if !state.is_empty() && state.len() <= MAX_TRACESTATE_BYTES => {
            headers.insert(TRACESTATE, value);
        }
        _ => {
            headers.remove(TRACESTATE);
        }
    }
}

/// The remote span context `headers` carry, or `None` when there is no
/// single, well-formed `traceparent`. A malformed `tracestate` is dropped
/// and the `traceparent` still read.
#[must_use]
pub fn extract(headers: &http::HeaderMap) -> Option<SpanContext> {
    let mut parents = headers.get_all(TRACEPARENT).iter();
    let parent = parents.next()?.to_str().ok()?;
    if parents.next().is_some() {
        return None;
    }
    let (trace_id, span_id, flags) = parse_traceparent(parent)?;
    let state = single(headers, TRACESTATE)
        .filter(|value| value.len() <= MAX_TRACESTATE_BYTES)
        .and_then(|value| TraceState::from_str(value).ok())
        .unwrap_or_default();
    Some(SpanContext::new(trace_id, span_id, flags, true, state))
}

/// The one value of `name`, or `None` when it is absent, repeated or not
/// text.
fn single<'a>(headers: &'a http::HeaderMap, name: &str) -> Option<&'a str> {
    let mut values = headers.get_all(name).iter();
    let value = values.next()?.to_str().ok()?;
    values.next().is_none().then_some(value)
}

/// `version-traceid-parentid-flags`, lowercase hex, neither id all zeros,
/// version `ff` refused, a later version read for its first four fields.
fn parse_traceparent(value: &str) -> Option<(TraceId, SpanId, TraceFlags)> {
    let value = value.trim();
    let mut fields = value.split('-');
    let version = fields.next()?;
    let trace_id = fields.next()?;
    let span_id = fields.next()?;
    let flags = fields.next()?;
    let rest = fields.next();
    if version.len() != 2 || !lower_hex(version) || version == "ff" {
        return None;
    }
    if version == "00" && rest.is_some() {
        return None;
    }
    if trace_id.len() != 32 || !lower_hex(trace_id) || span_id.len() != 16 || !lower_hex(span_id) {
        return None;
    }
    if flags.len() != 2 || !lower_hex(flags) {
        return None;
    }
    let trace_id = TraceId::from_hex(trace_id).ok()?;
    let span_id = SpanId::from_hex(span_id).ok()?;
    if trace_id == TraceId::INVALID || span_id == SpanId::INVALID {
        return None;
    }
    let flags = u8::from_str_radix(flags, 16).ok()? & TraceFlags::SAMPLED.to_u8();
    Some((trace_id, span_id, TraceFlags::new(flags)))
}

fn lower_hex(text: &str) -> bool {
    text.bytes()
        .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

#[cfg(test)]
mod tests {
    use super::*;

    const PARENT: &str = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01";

    fn headers(pairs: &[(&'static str, &str)]) -> http::HeaderMap {
        let mut map = http::HeaderMap::new();
        for (name, value) in pairs {
            map.append(*name, http::HeaderValue::from_str(value).unwrap());
        }
        map
    }

    #[test]
    fn a_well_formed_traceparent_round_trips() {
        let context = extract(&headers(&[(TRACEPARENT, PARENT), (TRACESTATE, "vendor=a")]))
            .expect("a valid traceparent");
        assert!(context.is_remote());
        assert!(context.is_sampled());
        assert_eq!(
            context.trace_id().to_string(),
            "4bf92f3577b34da6a3ce929d0e0e4736"
        );
        let mut out = http::HeaderMap::new();
        inject(&context, &mut out);
        assert_eq!(out.get(TRACEPARENT).unwrap(), PARENT);
        assert_eq!(out.get(TRACESTATE).unwrap(), "vendor=a");
    }

    #[test]
    fn a_malformed_traceparent_is_ignored() {
        for bad in [
            "",
            "garbage",
            "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7",
            "00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",
            "00-00000000000000000000000000000000-00f067aa0ba902b7-01",
            "00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
            "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
            "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra",
            "00-4bf92f3577b34da6a3ce929d0e0e47-00f067aa0ba902b7-01",
            "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-zz",
        ] {
            assert_eq!(extract(&headers(&[(TRACEPARENT, bad)])), None, "{bad:?}");
        }
        // Two traceparents: neither is believed.
        assert_eq!(
            extract(&headers(&[(TRACEPARENT, PARENT), (TRACEPARENT, PARENT)])),
            None
        );
    }

    #[test]
    fn a_later_version_is_read_for_its_first_fields() {
        let context = extract(&headers(&[(
            TRACEPARENT,
            "01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-future",
        )]));
        assert!(context.is_some());
    }

    #[test]
    fn a_malformed_or_oversized_tracestate_is_dropped() {
        let long = format!("vendor={}", "a".repeat(600));
        for state in ["not a state", long.as_str()] {
            let context = extract(&headers(&[(TRACEPARENT, PARENT), (TRACESTATE, state)]))
                .expect("the traceparent still reads");
            assert_eq!(context.trace_state().header(), "");
        }
    }

    #[test]
    fn an_invalid_context_writes_nothing() {
        let mut out = http::HeaderMap::new();
        inject(&SpanContext::NONE, &mut out);
        assert!(out.is_empty());
    }
}
