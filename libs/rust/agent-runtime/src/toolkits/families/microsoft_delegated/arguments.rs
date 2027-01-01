//! A call's arguments, read against the argument schema the catalogue serves
//! for the tool: one source for the defaults, the bounds and the choices, so
//! what the model is told and what the worker accepts cannot differ.
//!
//! Numbers and booleans are read as the SDK's pydantic (lax mode) reads them.
//! A refused argument is named, so the model can correct it.

use serde_json::{Map, Value};

use crate::toolkits::families::integer_like::integer_like;

const MAX_TOTAL_BYTES: usize = 256 * 1_024;
const MAX_TEXT_BYTES: usize = 64 * 1_024;
const MAX_LIST_ITEMS: usize = 500;

/// Checked arguments: every declared one is present, a default filled in.
pub(in crate::toolkits) struct Arguments(Map<String, Value>);

impl Arguments {
    /// Read `given` against `schema` (an object schema of flat properties).
    pub(in crate::toolkits) fn read(schema: &Value, given: &Value) -> Result<Self, String> {
        let empty = Map::new();
        let given = match given {
            Value::Null => &empty,
            Value::Object(given) => given,
            _ => return Err("the arguments must be a JSON object".to_owned()),
        };
        if serde_json::to_vec(given).map_or(true, |bytes| bytes.len() > MAX_TOTAL_BYTES) {
            return Err("the arguments are too large".to_owned());
        }
        let properties = schema
            .get("properties")
            .and_then(Value::as_object)
            .unwrap_or(&empty);
        if let Some(unknown) = given.keys().find(|name| !properties.contains_key(*name)) {
            let shown: String = unknown.chars().take(64).collect();
            return Err(format!("there is no argument named '{shown}'"));
        }
        let required = |name: &str| {
            schema
                .get("required")
                .and_then(Value::as_array)
                .is_some_and(|names| names.iter().any(|required| required == name))
        };
        let mut read = Map::new();
        for (name, property) in properties {
            let value = match given.get(name).filter(|value| !value.is_null()) {
                Some(value) => checked(name, property, value)?,
                None if required(name) => return Err(format!("{name} is required")),
                None => property.get("default").cloned().unwrap_or(Value::Null),
            };
            read.insert(name.clone(), value);
        }
        Ok(Self(read))
    }

    /// An argument's text; `None` when it is absent or blank.
    pub(in crate::toolkits) fn text(&self, name: &str) -> Option<&str> {
        self.0
            .get(name)
            .and_then(Value::as_str)
            .filter(|text| !text.trim().is_empty())
    }

    /// The text of a required argument, which must not be blank.
    pub(in crate::toolkits) fn required(&self, name: &str) -> Result<&str, String> {
        self.text(name)
            .ok_or_else(|| format!("{name} must not be empty"))
    }

    pub(in crate::toolkits) fn flag(&self, name: &str) -> bool {
        self.optional_flag(name).unwrap_or(false)
    }

    /// `None` for an argument the tool does not declare.
    pub(in crate::toolkits) fn optional_flag(&self, name: &str) -> Option<bool> {
        self.0.get(name).and_then(Value::as_bool)
    }

    pub(in crate::toolkits) fn count(&self, name: &str) -> usize {
        self.optional_count(name).unwrap_or(0)
    }

    pub(in crate::toolkits) fn optional_count(&self, name: &str) -> Option<usize> {
        self.0
            .get(name)
            .and_then(Value::as_u64)
            .and_then(|count| usize::try_from(count).ok())
    }

    /// The non-blank entries of a list, trimmed.
    pub(in crate::toolkits) fn list(&self, name: &str) -> Vec<&str> {
        self.0
            .get(name)
            .and_then(Value::as_array)
            .into_iter()
            .flatten()
            .filter_map(Value::as_str)
            .map(str::trim)
            .filter(|text| !text.is_empty())
            .collect()
    }
}

/// The non-null branch of an optional property, or the property itself.
fn declared(property: &Value) -> &Value {
    property
        .get("anyOf")
        .and_then(Value::as_array)
        .and_then(|branches| {
            branches
                .iter()
                .find(|branch| branch.get("type").is_some_and(|kind| kind != "null"))
        })
        .unwrap_or(property)
}

