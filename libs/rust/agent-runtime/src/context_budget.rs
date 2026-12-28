//! Combined request budget, independent of cumulative usage and output caps.
#![allow(
    clippy::implicit_hasher,
    clippy::missing_errors_doc,
    clippy::must_use_candidate,
    clippy::return_self_not_must_use,
    reason = "moved verbatim from the worker, where these items were crate-private"
)]

use adk_core::{AdkError, ErrorCategory, ErrorComponent, LlmRequest};
use serde_json::{Map, Value};

use super::request::ModelContextLimits;
use crate::assembly_error::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};

const BALANCED_TOKENS: u32 = 272_000;

/// Bytes per estimated token: the one heuristic every request estimate in
/// this crate (and the local tools' output budgets) uses. ADK's
/// `intra_compaction::estimate_tokens` counts the same bytes at the same
/// rate; [`estimate_tokens`] rounds up.
pub const BYTES_PER_TOKEN: usize = 4;

/// Estimated tokens of `bytes` bytes of encoded text: `ceil(bytes / 4)`.
/// This is an estimate, not a provider tokenizer.
#[must_use]
pub const fn estimate_tokens(bytes: usize) -> u64 {
    bytes.div_ceil(BYTES_PER_TOKEN) as u64
}
const AUTO_OUTPUT_FLOOR: u32 = 1_024;

/// The compaction boundary consumes measurements of the actual provider body.
/// Implementations must not dispatch, consume a model turn, or change completion state.
pub trait ModelRequestBudget: Send + Sync {
    fn measure(&self, request: &LlmRequest) -> adk_core::Result<RequestContextUsage>;
}

/// Request occupancy, independent of cumulative usage and without request content.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct RequestContextUsage {
    pub budget: RequestContextBudget,
    pub estimated_input: u64,
    pub request_bytes: usize,
    pub request_byte_limit: usize,
}

