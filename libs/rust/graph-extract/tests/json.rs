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

#[test]
fn three_backticks_inside_a_string_do_not_close_the_fence() {
    let text = "```json\n[{\"name\": \"x\", \"description\": \"run ```make``` first\"}]\n```";
    assert_eq!(
        parse_model_json(text),
        Some(json!([{"name": "x", "description": "run ```make``` first"}]))
    );
    // A closing fence after the answer still closes it, whatever follows.
    let text = "```json\n[{\"a\": \"1\"}]\n```\nNote: use \"quotes\" and ``` more";
    assert_eq!(parse_model_json(text), Some(json!([{"a": "1"}])));
    // Quotes that do not balance leave the first three backticks as the end.
    let text = "```json\n[{'a': 'say \"hi'}]\n```";
    assert_eq!(parse_model_json(text), Some(json!([{"a": "say \"hi"}])));
}

#[test]
fn the_first_fence_is_tried_when_the_quote_aware_block_is_not_json() {
    // The quote in the single-quoted value hides the first fence; the second
    // quote, in the prose after it, closes the "string" and the next fence
    // looks like the end.
    let text = "```json\n[{'a': 'it \"x'}]\n```\nnote \"\n```\n";
    assert_eq!(parse_model_json(text), Some(json!([{"a": "it \"x"}])));
}
