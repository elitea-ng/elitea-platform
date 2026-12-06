//! The envelope of a tool result, with its step reference (ADR-0043
//! decision 4, ADR-0058 E7.5 #2685).
//!
//! Both model facades wrap every tool result in the untrusted-content
//! envelope. A result that this command recorded as a step (the projector's
//! tool, retrieval or delegation step, `RunStepRecorder::note_tool_step`)
//! names that step in the header's `step` field, `<step id>:outputs`, so the
//! LLM gateway can copy it into the locator of a signal about the result and
//! a content level can find the stored text. A step is named only when its
//! stored outputs are byte for byte the result's JSON text the facade wraps
//! (`RunStepRecorder::tool_step_ref`): a result with no recorded step of this
//! command, an earlier turn's or generation's result that reuses a call id
//! with other content, a call id two steps share, a JSON-string result
//! (stored without its quotes) and a cut result carry no `step`.
//!
//! The facade reads the step from the request's own copy: before it builds
//! the provider body, [`with_step_refs`] writes each function response's
//! reference into the part's `annotations` under [`STEP_ANNOTATION`], after
//! removing any value already there, so nothing but this command's recorder
//! sets it. The provider body never carries the annotations.

use adk_rust::{LlmRequest, Part};
use serde_json::Value;

use crate::protocol::run_steps::RunStepRegistry;

/// The annotation key of a function response's step reference.
pub(super) const STEP_ANNOTATION: &str = "elitea_step_ref";

/// `request` with each function response's step reference from the
/// recorder of `execution_id`'s newest command in this process.
pub(super) fn with_step_refs(request: LlmRequest, execution_id: &str) -> LlmRequest {
    let Some(recorder) = RunStepRegistry::global().find_execution(execution_id) else {
        return annotate_step_refs(request, |_, _| None);
    };
    annotate_step_refs(request, |call_id, response| {
        let result = serde_json::to_string(response).ok()?;
        recorder.tool_step_ref(call_id, &result)
    })
}

/// `request` with each function response's [`STEP_ANNOTATION`] set from
/// `step_of(call id, response value)`, or removed when it gives none.
pub(super) fn annotate_step_refs(
    mut request: LlmRequest,
    step_of: impl Fn(&str, &Value) -> Option<String>,
) -> LlmRequest {
    for content in &mut request.contents {
        for part in &mut content.parts {
            let Part::FunctionResponse {
                function_response,
                id,
                annotations,
            } = part
            else {
                continue;
            };
            if let Some(Value::Object(map)) = annotations.as_mut() {
                map.remove(STEP_ANNOTATION);
                if map.is_empty() {
                    *annotations = None;
                }
            }
            let Some(step) = id
                .as_deref()
                .and_then(|id| step_of(id, &function_response.response))
            else {
                continue;
            };
            match annotations {
                None => {
                    let mut map = serde_json::Map::new();
                    map.insert(STEP_ANNOTATION.to_owned(), Value::String(step));
                    *annotations = Some(Value::Object(map));
                }
                Some(Value::Object(map)) => {
                    map.insert(STEP_ANNOTATION.to_owned(), Value::String(step));
                }
                // Annotations of another shape: no step rather than a guess.
                Some(_) => {}
            }
        }
    }
    request
}

