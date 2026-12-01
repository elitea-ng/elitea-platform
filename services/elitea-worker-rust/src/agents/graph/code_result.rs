//! Project untrusted adapter output into one atomic, typed graph update.

#![allow(dead_code)] // Bound by the admitted Code runtime during graph assembly.

use std::collections::BTreeMap;

use serde::Deserialize;
use serde_json::{Value, json};

use super::code_state::{CodeStateBoundary, CodeStateError};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Receipt {
    revision: u8,
    status: String,
    exit_code: Option<i32>,
    stdout: String,
    stderr: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct AdapterResult {
    revision: u8,
    result: Value,
}

/// The program's result from a supervisor receipt: exactly a completed run
/// that exited zero, whose stdout is exactly the adapter's revisioned
/// envelope. Stderr is diagnostic data, never read into a result. Shared by
/// the Code node projection and the `data_analysis` code tool.
pub(super) fn parse_receipt(bytes: &[u8]) -> Result<Value, CodeStateError> {
    parse_receipt_detailed(bytes).map_err(|error| match error {
        ReceiptError::TooLarge => CodeStateError::SizeLimit,
        ReceiptError::Malformed | ReceiptError::ProgramFailed { .. } => {
            CodeStateError::MalformedResult
        }
    })
}

/// Why a receipt holds no result.
pub(super) enum ReceiptError {
    /// The receipt, or a completed run's result, is over its size bound.
    TooLarge,
    /// Not the supervisor's receipt.
    Malformed,
    /// The run did not complete with exit code zero: the program failed. Its
    /// stderr rides along as diagnostic text for the caller to bound.
    ProgramFailed { stderr: String },
}

/// [`parse_receipt`] with the cause kept. The run's status is read BEFORE any
/// size judgement, so a failed run that wrote a great deal to stderr is "the
/// program failed", never "the result is too large".
pub(super) fn parse_receipt_detailed(bytes: &[u8]) -> Result<Value, ReceiptError> {
    parse_receipt_captured(bytes).map(|(result, _)| result)
}

/// [`parse_receipt_detailed`], with the program's stderr kept: the sandbox's
/// adapters send what a program prints there (JavaScript and TypeScript
/// `console.log`, a Rust program's stdout), so a completed run's stderr is
/// its printed output. The caller bounds it.
pub(super) fn parse_receipt_captured(bytes: &[u8]) -> Result<(Value, String), ReceiptError> {
    let receipt: Receipt = match serde_json::from_slice(bytes) {
        Ok(receipt) => receipt,
        Err(_) if bytes.len() > 512 * 1024 => return Err(ReceiptError::TooLarge),
        Err(_) => return Err(ReceiptError::Malformed),
    };
    if receipt.revision != 1 {
        return Err(ReceiptError::Malformed);
    }
    if receipt.status != "completed" || receipt.exit_code != Some(0) {
        return Err(ReceiptError::ProgramFailed {
            stderr: receipt.stderr,
        });
    }
    if bytes.len() > 512 * 1024 || receipt.stdout.len() > 256 * 1024 + 64 {
        return Err(ReceiptError::TooLarge);
    }
    let printed = receipt.stderr;
    let adapter: AdapterResult =
        serde_json::from_str(&receipt.stdout).map_err(|_| ReceiptError::Malformed)?;
    if adapter.revision != 1 {
        return Err(ReceiptError::Malformed);
    }
    Ok((adapter.result, printed))
}

/// Message content is constructed here; user JSON cannot supply message roles,
/// tool calls, checkpoint metadata, or runtime control fields.
pub(super) fn project_code_receipt(
    bytes: &[u8],
    boundary: &CodeStateBoundary,
    outputs: &[String],
    structured: bool,
) -> Result<BTreeMap<String, Value>, CodeStateError> {
    let result = parse_receipt(bytes)?;
    let result_bytes = serde_json::to_vec(&result).map_err(|_| CodeStateError::MalformedResult)?;
    if outputs.len() > 256 || result_bytes.len() > 512 * 1024 {
        return Err(CodeStateError::SizeLimit);
    }
    let mut updates = BTreeMap::new();
    let mut structured_list_result = None;
    if structured {
        let value = match &result {
            Value::String(text) => {
                serde_json::from_str(text).map_err(|_| CodeStateError::MalformedResult)?
            }
            value => value.clone(),
        };
        match value {
            Value::Object(values) => {
                if values.len() > 256 {
                    return Err(CodeStateError::SizeLimit);
                }
                let fallback_keys = outputs
                    .iter()
                    .filter(|key| key.as_str() != "messages" && !values.contains_key(key.as_str()))
                    .count();
                if result_bytes
                    .len()
                    .saturating_mul(fallback_keys)
                    .saturating_add(result_bytes.len())
                    > 512 * 1024
                {
                    return Err(CodeStateError::SizeLimit);
                }
                for key in outputs
                    .iter()
                    .filter(|key| key.as_str() != "messages" && !values.contains_key(key.as_str()))
                {
                    updates.insert(key.clone(), result.clone());
                }
                updates.extend(values);
            }
            Value::Array(values) => {
                let non_message = outputs
                    .iter()
                    .filter(|key| key.as_str() != "messages")
                    .count();
                if result_bytes
                    .len()
                    .saturating_mul(non_message.max(1))
                    .saturating_add(result_bytes.len())
                    > 512 * 1024
                {
                    return Err(CodeStateError::SizeLimit);
                }
                for key in outputs.iter().filter(|key| key.as_str() != "messages") {
                    updates.insert(key.clone(), result.clone());
                }
                // Unlike legacy Python state, the graph's built-in result
                // channel is a string. Project lists as JSON text here; never
                // allow an arbitrary object to write this reserved channel.
                structured_list_result = Some(
                    serde_json::to_string(&values).map_err(|_| CodeStateError::MalformedResult)?,
                );
            }
            _ => return Err(CodeStateError::MalformedResult),
        }
    } else {
        if result_bytes.len().saturating_mul(outputs.len().max(1)) > 512 * 1024 {
            return Err(CodeStateError::SizeLimit);
        }
        // The legacy adapter returns {result: value}; ordinary output destinations
        // receive that value, rather than treating its object keys as authority.
        for key in outputs.iter().filter(|key| key.as_str() != "messages") {
            updates.insert(key.clone(), result.clone());
        }
    }
    let encoded = serde_json::to_vec(&updates).map_err(|_| CodeStateError::MalformedResult)?;
    // Validate the original selection too, including duplicates and messages.
    let mut updates = boundary.validate_updates(&encoded, outputs, structured)?;
    if let Some(result) = structured_list_result {
        updates.insert("result".to_owned(), Value::String(result));
    }
    if outputs.is_empty() || outputs.iter().any(|key| key == "messages") {
        let content =
            serde_json::to_string(&result).map_err(|_| CodeStateError::MalformedResult)?;
        updates.insert(
            "messages".to_owned(),
            json!([{"role":"assistant", "content":content}]),
        );
    }
    Ok(updates)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn boundary() -> CodeStateBoundary {
        CodeStateBoundary::new(&BTreeMap::from([
            ("count".into(), "int".into()),
            ("payload".into(), "dict".into()),
        ]))
        .unwrap()
    }

    fn receipt(result: &Value) -> Vec<u8> {
        serde_json::to_vec(&json!({"revision":1,"status":"completed","exit_code":0,
            "stdout":json!({"revision":1,"result":result}).to_string(),
            "stderr":"private diagnostic"}))
        .unwrap()
    }

    #[test]
    fn ordinary_output_maps_whole_result_and_constructs_only_assistant_messages() {
        let result = json!({"count":7});
        let update = project_code_receipt(
            &receipt(&result),
            &boundary(),
            &["payload".into(), "messages".into()],
            false,
        )
        .unwrap();
        assert_eq!(update["payload"], result);
        assert_eq!(
            update["messages"],
            json!([{"role":"assistant","content":"{\"count\":7}"}])
        );
        assert_eq!(update.len(), 2);
    }

    #[test]
    fn structured_output_is_atomic_and_cannot_replace_control_state() {
        for result in [
            json!({"count":7,"session_id":"attacker"}),
            json!({"count":7,"messages":[]}),
            json!({"count":"wrong type"}),
        ] {
            assert!(project_code_receipt(&receipt(&result), &boundary(), &[], true).is_err());
        }
        let updates = project_code_receipt(
            &receipt(&json!({"count":7})),
            &boundary(),
            &["count".into()],
            true,
        )
        .unwrap();
        assert_eq!(updates, BTreeMap::from([("count".into(), json!(7))]));
    }

    #[test]
    fn structured_json_string_preserves_named_projection() {
        for value in [json!({"count":7}), json!("{\"count\":7}")] {
            let updates = project_code_receipt(&receipt(&value), &boundary(), &[], true).unwrap();
            assert_eq!(updates["count"], 7);
        }
        let updates =
            project_code_receipt(&receipt(&json!([1, 2])), &boundary(), &[], true).unwrap();
        assert_eq!(updates["result"], "[1,2]");
    }

    #[test]
    fn failed_or_ambiguous_receipts_never_become_updates() {
        let valid = receipt(&json!(7));
        for field in ["status", "exit_code", "revision", "stdout"] {
            let mut value: Value = serde_json::from_slice(&valid).unwrap();
            value[field] = Value::Null;
            assert!(
                project_code_receipt(
                    &serde_json::to_vec(&value).unwrap(),
                    &boundary(),
                    &["count".into()],
                    false
                )
                .is_err()
            );
        }
        assert!(
            project_code_receipt(
                &valid,
                &boundary(),
                &["count".into(), "count".into()],
                false
            )
            .is_err()
        );
    }

    #[test]
    fn repeated_outputs_are_bounded_before_cloning_large_values() {
        let bytes = receipt(&json!({"text":"x".repeat(200_000)}));
        let outputs = vec!["payload".into(); 4];
        assert_eq!(
            project_code_receipt(&bytes, &boundary(), &outputs, false),
            Err(CodeStateError::SizeLimit)
        );
    }

    #[test]
    fn structured_multi_output_projects_without_false_size_multiplication() {
        let keys: Vec<String> = (0..7).map(|i| format!("k{i}")).collect();
        let types: BTreeMap<String, String> =
            keys.iter().map(|k| (k.clone(), "str".into())).collect();
        let multi_boundary = CodeStateBoundary::new(&types).unwrap();
        let mut obj = serde_json::Map::new();
        for k in &keys {
            obj.insert(k.clone(), json!("a".repeat(15_000)));
        }
        // ~105 KiB object * 7 outputs would falsely exceed 512 KiB under naive multiplication,
        // even though each output receives only its own 15 KiB field.
        let updates =
            project_code_receipt(&receipt(&Value::Object(obj)), &multi_boundary, &keys, true)
                .expect("structured 7-output projection under 512 KiB must succeed");
        assert_eq!(updates.len(), 7);
        for k in &keys {
            assert_eq!(updates[k].as_str().map(str::len), Some(15_000));
        }
    }

    #[test]
    fn structured_output_enforces_size_limit_and_missing_key_amplification() {
        let types = BTreeMap::from([
            ("a".into(), "str".into()),
            ("b".into(), "dict".into()),
            ("c".into(), "dict".into()),
            ("d".into(), "dict".into()),
        ]);
        let limit_boundary = CodeStateBoundary::new(&types).unwrap();
        // Total result > 512 KiB still fails closed.
        let oversized = receipt(&json!({"a": "x".repeat(530 * 1024)}));
        assert_eq!(
            project_code_receipt(&oversized, &limit_boundary, &["a".into()], true),
            Err(CodeStateError::SizeLimit)
        );
        // Object missing declared keys b, c, d clones full 200 KiB object into each -> > 512 KiB -> SizeLimit.
        let ampl = receipt(&json!({"a": "x".repeat(200_000)}));
        assert_eq!(
            project_code_receipt(
                &ampl,
                &limit_boundary,
                &["a".into(), "b".into(), "c".into(), "d".into()],
                true
            ),
            Err(CodeStateError::SizeLimit)
        );
    }

    #[test]
    fn structured_object_key_limit_and_array_amplification_are_bounded() {
        let keys_256: Vec<String> = (0..256).map(|i| format!("k{i}")).collect();
        let types_256: BTreeMap<String, String> =
            keys_256.iter().map(|k| (k.clone(), "str".into())).collect();
        let boundary_256 = CodeStateBoundary::new(&types_256).unwrap();
        let mut obj_256 = serde_json::Map::new();
        for k in &keys_256 {
            obj_256.insert(k.clone(), json!("x"));
        }
        let updates = project_code_receipt(
            &receipt(&Value::Object(obj_256.clone())),
            &boundary_256,
            &keys_256,
            true,
        )
        .expect("256-key structured object within 512 KiB must succeed");
        assert_eq!(updates.len(), 256);

        let mut obj_257 = obj_256;
        obj_257.insert("k256".into(), json!("x"));
        assert_eq!(
            project_code_receipt(
                &receipt(&Value::Object(obj_257)),
                &boundary_256,
                &["k0".into()],
                true,
            ),
            Err(CodeStateError::SizeLimit)
        );

        let arr_boundary = CodeStateBoundary::new(&BTreeMap::from([
            ("list_a".into(), "list".into()),
            ("list_b".into(), "list".into()),
        ]))
        .unwrap();
        let large_arr = receipt(&json!(["a".repeat(200_000)]));
        let single_arr = project_code_receipt(&large_arr, &arr_boundary, &["list_a".into()], true)
            .expect("single ~200 KiB array output (+ result string = ~400 KiB) must succeed");
        assert!(single_arr.contains_key("list_a"));
        assert!(single_arr.contains_key("result"));
        assert_eq!(
            project_code_receipt(
                &large_arr,
                &arr_boundary,
                &["list_a".into(), "list_b".into()],
                true,
            ),
            Err(CodeStateError::SizeLimit)
        );
    }
}
