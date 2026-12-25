//! The JSON repair cases of the Inventory engine, moved with the code.

use elitea_graph_extract::json::parse_model_json;
use serde_json::json;

#[test]
fn answers_parse_as_the_python_parser_read_them() {
    for (text, expected) in [
        ("[{\"a\": 1}]", json!([{"a": 1}])),
        ("  ```json\n[{\"a\": 1}]\n```  ", json!([{"a": 1}])),
        (
            "Here you go:\n```\n{\"a\": [1, 2]}\n```\nDone.",
            json!({"a": [1, 2]}),
        ),
        (
            "[{\"a\": \"line one\nline two\"}]",
            json!([{"a": "line one\nline two"}]),
        ),
        (
            "[{\"a\": 1}, {\"b\": \"cut",
            json!([{"a": 1}, {"b": "cut"}]),
        ),
        ("[{\"a\": 1},", json!([{"a": 1}])),
        ("```json\n[{\"a\": 1}", json!([{"a": 1}])),
        (
            "[{\"selector\": '[role=\"dialog\"]', \"n\": 1}]",
            json!([{"selector": "[role=\"dialog\"]", "n": 1}]),
        ),
        (
            "[{'name': 'X', 'ok': True, 'none': None}]",
            json!([{"name": "X", "ok": true, "none": null}]),
        ),
        ("Sure! [{\"a\": 1}] Hope it helps.", json!([{"a": 1}])),
    ] {
        assert_eq!(parse_model_json(text), Some(expected), "{text:?}");
    }
    assert_eq!(parse_model_json("I could not find anything."), None);
    assert_eq!(parse_model_json(""), None);
    assert_eq!(
        parse_model_json("[{\"note\": \"x: 'y'\"}]"),
        Some(json!([{"note": "x: 'y'"}])),
        "valid JSON is never re-quoted"
    );
}

#[test]
fn an_empty_object_or_a_bare_scalar_is_no_answer() {
    assert_eq!(parse_model_json("{}"), None);
    assert_eq!(parse_model_json("42"), None);
    assert_eq!(parse_model_json("\"text\""), None);
}