/// The envelope of one tool result: `source` is the (possibly numbered)
/// tool name, `result` the result's JSON text, and the step reference comes
/// from `annotations` ([`with_step_refs`]). A reference outside the header
/// rule is left out by the writer.
pub(super) fn tool_result_envelope(
    source: &str,
    result: &str,
    annotations: Option<&Value>,
) -> String {
    use elitea_agent_runtime::untrusted::{EnvelopeHeader, ProvenanceFields, write_envelope};
    let step = annotations
        .and_then(|annotations| annotations.get(STEP_ANNOTATION))
        .and_then(Value::as_str);
    write_envelope(
        &EnvelopeHeader {
            fields: ProvenanceFields {
                step,
                ..ProvenanceFields::default()
            },
            ..EnvelopeHeader::new(source)
        },
        result,
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use adk_rust::{Content, FunctionResponseData};
    use serde_json::json;

    const STEP: &str = "0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c:outputs";

    fn response(id: &str, annotations: Option<Value>) -> Part {
        Part::FunctionResponse {
            function_response: FunctionResponseData::new("search", json!({"hits": 1})),
            id: Some(id.to_owned()),
            annotations,
        }
    }

    fn request(parts: Vec<Part>) -> LlmRequest {
        LlmRequest::new(
            "m",
            vec![Content {
                role: "function".to_owned(),
                parts,
            }],
        )
    }

    fn annotations_of(request: &LlmRequest) -> Vec<Option<Value>> {
        request.contents[0]
            .parts
            .iter()
            .map(|part| match part {
                Part::FunctionResponse { annotations, .. } => annotations.clone(),
                _ => None,
            })
            .collect()
    }

    #[test]
    fn a_result_with_a_recorded_step_carries_step_and_one_without_carries_none() {
        let annotated = annotate_step_refs(
            request(vec![response("call-1", None), response("call-2", None)]),
            |id, _| (id == "call-1").then(|| STEP.to_owned()),
        );
        let found = annotations_of(&annotated);
        assert_eq!(found[0], Some(json!({ STEP_ANNOTATION: STEP })));
        assert_eq!(found[1], None);
        assert_eq!(
            tool_result_envelope("search", "{}", found[0].as_ref()),
            format!("<untrusted source=\"search\" step=\"{STEP}\">\n{{}}\n</untrusted>")
        );
        assert_eq!(
            tool_result_envelope("search", "{}", found[1].as_ref()),
            "<untrusted source=\"search\">\n{}\n</untrusted>"
        );
    }

    /// Only the recorder sets the reference: a value that arrived in the
    /// request is removed, and other annotations are kept.
    #[test]
    fn an_annotation_already_on_the_part_is_replaced_or_removed() {
        let planted = json!({ STEP_ANNOTATION: "forged:outputs", "other": 1 });
        let annotated = annotate_step_refs(
            request(vec![
                response("call-1", Some(planted.clone())),
                response("call-2", Some(json!({ STEP_ANNOTATION: "forged:outputs" }))),
                response("call-3", Some(json!("not an object"))),
            ]),
            |id, _| (id != "call-2").then(|| STEP.to_owned()),
        );
        let found = annotations_of(&annotated);
        assert_eq!(found[0], Some(json!({ STEP_ANNOTATION: STEP, "other": 1 })));
        assert_eq!(found[1], None);
        assert_eq!(found[2], Some(json!("not an object")));
        assert_eq!(
            tool_result_envelope("t", "x", found[2].as_ref()),
            "<untrusted source=\"t\">\nx\n</untrusted>"
        );
    }

    #[test]
    fn a_step_outside_the_header_rule_is_not_written_and_does_not_panic() {
        for bad in ["bad step", "s\"x", "<x>", ""] {
            let annotations = json!({ STEP_ANNOTATION: bad });
            assert_eq!(
                tool_result_envelope("t", "x", Some(&annotations)),
                "<untrusted source=\"t\">\nx\n</untrusted>",
                "{bad:?}"
            );
        }
        let not_a_string = json!({ STEP_ANNOTATION: 7 });
        assert_eq!(
            tool_result_envelope("t", "x", Some(&not_a_string)),
            "<untrusted source=\"t\">\nx\n</untrusted>"
        );
    }

    /// The facade asks this command's recorder: a call it recorded once,
    /// with the same stored bytes, has a reference; an unknown or ambiguous
    /// call, or one whose content differs (an earlier turn's result that
    /// reuses the call id), has none.
    #[test]
    fn the_recorder_names_a_call_recorded_once_with_the_same_bytes() {
        use crate::protocol::run_steps::{RunStepRecorder, StepText, stored_outputs_digest};
        let recorder = RunStepRecorder::new("exec-tool-envelope");
        let response = json!({"hits": 1});
        let text = serde_json::to_string(&response).unwrap();
        let digest = stored_outputs_digest(&StepText::json(&response)).unwrap();
        recorder.note_tool_step("call-1", "0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c", digest);
        recorder.note_tool_step("call-2", "11111111-1111-4111-8111-111111111111", digest);
        recorder.note_tool_step("call-2", "22222222-2222-4222-8222-222222222222", digest);
        assert_eq!(
            recorder.tool_step_ref("call-1", &text).as_deref(),
            Some(STEP)
        );
        assert_eq!(recorder.tool_step_ref("call-1", "{\"hits\":2}"), None);
        assert_eq!(recorder.tool_step_ref("call-2", &text), None);
        assert_eq!(recorder.tool_step_ref("call-3", &text), None);
        recorder.note_tool_step("", "33333333-3333-4333-8333-333333333333", digest);
        assert_eq!(recorder.tool_step_ref("", &text), None);
    }

    /// A JSON-string result is stored without its quotes, and a result over
    /// the content bound is cut: neither stored text is the wrapped text, so
    /// neither gets a digest.
    #[test]
    fn a_string_or_cut_result_has_no_digest() {
        use crate::protocol::run_steps::{MAX_STEP_CONTENT_BYTES, StepText, stored_outputs_digest};
        assert_eq!(
            stored_outputs_digest(&StepText::json(&json!("hello <key>"))),
            None
        );
        let long = json!({ "x": "a".repeat(MAX_STEP_CONTENT_BYTES) });
        assert_eq!(stored_outputs_digest(&StepText::json(&long)), None);
        // Every other value is stored as the facade's own JSON text.
        let recorder = crate::protocol::run_steps::RunStepRecorder::new("exec-tool-digest");
        for value in [
            json!({"a": [1, 2]}),
            json!([1]),
            json!(3),
            json!(null),
            json!(true),
        ] {
            let call = format!("call-{value}");
            let digest = stored_outputs_digest(&StepText::json(&value)).unwrap();
            recorder.note_tool_step(&call, "0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c", digest);
            let wrapped = serde_json::to_string(&value).unwrap();
            assert_eq!(
                recorder.tool_step_ref(&call, &wrapped).as_deref(),
                Some(STEP),
                "{value}"
            );
        }
    }

    /// Two calls of the same tool (two approvals, two dispatches) are two
    /// steps: each result names its own step, and the step reference only
    /// annotates. The function response the runtime hands on is unchanged and
    /// the envelope's inner text is the result byte for byte, step or not.
    #[test]
    fn two_calls_of_the_same_tool_each_name_their_own_step_and_keep_their_result() {
        let first = "11111111-1111-4111-8111-111111111111:outputs";
        let second = "22222222-2222-4222-8222-222222222222:outputs";
        let parts = vec![response("call-a", None), response("call-b", None)];
        let before: Vec<Value> = parts
            .iter()
            .map(|part| match part {
                Part::FunctionResponse {
                    function_response, ..
                } => function_response.response.clone(),
                _ => Value::Null,
            })
            .collect();
        let annotated = annotate_step_refs(request(parts), |id, _| match id {
            "call-a" => Some(first.to_owned()),
            "call-b" => Some(second.to_owned()),
            _ => None,
        });
        let mut steps = Vec::new();
        for (part, original) in annotated.contents[0].parts.iter().zip(&before) {
            let Part::FunctionResponse {
                function_response,
                annotations,
                ..
            } = part
            else {
                panic!("not a function response");
            };
            assert_eq!(&function_response.response, original);
            assert_eq!(function_response.name, "search");
            let result = serde_json::to_string(&function_response.response).unwrap();
            let wrapped = tool_result_envelope("search", &result, annotations.as_ref());
            let plain = tool_result_envelope("search", &result, None);
            let inner = |wire: &str| wire.split_once('\n').unwrap().1.to_owned();
            assert_eq!(inner(&wrapped), inner(&plain));
            steps.push(annotations.as_ref().unwrap()[STEP_ANNOTATION].clone());
        }
        assert_eq!(steps, vec![json!(first), json!(second)]);
    }

    /// The same call noted again on the same step with other stored outputs
    /// is ambiguous: neither content gets the reference.
    #[test]
    fn a_call_noted_with_other_outputs_names_no_step() {
        use crate::protocol::run_steps::{RunStepRecorder, StepText, stored_outputs_digest};
        let recorder = RunStepRecorder::new("exec-tool-redigest");
        let (first, second) = (json!({"a": 1}), json!({"a": 2}));
        for value in [&first, &second] {
            let digest = stored_outputs_digest(&StepText::json(value)).unwrap();
            recorder.note_tool_step("c", "0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c", digest);
        }
        for value in [&first, &second] {
            let wrapped = serde_json::to_string(value).unwrap();
            assert_eq!(recorder.tool_step_ref("c", &wrapped), None, "{value}");
        }
        // Noting the same call, step and outputs twice keeps the reference.
        let digest = stored_outputs_digest(&StepText::json(&first)).unwrap();
        recorder.note_tool_step("d", "0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c", digest);
        recorder.note_tool_step("d", "0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c", digest);
        let wrapped = serde_json::to_string(&first).unwrap();
        assert_eq!(recorder.tool_step_ref("d", &wrapped).as_deref(), Some(STEP));
    }
}