fn checked(name: &str, property: &Value, value: &Value) -> Result<Value, String> {
    let schema = declared(property);
    match schema.get("type").and_then(Value::as_str) {
        Some("integer") => {
            let number = integer_like(value).ok_or_else(|| format!("{name} must be a number"))?;
            let bound = |key: &str| schema.get(key).and_then(Value::as_i64);
            if let Some(minimum) = bound("minimum").filter(|minimum| number < *minimum) {
                return Err(format!("{name} must be at least {minimum}"));
            }
            if let Some(maximum) = bound("maximum").filter(|maximum| number > *maximum) {
                return Err(format!("{name} must be at most {maximum}"));
            }
            Ok(Value::from(number))
        }
        Some("boolean") => boolean(value)
            .map(Value::Bool)
            .ok_or_else(|| format!("{name} must be true or false")),
        Some("array") => {
            let items = value
                .as_array()
                .ok_or_else(|| format!("{name} must be a list of texts"))?;
            if items.len() > MAX_LIST_ITEMS {
                return Err(format!("{name} has more than {MAX_LIST_ITEMS} entries"));
            }
            for item in items {
                checked_text(name, item)?;
            }
            Ok(value.clone())
        }
        _ => {
            let text = checked_text(name, value)?;
            if let Some(choices) = schema.get("enum").and_then(Value::as_array)
                && !choices.iter().any(|choice| choice == text)
            {
                let choices: Vec<&str> = choices.iter().filter_map(Value::as_str).collect();
                return Err(format!("{name} must be one of: {}", choices.join(", ")));
            }
            Ok(value.clone())
        }
    }
}

fn checked_text<'a>(name: &str, value: &'a Value) -> Result<&'a str, String> {
    let text = value
        .as_str()
        .ok_or_else(|| format!("{name} must be text"))?;
    if text.len() > MAX_TEXT_BYTES {
        return Err(format!("{name} is longer than {MAX_TEXT_BYTES} bytes"));
    }
    if text
        .chars()
        .any(|c| c.is_control() && !matches!(c, '\n' | '\r' | '\t'))
    {
        return Err(format!("{name} holds a control character"));
    }
    Ok(text)
}

fn boolean(value: &Value) -> Option<bool> {
    match value {
        Value::Bool(value) => Some(*value),
        Value::Number(_) => match integer_like(value) {
            Some(1) => Some(true),
            Some(0) => Some(false),
            _ => None,
        },
        Value::String(text) => match text.trim().to_ascii_lowercase().as_str() {
            "true" | "t" | "yes" | "y" | "on" | "1" => Some(true),
            "false" | "f" | "no" | "n" | "off" | "0" => Some(false),
            _ => None,
        },
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn schema() -> Value {
        json!({"type": "object", "required": ["id"], "properties": {
            "id": {"type": "string"},
            "limit": {"type": "integer", "minimum": 1, "maximum": 50, "default": 5},
            "depth": {"anyOf": [{"type": "integer", "minimum": 1}, {"type": "null"}], "default": null},
            "unread": {"type": "boolean", "default": false},
            "sort": {"type": "string", "enum": ["path", "unread"], "default": "path"},
            "to": {"anyOf": [{"type": "array", "items": {"type": "string"}}, {"type": "null"}], "default": null}
        }})
    }

    #[test]
    fn defaults_are_filled_in_and_lax_values_are_read() {
        let read = Arguments::read(&schema(), &json!({"id": "a"})).expect("arguments");
        assert_eq!(read.required("id"), Ok("a"));
        assert_eq!(
            (read.count("limit"), read.optional_count("depth")),
            (5, None)
        );
        assert!(!read.flag("unread"));
        assert_eq!(read.text("sort"), Some("path"));
        assert_eq!(read.list("to"), [] as [&str; 0]);

        let read = Arguments::read(
            &schema(),
            &json!({"id": "a", "limit": "10", "depth": 2.0, "unread": "yes", "to": [" x@y.z ", ""]}),
        )
        .expect("arguments");
        assert_eq!(
            (read.count("limit"), read.optional_count("depth")),
            (10, Some(2))
        );
        assert!(read.flag("unread"));
        assert_eq!(read.list("to"), vec!["x@y.z"]);
    }

    #[test]
    fn a_refused_argument_is_named() {
        for (given, sentence) in [
            (json!([]), "the arguments must be a JSON object"),
            (json!({}), "id is required"),
            (json!({"id": null}), "id is required"),
            (
                json!({"id": "a", "extra": 1}),
                "there is no argument named 'extra'",
            ),
            (json!({"id": 5}), "id must be text"),
            (json!({"id": "a\u{0}"}), "id holds a control character"),
            (json!({"id": "a", "limit": 0}), "limit must be at least 1"),
            (json!({"id": "a", "limit": 51}), "limit must be at most 50"),
            (
                json!({"id": "a", "limit": "many"}),
                "limit must be a number",
            ),
            (json!({"id": "a", "depth": 0}), "depth must be at least 1"),
            (
                json!({"id": "a", "unread": "maybe"}),
                "unread must be true or false",
            ),
            (
                json!({"id": "a", "sort": "size"}),
                "sort must be one of: path, unread",
            ),
            (
                json!({"id": "a", "to": "x@y.z"}),
                "to must be a list of texts",
            ),
        ] {
            assert_eq!(
                Arguments::read(&schema(), &given).err().as_deref(),
                Some(sentence),
                "{given}"
            );
        }
        let blank = Arguments::read(&schema(), &json!({"id": " "})).expect("arguments");
        assert_eq!(blank.required("id"), Err("id must not be empty".to_owned()));
    }
}
