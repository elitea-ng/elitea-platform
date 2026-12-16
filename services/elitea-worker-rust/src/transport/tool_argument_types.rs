//! Tool-call arguments a provider returned as JSON text (#3927).
//!
//! A model served behind `/llm/v1/responses` by some `OpenAI`-compatible
//! servers comes back with every parameter of a tool call as a string: vLLM's
//! XML tool-call parsers (Qwen's `qwen3_coder` among them) type a parameter
//! from the request's tool list, and on the Responses API they do not find the
//! tool there, so `{"questions": [...]}` arrives as
//! `{"questions": "[...]"}`. The same model on `chat/completions` types it.
//! A string where the tool declared an array, an object, a number or a
//! boolean is never a valid value for that parameter, so the facade decodes
//! it back when the text is JSON of a declared type. A parameter that accepts
//! a string keeps the text it was given.

use std::collections::HashMap;

use serde_json::Value;

/// How deep `declared_types` follows `$ref`, `anyOf`, `oneOf` and `allOf`.
const MAX_SCHEMA_DEPTH: usize = 8;

/// For each tool, the JSON types of its top-level parameters that do not
/// accept a string.
#[derive(Clone, Debug, Default)]
pub(crate) struct DeclaredArgumentTypes {
    by_tool: HashMap<String, HashMap<String, Vec<String>>>,
}

/// What [`DeclaredArgumentTypes::decode`] did with one call's arguments.
#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
pub(crate) struct DecodeOutcome {
    /// Text arguments read back as a value of a declared type.
    pub(crate) decoded: usize,
    /// Text arguments for a parameter that accepts no string, left as text
    /// because they were not a value of a declared type.
    pub(crate) undecodable: usize,
}

impl DeclaredArgumentTypes {
    /// Read from the request's tool declarations: the `type` of each
    /// `parameters.properties` entry, through a local `$ref` and the branches
    /// of `anyOf`, `oneOf` and `allOf` (the form of an optional list or a
    /// nested model). A parameter with a branch that names no type is left
    /// out: it may accept a string.
    #[must_use]
    pub(crate) fn from_declarations(tools: &HashMap<String, Value>) -> Self {
        let by_tool = tools
            .iter()
            .filter_map(|(tool, declaration)| {
                let root = declaration.get("parameters")?;
                let properties = root.get("properties")?.as_object()?;
                let declared = properties
                    .iter()
                    .filter_map(|(parameter, schema)| {
                        let types = declared_types(schema, root, 0)?;
                        (!types.iter().any(|kind| kind == "string"))
                            .then(|| (parameter.clone(), types))
                    })
                    .collect::<HashMap<_, _>>();
                (!declared.is_empty()).then(|| (tool.clone(), declared))
            })
            .collect();
        Self { by_tool }
    }

    /// Decode each string argument of `tool` whose parameter declares no
    /// string type and whose text is a value of a declared type (JSON, or
    /// `True`/`False` for a boolean). Any other value is left for the tool to
    /// judge and counted as undecodable.
    pub(crate) fn decode(&self, tool: &str, arguments: &mut Value) -> DecodeOutcome {
        let mut outcome = DecodeOutcome::default();
        let (Some(parameters), Some(object)) = (self.by_tool.get(tool), arguments.as_object_mut())
        else {
            return outcome;
        };
        for (parameter, types) in parameters {
            let Some(Value::String(text)) = object.get(parameter) else {
                continue;
            };
            if let Some(value) = decode_text(text, types) {
                object.insert(parameter.clone(), value);
                outcome.decoded += 1;
            } else {
                outcome.undecodable += 1;
            }
        }
        outcome
    }
}

fn decode_text(text: &str, types: &[String]) -> Option<Value> {
    if let Ok(value) = serde_json::from_str::<Value>(text)
        && types.iter().any(|kind| is_of_type(kind, &value))
    {
        return Some(value);
    }
    if types.iter().any(|kind| kind == "boolean") {
        match text.trim().to_ascii_lowercase().as_str() {
            "true" => return Some(Value::Bool(true)),
            "false" => return Some(Value::Bool(false)),
            _ => {}
        }
    }
    None
}