impl RequestContextUsage {
    /// Refuse an unusable model checkpoint before it can authorize recovery.
    pub fn check(self) -> adk_core::Result<()> {
        tracing::debug!(
            estimated_input = self.estimated_input,
            output_reservation = self.budget.output_reservation,
            margin_tokens = self.budget.margin_tokens,
            total_tokens = self.budget.total_tokens,
            input_limit = self.budget.input_limit,
            compaction_trigger = self.budget.compaction_trigger(),
            compaction_target = self.budget.compaction_target(),
            needs_compaction = self.needs_compaction(),
            request_bytes = self.request_bytes,
            request_byte_limit = self.request_byte_limit,
            "checked model request capacity before checkpoint persistence"
        );
        if self.fits() {
            return Ok(());
        }
        if self.estimated_input > u64::from(self.budget.input_limit) {
            return Err(budget_error());
        }
        Err(AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::InvalidInput,
            "model_request_bytes_exceeded",
            "The model request exceeds the permitted request size.",
        ))
    }

    pub fn needs_compaction(self) -> bool {
        self.estimated_input >= self.budget.compaction_trigger()
            || self.request_bytes > self.request_byte_limit
    }

    pub fn fits(self) -> bool {
        self.estimated_input <= u64::from(self.budget.input_limit)
            && self.request_bytes <= self.request_byte_limit
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum BudgetSelection {
    Balanced,
    Full,
    Explicit(u32),
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct RequestContextBudget {
    pub auto_output: bool,
    pub total_tokens: u32,
    pub output_reservation: u32,
    pub margin_tokens: u32,
    pub input_limit: u32,
    pub limits: ModelContextLimits,
    selection: BudgetSelection,
}

impl RequestContextBudget {
    pub fn mode(self) -> &'static str {
        match self.selection {
            BudgetSelection::Balanced => "balanced",
            BudgetSelection::Full => "full",
            BudgetSelection::Explicit(_) => "legacy",
        }
    }

    /// Trigger before exhausting usable input; output and margin are already reserved.
    pub fn compaction_trigger(self) -> u64 {
        (u64::from(self.input_limit) * 90).div_ceil(100)
    }

    pub fn compaction_target(self) -> u64 {
        u64::from(self.input_limit) * 15 / 100
    }

    pub fn measure_provider_request(
        self,
        encoded: &[u8],
        request_byte_limit: usize,
    ) -> adk_core::Result<RequestContextUsage> {
        Ok(RequestContextUsage {
            budget: self,
            estimated_input: estimate_provider_request(encoded)?,
            request_bytes: encoded.len(),
            request_byte_limit,
        })
    }

    pub fn resolve(
        limits: Option<ModelContextLimits>,
        settings: &Map<String, Value>,
        selected_output: Option<u32>,
    ) -> Result<Option<Self>, NativeAgentAssemblyError> {
        let Some(limits) = limits else {
            if settings.contains_key("budget_mode") {
                return Err(invalid_budget());
            }
            return Ok(None); // Previously admitted inputs lack catalogue limits.
        };
        let invalid = invalid_budget;
        let selection = match settings.get("budget_mode") {
            None => BudgetSelection::Balanced,
            Some(Value::String(mode)) if mode == "balanced" => BudgetSelection::Balanced,
            Some(Value::String(mode)) if mode == "full" => BudgetSelection::Full,
            Some(_) => return Err(invalid()),
        };
        // An explicit stored limit is preserved until a preset replaces it.
        let selection = match settings.get("max_context_tokens") {
            None => selection,
            Some(value) => BudgetSelection::Explicit(
                value
                    .as_u64()
                    .and_then(|value| u32::try_from(value).ok())
                    .filter(|value| *value > 0)
                    .ok_or_else(invalid)?,
            ),
        };
        Self::admit(limits, selection, selected_output).map(Some)
    }

    pub fn for_model(
        self,
        limits: ModelContextLimits,
        selected_output: Option<u32>,
    ) -> Result<Self, NativeAgentAssemblyError> {
        Self::admit(limits, self.selection, selected_output)
    }

    fn admit(
        limits: ModelContextLimits,
        selection: BudgetSelection,
        selected_output: Option<u32>,
    ) -> Result<Self, NativeAgentAssemblyError> {
        let invalid = invalid_budget;
        if limits.context_window_tokens == 0
            || limits.max_output_tokens == 0
            || limits.max_output_tokens >= limits.context_window_tokens
            || limits.max_input_tokens == Some(0)
        {
            return Err(invalid());
        }
        // Auto shares the combined window with input. The transport caps its
        // output to the remaining space on each call before dispatch.
        let output_reservation =
            selected_output.unwrap_or_else(|| limits.max_output_tokens.min(AUTO_OUTPUT_FLOOR));
        if selected_output == Some(0)
            || (output_reservation > limits.max_output_tokens && !limits.max_output_fallback)
        {
            return Err(invalid());
        }
        let selected_total = match selection {
            BudgetSelection::Balanced => BALANCED_TOKENS,
            BudgetSelection::Full if !limits.context_window_fallback => {
                limits.context_window_tokens
            }
            BudgetSelection::Full => return Err(invalid()),
            BudgetSelection::Explicit(tokens) => tokens,
        };
        let total_tokens = selected_total.min(limits.context_window_tokens);
        let margin_tokens = (total_tokens / 100).clamp(1_024, 8_192);
        let input_limit = total_tokens
            .checked_sub(output_reservation)
            .and_then(|value| value.checked_sub(margin_tokens))
            .filter(|value| *value > 0)
            .ok_or_else(invalid)?
            .min(limits.max_input_tokens.unwrap_or(u32::MAX));
        Ok(Self {
            auto_output: selected_output.is_none(),
            total_tokens,
            output_reservation,
            margin_tokens,
            input_limit,
            limits,
            selection,
        })
    }

    /// Auto can use the remaining combined window, up to the model maximum.
    /// Keep one token in an overfull measurement; admission rejects that body
    /// after compaction has had the opportunity to replace its history.
    pub fn auto_output_limit(self, encoded: &[u8]) -> adk_core::Result<u32> {
        let input = estimate_provider_request(encoded)?;
        u32::try_from(
            u64::from(self.total_tokens.saturating_sub(self.margin_tokens))
                .saturating_sub(input)
                .clamp(1, u64::from(self.limits.max_output_tokens)),
        )
        .map_err(|_| budget_error())
    }

    /// Check the completed provider document, including static instructions,
    /// tool declarations, and protocol framing. ADK supplies the byte heuristic.
    /// This is an estimate, not a provider tokenizer or a billing measurement.
    pub fn check_provider_request(&self, encoded: &[u8]) -> adk_core::Result<()> {
        let estimated_input = estimate_provider_request(encoded)?;
        tracing::debug!(
            estimated_input,
            output_reservation = self.output_reservation,
            margin_tokens = self.margin_tokens,
            total_tokens = self.total_tokens,
            input_limit = self.input_limit,
            context_window_fallback = self.limits.context_window_fallback,
            max_output_fallback = self.limits.max_output_fallback,
            "model request context estimate"
        );
        if estimated_input > u64::from(self.input_limit) {
            return Err(budget_error());
        }
        Ok(())
    }
}

fn estimate_provider_request(encoded: &[u8]) -> adk_core::Result<u64> {
    std::str::from_utf8(encoded).map_err(|_| budget_error())?;
    let (before, tools, after) = split_tools(encoded);
    // The images of the body, never of the tool definitions: a description may
    // hold the marker and a long base64 text, and it is no image.
    let (images_before, payload_before) = inline_image_payload(before);
    let (images_after, payload_after) = inline_image_payload(after);
    let images = images_before + images_after;
    let payload = payload_before + payload_after;
    let rest = before.len() + after.len() - payload;
    // ADR-0073: a request that defers tools counts their definitions at the
    // rate of the deferral (one function, so the admission and the context
    // management agree). Any other request counts as before, bytes over four.
    let tokens = if tools_defer(tools) {
        estimate_tokens(rest) + crate::tool_deferral::definition_tokens(tools.len())
    } else {
        estimate_tokens(rest + tools.len())
    };
    Ok(tokens + images * crate::image_result::TOKEN_ESTIMATE)
}

/// A provider body as the bytes before its `tools` member, the member, and the
/// bytes after it. A body that is no JSON object or has no `tools` is all
/// "before".
fn split_tools(encoded: &[u8]) -> (&[u8], &[u8], &[u8]) {
    #[derive(serde::Deserialize)]
    struct Body<'a> {
        #[serde(borrow, default)]
        tools: Option<&'a serde_json::value::RawValue>,
    }
    let Some(tools) = serde_json::from_slice::<Body<'_>>(encoded)
        .ok()
        .and_then(|body| body.tools)
    else {
        return (encoded, &[], &[]);
    };
    // `RawValue` borrows from the input, so its offset is a plain subtraction.
    let start = tools.get().as_ptr() as usize - encoded.as_ptr() as usize;
    let end = start + tools.get().len();
    (&encoded[..start], &encoded[start..end], &encoded[end..])
}

