//! The wire form of a normalised tool schema does not depend on
//! `serde_json`'s `preserve_order`, which Cargo turns on or off per build by
//! feature unification (the engines on, the agent worker off).
//!
//! This test runs with `preserve_order` on (the crate's dev-dependency), the
//! build in which an object serialises in insertion order. Its expectation is
//! the sorted order the other build always writes, so the two builds send the
//! same bytes. It failed before `normalize_tool_schema` sorted its result:
//! a node's `anyOf` was inserted after its sorted plain keywords, and the
//! `DeepWiki` ask golden (`agent-runtime/tests/fixtures/
//! deepwiki_ask_golden.json`) changed order with no schema change (#4013).

use elitea_llm_wire::tool_schema::{SchemaProfile, normalize_tool_schema};
use serde_json::{Map, Value, json};

/// The build is the one this test is for: a map keeps insertion order.
#[test]
fn this_build_keeps_insertion_order() {
    let mut map = Map::new();
    map.insert("b".to_owned(), Value::Null);
    map.insert("a".to_owned(), Value::Null);
    assert_eq!(
        map.keys().map(String::as_str).collect::<Vec<_>>(),
        ["b", "a"],
        "serde_json's preserve_order is off in this build, so the key order test below checks nothing"
    );
}

/// Every object of `value`, serialised with its keys sorted, whatever the
/// build: the form a build without `preserve_order` writes.
fn sorted_text(value: &Value) -> String {
    match value {
        Value::Object(object) => {
            let mut keys: Vec<&String> = object.keys().collect();
            keys.sort();
            let members: Vec<String> = keys
                .into_iter()
                .map(|key| {
                    format!(
                        "{}:{}",
                        Value::from(key.as_str()),
                        sorted_text(&object[key])
                    )
                })
                .collect();
            format!("{{{}}}", members.join(","))
        }
        Value::Array(items) => {
            let items: Vec<String> = items.iter().map(sorted_text).collect();
            format!("[{}]", items.join(","))
        }
        other => other.to_string(),
    }
}

/// The `read_wiki_page` schema of the `DeepWiki` ask (an optional argument:
/// `anyOf` with `null`, a `default` and a `description`), a nested object
/// whose keys arrive unsorted, a `oneOf` (turned into `anyOf`) and a tool
/// without parameters.
fn schemas() -> Vec<Value> {
    vec![
        json!({
            "properties": {
                "page_key": {"description": "The page key", "type": "string"},
                "section": {
                    "anyOf": [{"type": "string"}, {"type": "null"}],
                    "default": null,
                    "description": "Optional section slug"
                }
            },
            "required": ["page_key"],
            "type": "object"
        }),
        json!({
            "type": "object",
            "required": ["filter"],
            "properties": {
                "filter": {
                    "type": "object",
                    "description": "Nested",
                    "properties": {"z": {"type": "integer", "minimum": 0}, "a": {"type": "string"}},
                    "default": {"z": 1, "a": "x"}
                },
                "kind": {"oneOf": [{"type": "string"}, {"type": "integer"}], "title": "Kind"}
            }
        }),
        json!({}),
    ]
}

#[test]
fn a_normalised_schema_serialises_with_sorted_keys_in_every_build() {
    for profile in [
        SchemaProfile::OpenAi,
        SchemaProfile::Anthropic,
        SchemaProfile::Bedrock,
        SchemaProfile::Gemini,
        SchemaProfile::LlamaCpp,
    ] {
        for schema in schemas() {
            let out = normalize_tool_schema(&schema, profile);
            assert_eq!(
                out.to_string(),
                sorted_text(&out),
                "{profile:?}: the serialised schema depends on serde_json's preserve_order"
            );
        }
    }
}

#[test]
fn the_wiki_page_argument_keeps_any_of_first() {
    let out = normalize_tool_schema(&schemas()[0], SchemaProfile::OpenAi);
    let section = out["properties"]["section"]
        .as_object()
        .expect("the section property");
    assert_eq!(
        section.keys().map(String::as_str).collect::<Vec<_>>(),
        ["anyOf", "default", "description"]
    );
}