fn declared_types(schema: &Value, root: &Value, depth: usize) -> Option<Vec<String>> {
    if depth > MAX_SCHEMA_DEPTH {
        return None;
    }
    if let Some(reference) = schema.get("$ref").and_then(Value::as_str) {
        let target = root.pointer(reference.strip_prefix('#')?)?;
        return declared_types(target, root, depth + 1);
    }
    if let Some(kind) = schema.get("type") {
        return match kind {
            Value::String(kind) => Some(vec![kind.clone()]),
            Value::Array(kinds) => kinds
                .iter()
                .map(|kind| kind.as_str().map(ToOwned::to_owned))
                .collect(),
            _ => None,
        };
    }
    for combinator in ["anyOf", "oneOf", "allOf"] {
        if let Some(branches) = schema.get(combinator).and_then(Value::as_array) {
            let mut kinds = Vec::new();
            for branch in branches {
                for kind in declared_types(branch, root, depth + 1)? {
                    if !kinds.contains(&kind) {
                        kinds.push(kind);
                    }
                }
            }
            return (!kinds.is_empty()).then_some(kinds);
        }
    }
    None
}

fn is_of_type(kind: &str, value: &Value) -> bool {
    match kind {
        "array" => value.is_array(),
        "object" => value.is_object(),
        "integer" => value.is_i64() || value.is_u64(),
        "number" => value.is_number(),
        "boolean" => value.is_boolean(),
        _ => false,
    }
}

#[cfg(test)]
mod tests {
    use std::collections::HashMap;

    use serde_json::json;

    use super::{DeclaredArgumentTypes, DecodeOutcome};

    fn declarations() -> HashMap<String, serde_json::Value> {
        HashMap::from([(
            "plan".to_owned(),
            json!({"parameters": {
                "type": "object",
                "$defs": {"Step": {"type": "object"}},
                "properties": {
                    "steps": {"type": "array"},
                    "limit": {"type": "integer"},
                    "strict": {"type": "boolean"},
                    "options": {"type": ["object", "null"]},
                    "maybe_list": {"anyOf": [{"type": "array"}, {"type": "null"}]},
                    "step": {"$ref": "#/$defs/Step"},
                    "note": {"type": "string"},
                    "either": {"type": ["string", "array"]},
                    "string_branch": {"oneOf": [{"type": "array"}, {"type": "string"}]},
                    "open_branch": {"anyOf": [{"type": "array"}, {}]},
                    "dangling": {"$ref": "#/$defs/Missing"}
                }
            }}),
        )])
    }

    const fn outcome(decoded: usize, undecodable: usize) -> DecodeOutcome {
        DecodeOutcome {
            decoded,
            undecodable,
        }
    }

    #[test]
    fn text_for_a_non_string_parameter_is_decoded() {
        let types = DeclaredArgumentTypes::from_declarations(&declarations());
        let mut arguments = json!({
            "steps": "[\"a\", \"b\"]",
            "limit": "3",
            "strict": "True",
            "options": "{\"k\": 1}",
            "maybe_list": "[1, 2]",
            "step": "{\"n\": 1}",
        });
        assert_eq!(types.decode("plan", &mut arguments), outcome(6, 0));
        assert_eq!(
            arguments,
            json!({
                "steps": ["a", "b"], "limit": 3, "strict": true, "options": {"k": 1},
                "maybe_list": [1, 2], "step": {"n": 1}
            })
        );
    }

    #[test]
    fn a_string_parameter_and_text_of_the_wrong_type_are_kept() {
        let types = DeclaredArgumentTypes::from_declarations(&declarations());
        let kept = json!({
            "note": "[1, 2]",
            "either": "[1, 2]",
            "string_branch": "[1, 2]",
            "open_branch": "[1, 2]",
            "dangling": "{}",
            "unknown": "[1]",
        });
        let mut arguments = kept.clone();
        assert_eq!(types.decode("plan", &mut arguments), outcome(0, 0));
        assert_eq!(arguments, kept);
        let wrong = json!({"steps": "not json", "limit": "2.5", "strict": "{}"});
        let mut arguments = wrong.clone();
        assert_eq!(types.decode("plan", &mut arguments), outcome(0, 3));
        assert_eq!(arguments, wrong);
        let mut already_typed = json!({"steps": ["a"]});
        assert_eq!(types.decode("plan", &mut already_typed), outcome(0, 0));
        assert_eq!(
            types.decode("other", &mut json!({"steps": "[]"})),
            outcome(0, 0)
        );
    }
}