/// Whether the tool list of a body carries `read_tools` or `call_tool`: the
/// request defers tools (ADR-0073).
fn tools_defer(tools: &[u8]) -> bool {
    fn names(value: &serde_json::Value, found: &mut bool, depth: usize) {
        match value {
            serde_json::Value::Object(object) if depth < 4 => {
                if object
                    .get("name")
                    .and_then(serde_json::Value::as_str)
                    .is_some_and(|name| {
                        name == crate::tool_deferral::CALL_TOOL
                            || name == crate::tool_deferral::READ_TOOLS
                    })
                {
                    *found = true;
                }
                for inner in object.values() {
                    names(inner, found, depth + 1);
                }
            }
            serde_json::Value::Array(items) if depth < 4 => {
                for inner in items {
                    names(inner, found, depth + 1);
                }
            }
            _ => {}
        }
    }
    let mut found = false;
    if let Ok(value) = serde_json::from_slice::<serde_json::Value>(tools) {
        names(&value, &mut found, 0);
    }
    found
}

/// The shortest base64 run counted as an inline image: far longer than any
/// signature, id or digest a request carries.
const MIN_IMAGE_PAYLOAD_BYTES: usize = 4_096;
/// What introduces an inline image's base64 in a provider body: a data URL
/// (the `OpenAI` forms) or the `data` member of a base64 source (Anthropic).
const IMAGE_PAYLOAD_MARKERS: [&[u8]; 2] = [b";base64,", b"\"data\":\""];

/// How many inline images the body holds and how many of its bytes are their
/// base64. A provider bills an image by its dimensions (about
/// [`crate::image_result::TOKEN_ESTIMATE`] tokens), not by the length of its
/// encoding, so the estimate counts the image once at that cost instead of
/// its bytes divided by four: a 100 KiB picture is not 35,000 tokens.
fn inline_image_payload(encoded: &[u8]) -> (u64, usize) {
    let is_base64 = |byte: u8| byte.is_ascii_alphanumeric() || matches!(byte, b'+' | b'/' | b'=');
    let (mut images, mut bytes, mut at) = (0_u64, 0_usize, 0_usize);
    while at < encoded.len() {
        let Some((start, marker)) = IMAGE_PAYLOAD_MARKERS
            .iter()
            .filter_map(|marker| {
                encoded[at..]
                    .windows(marker.len())
                    .position(|window| window == *marker)
                    .map(|found| (at + found, marker.len()))
            })
            .min_by_key(|(start, _)| *start)
        else {
            break;
        };
        let begin = start + marker;
        let run = encoded[begin..]
            .iter()
            .take_while(|byte| is_base64(**byte))
            .count();
        if run >= MIN_IMAGE_PAYLOAD_BYTES {
            images += 1;
            bytes += run;
        }
        at = begin + run.max(1);
    }
    (images, bytes)
}

