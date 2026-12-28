//! What one model request carries of the tool surface (ADR-0073, story 2).
//!
//! Every request carries a definition of each tool: name, description and
//! argument schema. They cost the model prompt tokens before the user's text,
//! so each request records three numbers beside its tool count: the tools the
//! run has bound, the tools this request sends, and the bytes of the
//! definitions. Both model facades take them where a request starts: they go
//! to the request's span and its `agent_model_request_started` log line, and
//! the bytes to the `elitea_worker_model_request_tool_definition_bytes`
//! histogram.
//!
//! Until a request can leave tools out (deferral, ADR-0073 story 3) every
//! bound tool is sent, so the two counts are equal. They are two numbers here
//! so that the day they differ needs no new field.
//!
//! The size of one definition is its function declaration as the chat
//! completions wire carries it, `{"type":"function","function":{name,
//! description, parameters}}`, before a provider's schema rewrite. The size
//! tests of the whole surface count the same way ([`definition_bytes`]).

use std::collections::HashMap;

use serde_json::{Value, json};

/// The tool surface of one model request.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct ToolSurface {
    /// Tools the run has bound.
    pub(crate) bound: usize,
    /// Tools this request carries.
    pub(crate) sent: usize,
    /// Bytes of the definitions this request carries.
    pub(crate) bytes: usize,
}

impl ToolSurface {
    /// The surface of a request whose `tools` are the declarations it sends.
    pub(crate) fn of(declarations: &HashMap<String, Value>) -> Self {
        Self {
            bound: declarations.len(),
            sent: declarations.len(),
            bytes: declarations
                .iter()
                .map(|(name, declaration)| declaration_bytes(name, declaration))
                .sum(),
        }
    }

    /// Record the request's bytes on the process-wide metrics.
    pub(crate) fn record(self) {
        crate::metrics::global().model_request_tools(self.bytes);
    }
}

/// Bytes of one definition as the chat completions wire carries it. An
/// absent description or schema is left out, as the facades leave them out.
pub(crate) fn definition_bytes(name: &str, description: Option<&str>, parameters: &Value) -> usize {
    let mut function = serde_json::Map::new();
    function.insert("name".to_owned(), Value::String(name.to_owned()));
    if let Some(description) = description {
        function.insert(
            "description".to_owned(),
            Value::String(description.to_owned()),
        );
    }
    function.insert("parameters".to_owned(), parameters.clone());
    json!({"type": "function", "function": function})
        .to_string()
        .len()
}

/// Bytes of one declaration as a request's `tools` holds it (`name`, and
/// `description` and `parameters` inside the declaration).
pub(crate) fn declaration_bytes(name: &str, declaration: &Value) -> usize {
    definition_bytes(
        name,
        declaration.get("description").and_then(Value::as_str),
        declaration.get("parameters").unwrap_or(&Value::Null),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_request_without_tools_has_an_empty_surface() {
        let surface = ToolSurface::of(&HashMap::new());
        assert_eq!(
            surface,
            ToolSurface {
                bound: 0,
                sent: 0,
                bytes: 0
            }
        );
    }

    #[test]
    fn the_surface_adds_up_the_wire_size_of_every_definition() {
        let mut declarations = HashMap::new();
        declarations.insert(
            "lookup".to_owned(),
            json!({"name": "lookup", "description": "Find a thing.", "parameters": {"type": "object"}}),
        );
        declarations.insert("ping".to_owned(), json!({"name": "ping"}));
        let surface = ToolSurface::of(&declarations);
        let lookup = json!({"type": "function", "function": {
            "name": "lookup", "description": "Find a thing.", "parameters": {"type": "object"}
        }})
        .to_string()
        .len();
        let ping = json!({"type": "function", "function": {"name": "ping", "parameters": null}})
            .to_string()
            .len();
        assert_eq!(surface.sent, 2);
        assert_eq!(surface.bound, 2);
        assert_eq!(surface.bytes, lookup + ping);
    }

    #[test]
    fn a_longer_description_is_more_bytes() {
        let short = definition_bytes("t", Some("a"), &json!({}));
        let long = definition_bytes("t", Some("abc"), &json!({}));
        assert_eq!(long, short + 2);
    }
}
