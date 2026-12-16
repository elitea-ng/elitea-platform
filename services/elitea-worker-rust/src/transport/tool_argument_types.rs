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

/// For each tool, the JSON types of its top-level parameters that do not
/// accept a string.
#[derive(Clone, Debug, Default)]
pub(crate) struct DeclaredArgumentTypes {
    by_tool: HashMap<String, HashMap<String, Vec<String>>>,
}

impl DeclaredArgumentTypes {
    /// Read from the request's tool declarations (`parameters.properties.*.type`).
    /// A parameter with no plain `type` (a combinator, a reference) is left out.
    #[must_use]
    pub(crate) fn from_declarations(tools: &HashMap<String, Value>) -> Self {
        let by_tool = tools
            .iter()
            .filter_map(|(tool, declaration)| {
                let properties = declaration
                    .get("parameters")?
                    .get("properties")?
                    .as_object()?;
                let declared = properties
                    .iter()
                    .filter_map(|(parameter, schema)| {
                        let types = declared_types(schema)?;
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
    /// string type and whose text is JSON of a declared type. Returns how many
    /// were decoded; any other value is left for the tool to judge.
    pub(crate) fn decode(&self, tool: &str, arguments: &mut Value) -> usize {
        let (Some(parameters), Some(object)) = (self.by_tool.get(tool), arguments.as_object_mut())
        else {
            return 0;
        };
        let mut decoded = 0;
        for (parameter, types) in parameters {
            let Some(Value::String(text)) = object.get(parameter) else {
                continue;
            };
            let Ok(value) = serde_json::from_str::<Value>(text) else {
                continue;
            };
            if types.iter().any(|kind| is_of_type(kind, &value)) {
                object.insert(parameter.clone(), value);
                decoded += 1;
            }
        }
        decoded
    }
}

fn declared_types(schema: &Value) -> Option<Vec<String>> {
    match schema.get("type")? {
        Value::String(kind) => Some(vec![kind.clone()]),
        Value::Array(kinds) => kinds
            .iter()
            .map(|kind| kind.as_str().map(ToOwned::to_owned))
            .collect(),
        _ => None,
    }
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

    use super::DeclaredArgumentTypes;

    fn declarations() -> HashMap<String, serde_json::Value> {
        HashMap::from([(
            "plan".to_owned(),
            json!({"parameters": {"type": "object", "properties": {
                "steps": {"type": "array"},
                "limit": {"type": "integer"},
                "strict": {"type": "boolean"},
                "options": {"type": ["object", "null"]},
                "note": {"type": "string"},
                "either": {"type": ["string", "array"]},
                "free": {"anyOf": [{"type": "array"}]}
            }}}),
        )])
    }

    #[test]
    fn json_text_for_a_non_string_parameter_is_decoded() {
        let types = DeclaredArgumentTypes::from_declarations(&declarations());
        let mut arguments = json!({
            "steps": "[\"a\", \"b\"]",
            "limit": "3",
            "strict": "true",
            "options": "{\"k\": 1}",
        });
        assert_eq!(types.decode("plan", &mut arguments), 4);
        assert_eq!(
            arguments,
            json!({"steps": ["a", "b"], "limit": 3, "strict": true, "options": {"k": 1}})
        );
    }

    #[test]
    fn a_string_parameter_and_text_of_the_wrong_type_are_kept() {
        let types = DeclaredArgumentTypes::from_declarations(&declarations());
        let original = json!({
            "note": "[1, 2]",
            "either": "[1, 2]",
            "free": "[1, 2]",
            "steps": "not json",
            "limit": "2.5",
            "strict": "{}",
            "unknown": "[1]",
        });
        let mut arguments = original.clone();
        assert_eq!(types.decode("plan", &mut arguments), 0);
        assert_eq!(arguments, original);
        let mut already_typed = json!({"steps": ["a"]});
        assert_eq!(types.decode("plan", &mut already_typed), 0);
        assert_eq!(types.decode("other", &mut json!({"steps": "[]"})), 0);
    }
}