fn invalid_budget() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidInput,
        "The model context budget is invalid.",
    )
}

fn budget_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Model,
        ErrorCategory::InvalidInput,
        "context_budget_exceeded",
        "The request exceeds the available input context after reserving output capacity.",
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    /// The shared estimate is ADK's byte heuristic, rounded up.
    #[test]
    fn the_shared_estimate_is_adks_rounded_up() {
        for text in [
            "",
            "a",
            "abcd",
            "abcde",
            "naïve 漢字 text",
            &"x".repeat(4_001),
        ] {
            let mut event = adk_core::Event::new("estimate");
            event.set_content(adk_core::Content::new("user").with_text(text));
            let adk = adk_core::intra_compaction::estimate_tokens(&[event], 4);
            let ours = estimate_tokens(text.len());
            assert_eq!(
                ours,
                adk + u64::from(!text.len().is_multiple_of(4)),
                "{text}"
            );
            assert_eq!(estimate_provider_request(text.as_bytes()).ok(), Some(ours));
        }
    }

    #[test]
    fn an_inline_image_counts_once_not_by_the_length_of_its_encoding() {
        let picture = "A".repeat(100_000);
        let openai = format!(
            r#"{{"messages":[{{"image_url":{{"url":"data:image/png;base64,{picture}"}}}}]}}"#
        );
        let anthropic = format!(
            r#"{{"messages":[{{"source":{{"type":"base64","media_type":"image/png","data":"{picture}"}}}}]}}"#
        );
        for body in [openai, anthropic] {
            let rest = body.len() - picture.len();
            assert_eq!(
                estimate_provider_request(body.as_bytes()).ok(),
                Some(estimate_tokens(rest) + crate::image_result::TOKEN_ESTIMATE),
                "{body:.80}"
            );
        }
        // A short value after the marker is not an image: its bytes count.
        let short = r#"{"data":"abc"}"#;
        assert_eq!(
            estimate_provider_request(short.as_bytes()).ok(),
            Some(estimate_tokens(short.len()))
        );
    }

    /// A body that defers tools counts their definitions at the rate of the
    /// deferral (3/8 token a byte), the rest at a quarter.
    #[test]
    fn the_tools_of_a_deferring_body_count_like_the_deferral_counts_them() {
        let tools = json!([
            {"type": "function", "function": {"name": "call_tool", "description": "d".repeat(900)}},
            {"type": "function", "function": {"name": "other", "description": "d".repeat(900)}}
        ]);
        let tools_text = tools.to_string();
        let body = format!(r#"{{"messages":[],"tools":{tools_text}}}"#);
        let rest = body.len() - tools_text.len();
        assert_eq!(
            estimate_provider_request(body.as_bytes()).ok(),
            Some(estimate_tokens(rest) + crate::tool_deferral::definition_tokens(tools_text.len()))
        );
    }

    /// Every definition sent (no `read_tools`, no `call_tool`): the numbers
    /// of before the change, the whole body over four.
    #[test]
    fn a_body_that_defers_nothing_counts_as_before() {
        let tools = json!([{"type": "function", "function": {"name": "t", "description": "d".repeat(900)}}]);
        let body = format!(r#"{{"messages":[],"tools":{tools}}}"#);
        assert_eq!(
            estimate_provider_request(body.as_bytes()).ok(),
            Some(estimate_tokens(body.len()))
        );
    }

    /// A description with the image marker and a long base64 text is no image,
    /// and it must not make the estimate underflow.
    #[test]
    fn a_tool_description_with_base64_is_no_image_and_cannot_underflow() {
        let long = "A".repeat(5_000);
        let tools = json!([{"type": "function", "function": {"name": "t", "description": format!("see data:x;base64,{long}")}}]);
        let body = format!(r#"{{"messages":[],"tools":{tools}}}"#);
        assert_eq!(
            estimate_provider_request(body.as_bytes()).ok(),
            Some(estimate_tokens(body.len()))
        );
        // A real image in the messages is still counted once.
        let long = "A".repeat(200_000);
        let image = format!(r#"{{"messages":[{{"data":"{long}"}}],"tools":{tools}}}"#);
        let counted = estimate_provider_request(image.as_bytes()).expect("estimate");
        assert!(counted < estimate_tokens(image.len()));
    }

    pub fn limits(window: u32, output: u32) -> ModelContextLimits {
        ModelContextLimits {
            context_window_tokens: window,
            max_output_tokens: output,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools: false,
        }
    }

    #[test]
    fn presets_reserve_output_inside_the_combined_window() {
        for (window, output, mode, total, before_margin) in [
            (1_000_000, 128_000, "balanced", 272_000, 144_000),
            (1_000_000, 128_000, "full", 1_000_000, 872_000),
            (400_000, 64_000, "full", 400_000, 336_000),
            (128_000, 16_000, "balanced", 128_000, 112_000),
        ] {
            let settings = json!({"budget_mode": mode}).as_object().unwrap().clone();
            let budget = RequestContextBudget::resolve(
                Some(limits(window, output)),
                &settings,
                Some(output),
            )
            .unwrap()
            .unwrap();
            assert_eq!(budget.total_tokens, total);
            assert_eq!(budget.input_limit + budget.margin_tokens, before_margin);
            assert_eq!(budget.output_reservation, output);
        }
    }

    #[test]
    fn explicit_limit_smaller_output_and_input_only_limit_remain_distinct() {
        let settings = json!({"max_context_tokens": 64_000})
            .as_object()
            .unwrap()
            .clone();
        let budget =
            RequestContextBudget::resolve(Some(limits(1_000_000, 128_000)), &settings, Some(4_000))
                .unwrap()
                .unwrap();
        assert_eq!(budget.total_tokens, 64_000);
        assert_eq!(budget.input_limit + budget.margin_tokens, 60_000);
        let mut constrained = limits(1_000_000, 128_000);
        constrained.max_input_tokens = Some(32_000);
        assert_eq!(
            budget
                .for_model(constrained, Some(4_000))
                .unwrap()
                .input_limit,
            32_000
        );
    }

    #[test]
    fn child_model_recomputes_full_capacity_and_reserves_its_own_output() {
        let settings = json!({"budget_mode": "full"}).as_object().unwrap().clone();
        let parent =
            RequestContextBudget::resolve(Some(limits(1_000_000, 128_000)), &settings, None)
                .unwrap()
                .unwrap();
        let child = parent.for_model(limits(400_000, 64_000), None).unwrap();
        assert_eq!(child.total_tokens, 400_000);
        assert_eq!(child.input_limit + child.margin_tokens, 398_976);
    }

    #[test]
    fn compaction_pressure_uses_each_request_capacity_and_transport_limit() {
        let parent = RequestContextBudget::resolve(
            Some(limits(1_000_000, 128_000)),
            &Map::new(),
            Some(64_000),
        )
        .unwrap()
        .unwrap();
        let child = parent.for_model(limits(128_000, 16_000), None).unwrap();
        assert_eq!(parent.compaction_trigger(), 184_752);
        assert_eq!(parent.compaction_target(), 30_792);
        assert_eq!(child.compaction_trigger(), 113_127);
        assert_eq!(child.compaction_target(), 18_854);

        let request = RequestContextUsage {
            budget: parent,
            estimated_input: 115_000,
            request_bytes: 400_000,
            request_byte_limit: 1_048_576,
        };
        assert!(!request.needs_compaction());
        assert!(
            RequestContextUsage {
                budget: child,
                ..request
            }
            .needs_compaction()
        );
        assert!(request.fits());
        request.check().unwrap();
        let too_many_bytes = RequestContextUsage {
            request_byte_limit: 399_999,
            ..request
        };
        assert!(too_many_bytes.needs_compaction());
        assert!(!too_many_bytes.fits());
        assert_eq!(
            too_many_bytes.check().unwrap_err().code,
            "model_request_bytes_exceeded"
        );
        assert!(
            !RequestContextUsage {
                estimated_input: u64::from(parent.input_limit) + 1,
                ..request
            }
            .fits()
        );

        for capacity in 1..100 {
            let tiny = RequestContextBudget {
                input_limit: capacity,
                ..parent
            };
            assert!(tiny.compaction_trigger() > 0);
            assert!(tiny.compaction_target() < tiny.compaction_trigger());
        }
    }

    #[test]
    fn fallback_limits_never_claim_full_capacity() {
        let mut fallback = limits(128_000, 16_000);
        fallback.context_window_fallback = true;
        fallback.max_output_fallback = true;
        let full = json!({"budget_mode": "full"}).as_object().unwrap().clone();
        assert!(RequestContextBudget::resolve(Some(fallback), &full, None).is_err());
        assert!(RequestContextBudget::resolve(None, &full, None).is_err());
        // A known user cap supersedes an unknown output maximum's fallback.
        let balanced = RequestContextBudget::resolve(Some(fallback), &Map::new(), Some(32_000))
            .unwrap()
            .unwrap();
        assert_eq!(balanced.output_reservation, 32_000);
        assert!(
            RequestContextBudget::resolve(None, &Map::new(), None)
                .unwrap()
                .is_none()
        );
    }

    #[test]
    fn invalid_limits_and_exhausted_input_are_refused_without_underflow() {
        for model in [limits(0, 1), limits(16_000, 16_000), limits(1_000, 500)] {
            assert!(RequestContextBudget::resolve(Some(model), &Map::new(), None).is_err());
        }
        assert!(
            RequestContextBudget::resolve(Some(limits(128_000, 16_000)), &Map::new(), Some(32_000))
                .is_err()
        );
        for settings in [
            json!({"budget_mode":"invented"}),
            json!({"max_context_tokens":-1}),
            json!({"max_context_tokens":1.5}),
        ] {
            assert!(
                RequestContextBudget::resolve(
                    Some(limits(128_000, 16_000)),
                    settings.as_object().unwrap(),
                    None
                )
                .is_err()
            );
        }
    }

    #[test]
    fn input_boundary_includes_margin_and_does_not_accumulate_request_usage() {
        let budget = RequestContextBudget::resolve(Some(limits(8_000, 4_000)), &Map::new(), None)
            .unwrap()
            .unwrap();
        let exact = vec![b'x'; budget.input_limit as usize * 4];
        for _ in 0..10 {
            budget.check_provider_request(&exact).unwrap();
        }
        let mut over = exact;
        over.push(b'x');
        let error = budget.check_provider_request(&over).unwrap_err();
        assert_eq!(error.code, "context_budget_exceeded");
        assert!(!error.is_retryable());
    }

    /// The agent page says whether what is kept ready fits the model from the
    /// input limit it works out itself for the agent being edited (ADR-0073,
    /// `resolveInputLimit`). This test reads the fixture its test reads, so
    /// the page gives the number the worker's budget resolves for the same
    /// model numbers, selected output and context settings.
    #[test]
    fn the_input_limit_the_page_works_out_is_the_one_the_worker_resolves() {
        const FIXTURE: &str = include_str!("../testdata/input_limits.json");
        let fixture: serde_json::Value = serde_json::from_str(FIXTURE).expect("fixture");
        let number = |case: &serde_json::Value, key: &str| {
            case[key]
                .as_u64()
                .map(|value| u32::try_from(value).expect("fits"))
        };
        let resolve = |case: &serde_json::Value| {
            let limits = ModelContextLimits {
                context_window_tokens: number(case, "context_window").expect("window"),
                max_output_tokens: number(case, "max_output").expect("output"),
                context_window_fallback: case["context_window_fallback"].as_bool().expect("flag"),
                max_output_fallback: case["max_output_fallback"].as_bool().expect("flag"),
                max_input_tokens: number(case, "max_input"),
                send_all_tools: false,
            };
            let mut settings = serde_json::Map::new();
            if let Some(mode) = case["budget_mode"].as_str() {
                settings.insert("budget_mode".to_owned(), mode.into());
            }
            if let Some(tokens) = number(case, "max_context_tokens") {
                settings.insert("max_context_tokens".to_owned(), tokens.into());
            }
            RequestContextBudget::resolve(Some(limits), &settings, number(case, "selected_output"))
        };
        let cases = fixture["cases"].as_array().expect("cases");
        assert_ne!(cases.len(), 0);
        for case in cases {
            let budget = resolve(case).expect("a valid budget").expect("a budget");
            assert_eq!(
                u64::from(budget.input_limit),
                case["input_limit"].as_u64().expect("expected"),
                "{}",
                case["name"]
            );
        }
        let invalid = fixture["invalid"].as_array().expect("invalid");
        assert_ne!(invalid.len(), 0);
        for case in invalid {
            assert!(resolve(case).is_err(), "{}", case["name"]);
        }
    }
}
